package executor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// ErrTimeout marks a task whose child exceeded its deadline. The task fails and
// the core keeps serving; it never reports a timeout as an unknown result.
var ErrTimeout = errors.New("executor timed out")

// OutputError carries the child's own error code without leaking stderr text.
type OutputError struct {
	Code   string
	Reason string
}

func (e *OutputError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	return "executor failed"
}

// ProcessSpec is one on-demand child process. Every field is explicit: no shell
// string is ever assembled, and the child never inherits the core's environment.
type ProcessSpec struct {
	Path    string
	Args    []string
	Dir     string
	Env     []string
	Input   string
	Output  string
	Timeout time.Duration
	// MaxOutputBytes bounds the blob the child may return.
	MaxOutputBytes int64
}

type outputHeader struct {
	SchemaVersion int    `json:"schemaVersion"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
}

// RunProcess starts the child in its own process group, feeds it the input file
// and writes the returned blob to Output. A timeout or cancellation kills the
// whole group, so no grandchild survives a failed task.
func RunProcess(ctx context.Context, spec ProcessSpec) error {
	if spec.Path == "" {
		return errors.New("executor binary missing")
	}
	if spec.Timeout <= 0 {
		return errors.New("executor timeout missing")
	}
	runCtx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()
	command := exec.CommandContext(runCtx, spec.Path, spec.Args...)
	command.Dir = spec.Dir
	command.Env = spec.Env
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Kill the group, not just the leader: Astro and libvips both fork.
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		return nil
	}
	command.WaitDelay = 5 * time.Second
	input, err := os.Open(spec.Input)
	if err != nil {
		return err
	}
	defer input.Close()
	command.Stdin = input
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &boundedBuffer{limit: 64 << 10}
	command.Stderr = stderr
	if err = command.Start(); err != nil {
		return fmt.Errorf("executor start: %w", err)
	}
	decodeErr := writeOutput(stdout, spec.Output, spec.MaxOutputBytes)
	if decodeErr != nil {
		// Close stdout pipe immediately so a child blocked writing past the
		// pipe buffer after an invalid header receives SIGPIPE instead of
		// deadlocking Wait() until Timeout.
		_ = stdout.Close()
	}
	waitErr := command.Wait()
	if runCtx.Err() == context.DeadlineExceeded {
		_ = os.Remove(spec.Output)
		return ErrTimeout
	}
	if ctx.Err() != nil {
		_ = os.Remove(spec.Output)
		return ctx.Err()
	}
	// A child that failed before writing a header still knows why it failed.
	// Prefer its own code over "output header invalid", which would hide the
	// real reason from the admin page.
	if waitErr != nil {
		_ = os.Remove(spec.Output)
		code := errorCode(stderr.Bytes())
		if code == "" {
			code = "EXECUTOR_FAILED"
		}
		return &OutputError{Code: code}
	}
	if decodeErr != nil {
		return decodeErr
	}
	return nil
}

func writeOutput(stdout io.Reader, path string, limit int64) error {
	reader := bufio.NewReaderSize(stdout, 65537)
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) > 65536 {
		return errors.New("executor output header invalid")
	}
	var header outputHeader
	if json.Unmarshal(line, &header) != nil || header.SchemaVersion != 2 || header.Size < 0 || header.Size > limit || len(header.SHA256) != 64 {
		return errors.New("executor output header invalid")
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	written, copyErr := io.CopyN(io.MultiWriter(out, hash), reader, header.Size)
	if copyErr == nil {
		if _, extraErr := reader.ReadByte(); extraErr != io.EOF {
			copyErr = errors.New("executor output trailing bytes")
		}
	}
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil {
		os.Remove(path)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(path)
		return closeErr
	}
	if written != header.Size || hex.EncodeToString(hash.Sum(nil)) != header.SHA256 {
		os.Remove(path)
		return errors.New("executor output digest invalid")
	}
	return nil
}

func errorCode(stderr []byte) string {
	for _, line := range bytes.Split(stderr, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &envelope) == nil {
			code := strings.TrimSpace(envelope.Error.Code)
			if code != "" && len(code) <= 80 && strings.IndexFunc(code, func(r rune) bool { return r < 0x21 || r > 0x7e }) < 0 {
				return code
			}
		}
	}
	return ""
}

type boundedBuffer struct {
	data  bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if remaining := b.limit - b.data.Len(); remaining > 0 {
		if len(p) < remaining {
			b.data.Write(p)
		} else {
			b.data.Write(p[:remaining])
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) Bytes() []byte { return b.data.Bytes() }
