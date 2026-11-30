package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// childScript runs a shell fragment with the payload file as $1. The runner is
// what is under test, so using sh as the child keeps the assertions about the
// protocol instead of about libvips or Node.
func childScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "child.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\ncat >/dev/null\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func headerLine(t *testing.T, payload []byte, size int64, digest string) []byte {
	t.Helper()
	sum := sha256.Sum256(payload)
	if digest != "" {
		sum = [32]byte{}
		if raw, err := hex.DecodeString(digest); err == nil && len(raw) == 32 {
			copy(sum[:], raw)
		}
	}
	line, err := json.Marshal(outputHeader{SchemaVersion: 2, Size: size, SHA256: hex.EncodeToString(sum[:])})
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

func spec(t *testing.T, script string, args ...string) ProcessSpec {
	t.Helper()
	dir := t.TempDir()
	input := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(input, []byte("manifest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return ProcessSpec{
		Path:           script,
		Args:           args,
		Dir:            dir,
		Env:            []string{"PATH=/bin:/usr/bin"},
		Input:          input,
		Output:         filepath.Join(dir, "output.bin"),
		Timeout:        5 * time.Second,
		MaxOutputBytes: 1 << 20,
	}
}

func TestRunProcessWritesVerifiedOutput(t *testing.T) {
	payload := []byte(`{"ok":true}`)
	dir := t.TempDir()
	source := filepath.Join(dir, "stdout.bin")
	body := append(headerLine(t, payload, int64(len(payload)), ""), payload...)
	if err := os.WriteFile(source, body, 0o600); err != nil {
		t.Fatal(err)
	}
	s := spec(t, childScript(t, `cat "$1"`), source)

	if err := RunProcess(context.Background(), s); err != nil {
		t.Fatalf("RunProcess: %v", err)
	}
	got, err := os.ReadFile(s.Output)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("output = %q, want %q", got, payload)
	}
}

func TestRunProcessRejectsBadOutputContracts(t *testing.T) {
	payload := []byte("payload")
	cases := []struct {
		name string
		body []byte
		want string
	}{
		{"digest mismatch", append(headerLine(t, payload, int64(len(payload)), "0000000000000000000000000000000000000000000000000000000000000000"), payload...), "executor output digest invalid"},
		{"trailing bytes", append(append(headerLine(t, payload, int64(len(payload)), ""), payload...), []byte("extra")...), "executor output trailing bytes"},
		{"size over limit", append(headerLine(t, payload, 2<<20, ""), payload...), "executor output header invalid"},
		{"truncated payload", headerLine(t, payload, int64(len(payload)+5), ""), "EOF"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "stdout.bin")
			if err := os.WriteFile(source, c.body, 0o600); err != nil {
				t.Fatal(err)
			}
			s := spec(t, childScript(t, `cat "$1"`), source)
			err := RunProcess(context.Background(), s)
			if err == nil {
				t.Fatal("expected an error")
			}
			if _, statErr := os.Stat(s.Output); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("partial output left behind at %s", s.Output)
			}
			if !contains(err.Error(), c.want) {
				t.Errorf("error = %q, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestRunProcessSurfacesChildErrorCode(t *testing.T) {
	s := spec(t, childScript(t, `echo '{"error":{"code":"BUILD_FAILED"}}' >&2; exit 3`))
	err := RunProcess(context.Background(), s)
	var output *OutputError
	if !errors.As(err, &output) {
		t.Fatalf("error = %v, want *OutputError", err)
	}
	if output.Code != "BUILD_FAILED" {
		t.Fatalf("code = %q, want BUILD_FAILED", output.Code)
	}
}

func TestRunProcessFallsBackWhenChildKeepsStderrQuiet(t *testing.T) {
	s := spec(t, childScript(t, `exit 9`))
	err := RunProcess(context.Background(), s)
	var output *OutputError
	if !errors.As(err, &output) || output.Code != "EXECUTOR_FAILED" {
		t.Fatalf("error = %v, want EXECUTOR_FAILED", err)
	}
}

// The whole point of Setpgid is that a grandchild cannot keep the task alive.
// Without the group kill this test waits for WaitDelay (5s); with it, it returns
// as soon as the deadline fires.
func TestRunProcessKillsWholeGroupOnTimeout(t *testing.T) {
	s := spec(t, childScript(t, `(sleep 30) & wait`))
	s.Timeout = 300 * time.Millisecond
	start := time.Now()
	err := RunProcess(context.Background(), s)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("error = %v, want ErrTimeout", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took %s; the process group was probably not killed", elapsed)
	}
}

func TestRunProcessRejectsMissingConfiguration(t *testing.T) {
	if err := RunProcess(context.Background(), ProcessSpec{Timeout: time.Second}); err == nil {
		t.Error("missing path accepted")
	}
	if err := RunProcess(context.Background(), ProcessSpec{Path: "/bin/true"}); err == nil {
		t.Error("missing timeout accepted")
	}
}

func TestErrorCodeIgnoresUnusableLines(t *testing.T) {
	cases := map[string]string{
		"":                              "",
		"plain text":                    "",
		`{"error":{"code":""}}`:         "",
		`{"error":{"code":"BAD CODE"}}`: "",
		`{"error":{"code":"OK_CODE"}}`:  "OK_CODE",
		"noise\n{\"error\":{\"code\":\"SECOND\"}}\n": "SECOND",
	}
	for stderr, want := range cases {
		if got := errorCode([]byte(stderr)); got != want {
			t.Errorf("errorCode(%q) = %q, want %q", stderr, got, want)
		}
	}
}

func TestBoundedBufferKeepsPrefix(t *testing.T) {
	b := &boundedBuffer{limit: 4}
	if n, err := b.Write([]byte("abcdef")); n != 6 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if string(b.Bytes()) != "abcd" {
		t.Fatalf("buffer = %q, want abcd", b.Bytes())
	}
}

func TestExtractInputStreamsAndVerifiesDigest(t *testing.T) {
	dir := t.TempDir()
	srcMeta := filepath.Join(dir, "meta.json")
	srcBlob := filepath.Join(dir, "blob.bin")
	if err := os.WriteFile(srcMeta, []byte(`{"schemaVersion":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcBlob, []byte("binary-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "input.bin")
	if err := CreateInput(bundle, "inspect", map[string]string{
		"inspect.json": srcMeta,
		"source.bin":   srcBlob,
	}); err != nil {
		t.Fatalf("CreateInput: %v", err)
	}

	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files, err := ExtractInput(bundle, outDir, kinds["inspect"].InputLimits)
	if err != nil {
		t.Fatalf("ExtractInput: %v", err)
	}
	got, err := os.ReadFile(files["source.bin"])
	if err != nil || string(got) != "binary-payload" {
		t.Fatalf("extracted source.bin = %q, %v", got, err)
	}

	// Corrupt one byte in the payload and verify digest check rejects it.
	raw, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0xff
	corrupted := filepath.Join(dir, "corrupted.bin")
	if err := os.WriteFile(corrupted, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	corruptOut := filepath.Join(dir, "corrupt-out")
	if err := os.MkdirAll(corruptOut, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractInput(corrupted, corruptOut, kinds["inspect"].InputLimits); err == nil || !contains(err.Error(), "digest invalid") {
		t.Fatalf("corrupted input err = %v, want digest invalid", err)
	}
}

func TestManagerAvailableMediaConcurrentSafe(t *testing.T) {
	m := New(nil, Options{Media: "/nonexistent/sedge-image"})
	done := make(chan bool, 8)
	for i := 0; i < 8; i++ {
		go func() {
			done <- m.Available("media")
		}()
	}
	for i := 0; i < 8; i++ {
		if <-done {
			t.Fatal("expected unavailable media")
		}
	}
}

func TestExecutableResolvesBareCommandName(t *testing.T) {
	got, err := executable("sh")
	if err != nil || !filepath.IsAbs(got) {
		t.Fatalf("executable(sh) = %q, %v", got, err)
	}
}

func TestRunProcessRejectsFloodedStdoutWithoutDeadlock(t *testing.T) {
	// Child writes 256 KiB (>64KiB pipe buffer) with no newline; writeOutput
	// must fail cleanly via ReadSlice and cancel+close stdout without waiting for timeout.
	s := spec(t, childScript(t, `dd if=/dev/zero bs=1024 count=256 2>/dev/null | tr '\0' 'a'`))
	s.Timeout = 10 * time.Second
	start := time.Now()
	err := RunProcess(context.Background(), s)
	if err == nil {
		t.Fatal("expected flooded stdout to fail")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("RunProcess deadlocked for %s on flooded stdout", elapsed)
	}
}

func contains(haystack, needle string) bool { return strings.Contains(haystack, needle) }
