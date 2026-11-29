// Package resources resolves the small resource envelope of the merged core.
// It has no executor pool: build, render and media work runs inside the core
// process, so the only budgets worth naming are the core container, the SQLite
// read pool and the optional update sidecar.
package resources

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Bytes int64

const MiB Bytes = 1024 * 1024

func (b *Bytes) UnmarshalYAML(n *yaml.Node) error {
	value, err := ParseBytes(n.Value)
	if err != nil {
		return err
	}
	*b = value
	return nil
}
func (b Bytes) MarshalYAML() (any, error) { return HumanBytes(b), nil }

func ParseBytes(raw string) (Bytes, error) {
	for _, unit := range []struct {
		suffix string
		factor int64
	}{{"GiB", 1024 * 1024 * 1024}, {"MiB", 1024 * 1024}, {"KiB", 1024}, {"B", 1}} {
		if !strings.HasSuffix(raw, unit.suffix) {
			continue
		}
		value, err := strconv.ParseInt(strings.TrimSuffix(raw, unit.suffix), 10, 64)
		if err != nil || value < 0 || value > math.MaxInt64/unit.factor {
			return 0, fmt.Errorf("invalid byte quantity %q", raw)
		}
		return Bytes(value * unit.factor), nil
	}
	return 0, fmt.Errorf("byte quantity needs B/KiB/MiB/GiB unit")
}

type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	value, err := time.ParseDuration(n.Value)
	if err != nil || value < 0 {
		return fmt.Errorf("invalid duration %q", n.Value)
	}
	*d = Duration(value)
	return nil
}
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// Config is the resolved resources.yaml. Every field has a hard default in the
// preset so a missing file cannot silently produce a zero-memory container.
type Config struct {
	SchemaVersion int    `yaml:"schemaVersion" json:"schemaVersion"`
	Profile       string `yaml:"profile" json:"profile"`
	Core          struct {
		Memory            Bytes    `yaml:"memory" json:"memory"`
		CPU               float64  `yaml:"cpu" json:"cpu"`
		GoMemoryTarget    Bytes    `yaml:"goMemoryTarget" json:"goMemoryTarget"`
		MaxRequests       int      `yaml:"maxRequests" json:"maxRequests"`
		RequestTimeout    Duration `yaml:"requestTimeout" json:"requestTimeout"`
		ReadHeaderTimeout Duration `yaml:"readHeaderTimeout" json:"readHeaderTimeout"`
	} `yaml:"core" json:"core"`
	Database struct {
		ReadConnections    int      `yaml:"readConnections" json:"readConnections"`
		CachePerConnection Bytes    `yaml:"cachePerConnection" json:"cachePerConnection"`
		BusyTimeout        Duration `yaml:"busyTimeout" json:"busyTimeout"`
	} `yaml:"database" json:"database"`
	Updater struct {
		Memory Bytes   `yaml:"memory" json:"memory"`
		CPU    float64 `yaml:"cpu" json:"cpu"`
	} `yaml:"updater" json:"updater"`
}

// presets maps the four supported host sizes to the container envelope. The
// numbers are ceilings, not reservations: the container idles far below them.
var presets = map[string]struct {
	hostGiB     int
	coreMiB     int64
	goTargetMiB int64
	cpu         float64
	maxRequests int
	readConns   int
}{
	"compact":    {hostGiB: 2, coreMiB: 768, goTargetMiB: 160, cpu: 1, maxRequests: 64, readConns: 2},
	"standard":   {hostGiB: 4, coreMiB: 1024, goTargetMiB: 256, cpu: 2, maxRequests: 128, readConns: 4},
	"balanced":   {hostGiB: 8, coreMiB: 1536, goTargetMiB: 384, cpu: 2, maxRequests: 256, readConns: 8},
	"throughput": {hostGiB: 16, coreMiB: 2048, goTargetMiB: 512, cpu: 4, maxRequests: 512, readConns: 12},
}

var profiles = []string{"throughput", "balanced", "standard", "compact"}

func Preset(name string) (Config, error) {
	p, ok := presets[name]
	if !ok {
		return Config{}, fmt.Errorf("unknown profile %q; auto must be resolved at installation", name)
	}
	c := Config{SchemaVersion: 1, Profile: name}
	c.Core.Memory = Bytes(p.coreMiB) * MiB
	c.Core.CPU = p.cpu
	c.Core.GoMemoryTarget = Bytes(p.goTargetMiB) * MiB
	c.Core.MaxRequests = p.maxRequests
	c.Core.RequestTimeout = Duration(120 * time.Second)
	c.Core.ReadHeaderTimeout = Duration(10 * time.Second)
	c.Database.ReadConnections = p.readConns
	c.Database.CachePerConnection = 4 * MiB
	c.Database.BusyTimeout = Duration(5 * time.Second)
	c.Updater.Memory = 64 * MiB
	c.Updater.CPU = 0.25
	return c, nil
}

// HostMemory is the suggested minimum visible memory for a profile.
func HostMemory(profile string) Bytes {
	p, ok := presets[profile]
	if !ok {
		return 0
	}
	return Bytes(p.hostGiB) * 1024 * MiB
}

// Resolve applies strict YAML over the named preset, then a finite environment
// override surface. Unknown keys are rejected; nothing about site security is
// inferred here.
func Resolve(input []byte, env map[string]string) (Config, error) {
	profile := "standard"
	if len(input) > 0 {
		var head struct {
			Profile string `yaml:"profile"`
		}
		if err := yaml.Unmarshal(input, &head); err != nil {
			return Config{}, err
		}
		if head.Profile != "" {
			profile = head.Profile
		}
	}
	c, err := Preset(profile)
	if err != nil {
		return Config{}, err
	}
	if len(input) > 0 {
		decoder := yaml.NewDecoder(bytes.NewReader(input))
		decoder.KnownFields(true)
		if err = decoder.Decode(&c); err != nil && err != io.EOF {
			return Config{}, err
		}
		var trailing any
		if err = decoder.Decode(&trailing); err != io.EOF {
			return Config{}, fmt.Errorf("only one YAML document is allowed")
		}
	}
	for key, value := range env {
		if value == "" {
			continue
		}
		switch key {
		case "SEDGE_CORE_MEMORY":
			if err = (&c.Core.Memory).UnmarshalYAML(yamlValue(value)); err != nil {
				return Config{}, err
			}
		case "SEDGE_GO_MEMORY_TARGET":
			if err = (&c.Core.GoMemoryTarget).UnmarshalYAML(yamlValue(value)); err != nil {
				return Config{}, err
			}
		case "SEDGE_CORE_CPU":
			v, e := strconv.ParseFloat(value, 64)
			if e != nil {
				return Config{}, e
			}
			c.Core.CPU = v
		case "SEDGE_CORE_MAX_REQUESTS":
			v, e := strconv.Atoi(value)
			if e != nil {
				return Config{}, e
			}
			c.Core.MaxRequests = v
		case "SEDGE_CORE_REQUEST_TIMEOUT":
			if err = (&c.Core.RequestTimeout).UnmarshalYAML(yamlValue(value)); err != nil {
				return Config{}, err
			}
		case "SEDGE_CORE_READ_HEADER_TIMEOUT":
			if err = (&c.Core.ReadHeaderTimeout).UnmarshalYAML(yamlValue(value)); err != nil {
				return Config{}, err
			}
		default:
			return Config{}, fmt.Errorf("unsupported resource override %q", key)
		}
	}
	return c, c.Validate()
}

func yamlValue(value string) *yaml.Node { return &yaml.Node{Value: value} }

func EnvironmentOverrides(lookup func(string) string) map[string]string {
	out := map[string]string{}
	for _, key := range []string{"SEDGE_CORE_MEMORY", "SEDGE_GO_MEMORY_TARGET", "SEDGE_CORE_CPU", "SEDGE_CORE_MAX_REQUESTS", "SEDGE_CORE_REQUEST_TIMEOUT", "SEDGE_CORE_READ_HEADER_TIMEOUT"} {
		if value := lookup(key); value != "" {
			out[key] = value
		}
	}
	return out
}

// FrozenEnvironment prevents base Compose environment values from diverging
// from the same resolved YAML that produced the container hard limits.
func FrozenEnvironment(c Config) map[string]string {
	return map[string]string{
		"SEDGE_CORE_MEMORY":              HumanBytes(c.Core.Memory),
		"SEDGE_GO_MEMORY_TARGET":         HumanBytes(c.Core.GoMemoryTarget),
		"SEDGE_CORE_CPU":                 strconv.FormatFloat(c.Core.CPU, 'f', -1, 64),
		"SEDGE_CORE_MAX_REQUESTS":        strconv.Itoa(c.Core.MaxRequests),
		"SEDGE_CORE_REQUEST_TIMEOUT":     time.Duration(c.Core.RequestTimeout).String(),
		"SEDGE_CORE_READ_HEADER_TIMEOUT": time.Duration(c.Core.ReadHeaderTimeout).String(),
	}
}

// Validate rejects only real configuration errors. Host sizing never belongs
// here: a small machine gets warnings from Advisories, not a failed start.
func (c Config) Validate() error {
	if c.SchemaVersion != 1 {
		return fmt.Errorf("unsupported resource schema")
	}
	if c.Core.Memory <= 0 || c.Core.Memory > 16*1024*MiB {
		return fmt.Errorf("core memory must be between 1MiB and 16GiB")
	}
	if !finitePositive(c.Core.CPU) || c.Core.CPU > 64 {
		return fmt.Errorf("invalid core CPU limit")
	}
	if c.Core.GoMemoryTarget <= 0 || c.Core.GoMemoryTarget >= c.Core.Memory {
		return fmt.Errorf("Go soft target must leave native memory headroom")
	}
	if c.Core.MaxRequests < 1 || c.Core.MaxRequests > 65536 {
		return fmt.Errorf("invalid core request limit")
	}
	if c.Core.RequestTimeout < Duration(time.Millisecond) || c.Core.ReadHeaderTimeout < Duration(time.Millisecond) {
		return fmt.Errorf("invalid core timeouts")
	}
	if c.Database.ReadConnections < 1 || c.Database.ReadConnections > 64 || c.Database.CachePerConnection <= 0 || c.Database.BusyTimeout <= 0 {
		return fmt.Errorf("invalid database resource settings")
	}
	if c.Database.CachePerConnection > c.Core.Memory/Bytes(c.Database.ReadConnections+1) {
		return fmt.Errorf("database caches exceed core memory")
	}
	if c.Updater.Memory < 0 || c.Updater.Memory > 1024*MiB || c.Updater.CPU < 0 || c.Updater.CPU > 8 {
		return fmt.Errorf("invalid updater limits")
	}
	return nil
}

func finitePositive(v float64) bool { return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) }

func (c Config) Revision() string {
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Proposal records what the installer detected and chose. It is printed into the
// generated file as a comment for later audits.
type Proposal struct {
	Config        Config      `json:"config"`
	Machine       *Machine    `json:"machine,omitempty"`
	OtherServices Reservation `json:"otherServices"`
}

type Reservation struct {
	Memory Bytes   `json:"memory"`
	CPUs   float64 `json:"cpus"`
}

func (r Reservation) Validate() error {
	if r.Memory < 0 || r.CPUs < 0 || math.IsNaN(r.CPUs) || math.IsInf(r.CPUs, 0) {
		return fmt.Errorf("invalid other-service reservation")
	}
	return nil
}

// Propose selects the largest profile that fits visible memory, or accepts an
// explicit profile as-is. It never refuses an explicit small host: doctor warns.
func Propose(profile string, machine *Machine, reserve Reservation) (Proposal, error) {
	if err := reserve.Validate(); err != nil {
		return Proposal{}, err
	}
	if profile != "auto" {
		c, err := Preset(profile)
		if err != nil {
			return Proposal{}, err
		}
		return Proposal{Config: c, Machine: machine, OtherServices: reserve}, nil
	}
	if machine == nil {
		return Proposal{}, fmt.Errorf("auto requires visible machine limits")
	}
	for _, name := range profiles {
		c, err := Preset(name)
		if err != nil {
			return Proposal{}, err
		}
		if HostMemory(name)+reserve.Memory > machine.Memory {
			continue
		}
		if c.Core.CPU+reserve.CPUs > machine.CPUs+0.000001 {
			continue
		}
		return Proposal{Config: c, Machine: machine, OtherServices: reserve}, nil
	}
	// Nothing fits: fall back to the smallest profile instead of failing. The
	// installer prints the warning and the operator can add swap.
	c, err := Preset("compact")
	if err != nil {
		return Proposal{}, err
	}
	return Proposal{Config: c, Machine: machine, OtherServices: reserve}, nil
}

// Advisories lists sizing problems that must not block installation.
func Advisories(c Config, machine Machine) []string {
	out := []string{}
	if machine.Memory > 0 && machine.Memory < HostMemory(c.Profile) {
		out = append(out, fmt.Sprintf("主机可用内存 %s 低于 %s 档建议的 %s；可以继续使用，但建议开启 swap 或降到更低档位", HumanBytes(machine.Memory), c.Profile, HumanBytes(HostMemory(c.Profile))))
	}
	if machine.Memory > 0 && machine.Swap == 0 && machine.Memory <= 4*1024*MiB {
		out = append(out, "主机未检测到 swap；2–4 GiB 主机建议至少开启 1 GiB swap 以缓冲构建峰值")
	}
	if machine.CPUs > 0 && machine.CPUs < c.Core.CPU {
		out = append(out, fmt.Sprintf("可见 CPU %.2g 低于配置的 %.2g；构建与预览会变慢，但不影响正确性", machine.CPUs, c.Core.CPU))
	}
	if c.Core.Memory > machine.Memory && machine.Memory > 0 {
		out = append(out, fmt.Sprintf("容器内存上限 %s 大于可见主机内存 %s；容器可能被宿主 OOM 终止", HumanBytes(c.Core.Memory), HumanBytes(machine.Memory)))
	}
	return out
}

func HumanBytes(b Bytes) string {
	for _, unit := range []struct {
		name string
		size Bytes
	}{{"GiB", 1024 * MiB}, {"MiB", MiB}, {"KiB", 1024}} {
		if b > 0 && b%unit.size == 0 {
			return strconv.FormatInt(int64(b/unit.size), 10) + unit.name
		}
	}
	return strconv.FormatInt(int64(b), 10) + "B"
}

// RuntimeYAML writes the resolved file back with a revision comment. It is the
// same document the core reads, so compose limits cannot drift from it.
func RuntimeYAML(c Config) ([]byte, error) {
	raw, err := yaml.Marshal(c)
	if err != nil {
		return nil, err
	}
	return append([]byte("# 固定资源配置；profile: "+c.Profile+"; revision: "+c.Revision()+"\n"), raw...), nil
}

// ComposeOverride emits only the resource fields for docker compose. Images,
// mounts, identities and security policy stay in the deploy templates.
func ComposeOverride(c Config) ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	value := map[string]any{
		"x-sedge-resources": map[string]any{"schemaVersion": 1, "profile": c.Profile, "revision": c.Revision()},
		"services": map[string]any{
			"core": map[string]any{
				"mem_limit":     int64(c.Core.Memory),
				"memswap_limit": int64(c.Core.Memory),
				"cpus":          strconv.FormatFloat(c.Core.CPU, 'f', -1, 64),
				"environment": map[string]string{
					"GOMEMLIMIT": HumanBytes(c.Core.GoMemoryTarget),
					"GOMAXPROCS": strconv.Itoa(int(math.Ceil(c.Core.CPU))),
				},
			},
			"updater": map[string]any{
				"mem_limit": int64(c.Updater.Memory),
				"cpus":      strconv.FormatFloat(c.Updater.CPU, 'f', -1, 64),
			},
		},
	}
	raw, err := yaml.Marshal(value)
	if err != nil {
		return nil, err
	}
	return append([]byte("# 与 compose.go.yml 合并；档位与容器限额来自同一份 resources.yaml。\n"), raw...), nil
}
