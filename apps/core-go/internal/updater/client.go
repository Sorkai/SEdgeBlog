package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
)

var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,160}$`)

// Client speaks to the sidecar over its Unix socket. The socket is mounted
// into the core container; a missing socket means the sidecar is not running,
// which is a supported state, not a failure of the blog.
type Client struct {
	socket string
	http   *http.Client
}

func NewClient(socket string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := &net.Dialer{}
			return d.DialContext(ctx, "unix", socket)
		},
		// The sidecar is local and single-purpose; do not inherit proxy
		// environment variables through the default transport.
		Proxy: nil,
	}
	return &Client{socket: socket, http: &http.Client{Transport: transport}}
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	if c == nil || c.socket == "" {
		return Unavailable
	}
	var body io.Reader
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://updater"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return err
		}
		return Unavailable
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		var failure Error
		if json.Unmarshal(raw, &failure) == nil && failure.Message != "" {
			return &failure
		}
		return fmt.Errorf("updater answered HTTP %d", response.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err = json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("updater response invalid: %w", err)
	}
	return nil
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	var out Status
	e := c.call(ctx, http.MethodGet, "/v1/status", nil, &out)
	return out, e
}

func (c *Client) Check(ctx context.Context) (CheckResult, error) {
	var out CheckResult
	e := c.call(ctx, http.MethodGet, "/v1/check", nil, &out)
	return out, e
}

func (c *Client) Apply(ctx context.Context, tag string) (Run, error) {
	var out Run
	if !StableTag(tag) {
		return out, &Error{Code: "INVALID_TAG", Message: "只能安装 vX.Y.Z 稳定版本"}
	}
	e := c.call(ctx, http.MethodPost, "/v1/apply", ApplyRequest{Tag: tag}, &out)
	return out, e
}

func (c *Client) Run(ctx context.Context, id string) (Run, error) {
	var out Run
	if !runIDPattern.MatchString(id) {
		return out, &Error{Code: "INVALID_RUN", Message: "更新任务编号无效"}
	}
	e := c.call(ctx, http.MethodGet, "/v1/runs/"+id, nil, &out)
	return out, e
}
