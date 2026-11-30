// Package searchsubmit pushes newly published URLs to search engines.
//
// It is deliberately small and boring: three fixed endpoints, no SDKs, one
// attempt per run with bounded retries, and only status codes and counts kept
// as evidence. Credentials never enter settings, the database, or logs.
package searchsubmit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type Engine string

const (
	EngineBaidu    Engine = "baidu"
	EngineIndexNow Engine = "indexnow"
	EngineGoogle   Engine = "google"
)

// Engines is the固定 order used by settings, queueing and the admin UI.
var Engines = []Engine{EngineBaidu, EngineIndexNow, EngineGoogle}

// Hosts are the only hosts this package will ever talk to. Anything else is a
// configuration error, not a runtime surprise.
var Hosts = map[Engine]string{
	EngineBaidu:    "data.zz.baidu.com",
	EngineIndexNow: "api.indexnow.org",
	EngineGoogle:   "indexing.googleapis.com",
}

// googleTokenHost issues the OAuth token that Google Indexing requires.
const googleTokenHost = "oauth2.googleapis.com"

// MaxURLsPerRelease bounds one push. Google's Indexing quota is about 200 URLs
// per day, and none of the three engines benefits from a full-site dump.
const MaxURLsPerRelease = 200

// MaxAttempts is the retry ceiling for transient failures.
const MaxAttempts = 3

// Timeout keeps a stalled engine from holding the shared worker lease.
const Timeout = 10 * time.Second

// Settings is the non-secret half of the configuration. It is stored as JSON in
// the database and exposed to the admin UI as-is.
type Settings struct {
	Enabled bool `json:"enabled"`
	// Engines toggles each channel. A missing key means disabled.
	Engines map[Engine]bool `json:"engines"`
	// IndexNowKeyLocation is the public URL of the key file. IndexNow accepts an
	// empty value and derives the location from the key and host, but a pinned
	// location survives custom routing.
	IndexNowKeyLocation string `json:"indexNowKeyLocation"`
	// Proxy routes Google traffic through an HTTP proxy. Baidu and IndexNow are
	// reachable directly from mainland hosts; Google is not.
	Proxy string `json:"proxy"`
	// GoogleAcknowledged records that the operator has read the warning that
	// Indexing API does not guarantee indexing for ordinary articles.
	GoogleAcknowledged bool `json:"googleAcknowledged"`
}

// DefaultSettings keeps every engine off until an operator turns it on and
// provides credentials.
func DefaultSettings() Settings {
	return Settings{Engines: map[Engine]bool{}}
}

// Normalize trims values and drops unknown engines so a stale client cannot
// resurrect a channel that no longer exists.
func (s Settings) Normalize() Settings {
	out := Settings{
		Enabled:             s.Enabled,
		Engines:             map[Engine]bool{},
		IndexNowKeyLocation: strings.TrimSpace(s.IndexNowKeyLocation),
		Proxy:               strings.TrimSpace(s.Proxy),
		GoogleAcknowledged:  s.GoogleAcknowledged,
	}
	for _, engine := range Engines {
		if s.Engines[engine] {
			out.Engines[engine] = true
		}
	}
	return out
}

// Validate rejects settings that could never work, before they are stored.
func (s Settings) Validate() error {
	if s.IndexNowKeyLocation != "" {
		u, err := url.Parse(s.IndexNowKeyLocation)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return errors.New("IndexNow 密钥地址必须是不含账号密码的 HTTP(S) 地址")
		}
	}
	if s.Proxy != "" {
		if err := validateProxy(s.Proxy); err != nil {
			return err
		}
	}
	if s.Enabled && s.Engines[EngineGoogle] && !s.GoogleAcknowledged {
		return errors.New("启用 Google 推送前需要确认“普通文章不保证收录”")
	}
	return nil
}

func validateProxy(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("代理地址无法解析")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("代理地址只支持 http 或 https")
	}
	if u.Host == "" {
		return errors.New("代理地址缺少主机名")
	}
	if u.User != nil {
		return errors.New("代理地址不能包含账号密码")
	}
	if u.Path != "" && u.Path != "/" {
		return errors.New("代理地址不能带路径")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("代理地址不能带查询参数")
	}
	if isMetadataHost(u.Hostname()) {
		return errors.New("代理地址不能指向云元数据或链路本地地址")
	}
	return nil
}

func isMetadataHost(host string) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return strings.EqualFold(host, "metadata.google.internal")
	}
	return isBlockedMetadataIP(ip)
}

func isBlockedMetadataIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 169.254.0.0/16 (AWS/GCP/Azure link-local metadata) and 100.100.100.200 (Alibaba Cloud metadata).
		if ip4[0] == 169 && ip4[1] == 254 {
			return true
		}
		if ip4[0] == 100 && ip4[1] == 100 && ip4[2] == 100 && ip4[3] == 200 {
			return true
		}
		return false
	}
	// IPv6 link-local (fe80::/10) and AWS EC2 IPv6 metadata (fd00:ec2::254).
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	return ip.Equal(net.ParseIP("fd00:ec2::254"))
}

// Credentials are read from disk on every use and never cached in the database.
type Credentials struct {
	BaiduToken string
	IndexNow   string
	Google     *ServiceAccount
}

// ServiceAccount is the subset of the Google service account JSON we need.
type ServiceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

// CredentialDir resolves the directory holding search engine credentials.
// Precedence:
//  1. SEDGE_SEARCH_CREDENTIALS_DIR (explicit override, e.g. in Docker)
//  2. <dir of SEDGE_STORAGE_SECRETS_FILE>/search (shared credentials mount)
//  3. <parent of dataDir>/credentials/search (default host layout)
func CredentialDir(dataDir string) string {
	if override := strings.TrimSpace(os.Getenv("SEDGE_SEARCH_CREDENTIALS_DIR")); override != "" {
		return filepath.Clean(override)
	}
	if secretsFile := strings.TrimSpace(os.Getenv("SEDGE_STORAGE_SECRETS_FILE")); secretsFile != "" {
		return filepath.Join(filepath.Dir(filepath.Clean(secretsFile)), "search")
	}
	return filepath.Join(filepath.Dir(filepath.Clean(dataDir)), "credentials", "search")
}

// LoadCredentials reads all channels strictly (kept for compatibility).
func LoadCredentials(dir string) (Credentials, error) {
	var out Credentials
	if baidu, err := LoadChannelCredentials(dir, EngineBaidu); err != nil {
		return out, err
	} else {
		out.BaiduToken = baidu.BaiduToken
	}
	if idx, err := LoadChannelCredentials(dir, EngineIndexNow); err != nil {
		return out, err
	} else {
		out.IndexNow = idx.IndexNow
	}
	if g, err := LoadChannelCredentials(dir, EngineGoogle); err != nil {
		return out, err
	} else {
		out.Google = g.Google
	}
	return out, nil
}

// LoadChannelCredentials loads only the requested search engine's credential so
// a malformed file on one engine never breaks the other two channels.
func LoadChannelCredentials(dir string, engine Engine) (Credentials, error) {
	var out Credentials
	switch engine {
	case EngineBaidu:
		value, err := readSecret(filepath.Join(dir, "baidu.token"))
		if err != nil {
			return out, err
		}
		out.BaiduToken = value
	case EngineIndexNow:
		value, err := readSecret(filepath.Join(dir, "indexnow.key"))
		if err != nil {
			return out, err
		}
		out.IndexNow = value
	case EngineGoogle:
		raw, err := readRegularCredentialFile(filepath.Join(dir, "google-service-account.json"), 64<<10)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOENT) {
			return out, nil
		}
		if err != nil {
			return out, fmt.Errorf("读取 Google 服务账号失败：%w", err)
		}
		var account ServiceAccount
		if err = json.Unmarshal(raw, &account); err != nil {
			return out, errors.New("Google 服务账号 JSON 无法解析")
		}
		if account.ClientEmail == "" || account.PrivateKey == "" {
			return out, errors.New("Google 服务账号缺少 client_email 或 private_key")
		}
		if account.TokenURI == "" {
			account.TokenURI = "https://oauth2.googleapis.com/token"
		}
		if err = checkTokenURI(account.TokenURI); err != nil {
			return out, err
		}
		out.Google = &account
	}
	return out, nil
}

// LoadCredentialPresence checks each engine independently without letting one
// invalid credential hide valid ones.
func LoadCredentialPresence(dir string) map[string]bool {
	out := map[string]bool{"baidu": false, "indexnow": false, "google": false}
	if creds, err := LoadChannelCredentials(dir, EngineBaidu); err == nil && creds.BaiduToken != "" {
		out["baidu"] = true
	}
	if creds, err := LoadChannelCredentials(dir, EngineIndexNow); err == nil && creds.IndexNow != "" {
		out["indexnow"] = true
	}
	if creds, err := LoadChannelCredentials(dir, EngineGoogle); err == nil && creds.Google != nil {
		out["google"] = true
	}
	return out
}

func checkTokenURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != googleTokenHost || u.User != nil || u.Path != "/token" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("Google 服务账号的 token_uri 必须是 https://%s/token", googleTokenHost)
	}
	return nil
}

func readRegularCredentialFile(path string, maxBytes int64) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("凭据不是普通文件")
	}
	if info.Size() > maxBytes {
		return nil, errors.New("凭据文件过大")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, errors.New("凭据文件过大")
	}
	return raw, nil
}

func readSecret(path string) (string, error) {
	raw, err := readRegularCredentialFile(path, 16<<10)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOENT) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取凭据失败：%w", err)
	}
	value := strings.TrimSpace(string(raw))
	// Tolerate a token copied with a trailing comment or a key file that starts
	// with a byte order mark.
	value = strings.TrimPrefix(value, "\ufeff")
	if i := strings.IndexByte(value, '\n'); i >= 0 {
		value = strings.TrimSpace(value[:i])
	}
	return value, nil
}

// Configured reports which engines have usable credentials.
func (c Credentials) Configured(engine Engine, settings Settings) bool {
	switch engine {
	case EngineBaidu:
		return c.BaiduToken != ""
	case EngineIndexNow:
		return c.IndexNow != ""
	case EngineGoogle:
		return c.Google != nil
	}
	return false
}

// NewClient builds the HTTP client for one engine. Only the Google client uses
// a proxy; the other two are direct so a broken proxy cannot silently take down
// channels that work. Redirects are disabled to avoid SSRF or leaking query
// tokens, and net.Dialer.Control rejects cloud metadata/link-local IPs while
// preserving standard library Happy Eyeballs multi-address fallback.
func NewClient(engine Engine, settings Settings) (*http.Client, error) {
	dialer := &net.Dialer{
		Timeout: Timeout,
		Control: func(_ string, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if isBlockedMetadataIP(net.ParseIP(host)) {
				return errors.New("目标地址被安全策略拒绝")
			}
			return nil
		},
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ResponseHeaderTimeout: Timeout,
		TLSHandshakeTimeout:   Timeout,
	}
	if engine == EngineGoogle && settings.Proxy != "" {
		if err := validateProxy(settings.Proxy); err != nil {
			return nil, err
		}
		proxyURL, err := url.Parse(settings.Proxy)
		if err != nil {
			return nil, err
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	return &http.Client{
		Transport: transport,
		Timeout:   Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("禁止搜索推送请求跟随重定向")
		},
	}, nil
}
