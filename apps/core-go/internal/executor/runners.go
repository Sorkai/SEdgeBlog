package executor

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/mediaprobe"
)

func (m *Manager) runNode(ctx context.Context, kind, input, output string, spec KindSpec) error {
	entry := filepath.Join(m.Options.CodeRoot, "tools", "executor-entry.ts")
	if info, err := os.Stat(entry); err != nil || !info.Mode().IsRegular() {
		return errors.New("executor entry missing")
	}
	work, err := os.MkdirTemp(m.workRoot(), "node-"+kind+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + work,
		"TMPDIR=" + work,
		"NODE_ENV=production",
		"ASTRO_TELEMETRY_DISABLED=1",
		"NODE_OPTIONS=--max-old-space-size=" + nodeMaxOldSpaceMB(),
		"SEDGE_EXECUTOR_WORK=" + work,
	}
	return RunProcess(ctx, ProcessSpec{
		Path:           m.Options.Node,
		Args:           []string{"--import", "tsx", entry},
		Dir:            m.Options.CodeRoot,
		Env:            env,
		Input:          input,
		Output:         output,
		Timeout:        spec.Timeout,
		MaxOutputBytes: spec.MaxOutput,
	})
}

func nodeMaxOldSpaceMB() string {
	raw := strings.TrimSpace(os.Getenv("SEDGE_NODE_MAX_OLD_SPACE_MB"))
	if raw == "" {
		return "512"
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 256 || v > 8192 {
		return "512"
	}
	return strconv.Itoa(v)
}

func (m *Manager) runMedia(ctx context.Context, kind, input, output string, spec KindSpec) error {
	work, err := os.MkdirTemp(m.workRoot(), "media-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + work,
		"TMPDIR=" + work,
		"SEDGE_IMAGE_WORK=" + work,
		"SEDGE_EXECUTOR_THREADS=1",
		"VIPS_CONCURRENCY=1",
		"GOMEMLIMIT=96MiB",
		"MALLOC_ARENA_MAX=2",
	}
	if m.Options.FFprobe != "" {
		env = append(env, "SEDGE_FFPROBE="+m.Options.FFprobe)
	}
	return RunProcess(ctx, ProcessSpec{
		Path:           m.Options.Media,
		Dir:            work,
		Env:            env,
		Input:          input,
		Output:         output,
		Timeout:        spec.Timeout,
		MaxOutputBytes: spec.MaxOutput,
	})
}

// runInspect executes inside the core: signature sniffing plus an ffprobe call
// for audio/video. It never blocks on another process for images or PDFs.
func (m *Manager) runInspect(ctx context.Context, input, output string, spec KindSpec) error {
	work, err := os.MkdirTemp(m.workRoot(), "inspect-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	files, err := ExtractInput(input, work, spec.InputLimits)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(files["inspect.json"])
	if err != nil {
		return err
	}
	var request protocol.InspectRequest
	if json.Unmarshal(raw, &request) != nil || request.SchemaVersion != 1 || protocol.KindLimit(request.Kind) == 0 {
		return errors.New("inspection input invalid")
	}
	result, err := mediaprobe.Inspect(ctx, files["source.bin"], request.Kind, m.Options.FFprobe)
	if err != nil {
		return &OutputError{Code: "INSPECT_FAILED", Reason: err.Error()}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return os.WriteFile(output, encoded, 0600)
}

func (m *Manager) workRoot() string {
	if m.Options.WorkRoot != "" {
		return m.Options.WorkRoot
	}
	return m.Root
}

// ExtractInput streams the v2 manifest written by CreateInput and materialises
// each declared file into directory without loading the whole archive into
// memory. Digests are rechecked so a corrupted copy can never reach a processor.
func ExtractInput(input, directory string, limits map[string]int64) (map[string]string, error) {
	source, err := os.Open(input)
	if err != nil {
		return nil, err
	}
	defer func() { _ = source.Close() }()
	reader := bufio.NewReaderSize(source, 65537)
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) > 65536 {
		return nil, errors.New("executor input header invalid")
	}
	var manifest InputManifest
	if json.Unmarshal(line, &manifest) != nil || manifest.SchemaVersion != 2 {
		return nil, errors.New("executor input header invalid")
	}
	if len(manifest.Files) != len(limits) {
		return nil, errors.New("executor input roles mismatch")
	}
	out := make(map[string]string, len(manifest.Files))
	for _, file := range manifest.Files {
		if file.Name == "" || file.Name != filepath.Base(file.Name) || strings.ContainsAny(file.Name, `/\`) {
			return nil, errors.New("executor input role invalid")
		}
		limit, ok := limits[file.Name]
		if !ok || file.Size < 0 || file.Size > limit || len(file.SHA256) != 64 {
			return nil, errors.New("executor input role invalid")
		}
		if _, dup := out[file.Name]; dup {
			return nil, errors.New("executor input role duplicate")
		}
		path := filepath.Join(directory, file.Name)
		dest, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		hash := sha256.New()
		written, copyErr := io.CopyN(io.MultiWriter(dest, hash), reader, file.Size)
		closeErr := dest.Close()
		if copyErr != nil || closeErr != nil || written != file.Size {
			_ = os.Remove(path)
			return nil, errors.New("executor input truncated")
		}
		if hex.EncodeToString(hash.Sum(nil)) != file.SHA256 {
			_ = os.Remove(path)
			return nil, errors.New("executor input digest invalid")
		}
		out[file.Name] = path
	}
	if _, extraErr := reader.ReadByte(); extraErr != io.EOF {
		return nil, errors.New("executor input trailing bytes")
	}
	return out, nil
}
