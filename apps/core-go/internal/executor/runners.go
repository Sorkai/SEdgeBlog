package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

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

// ExtractInput reads the v2 manifest written by CreateInput and materialises the
// declared files into directory. Digests are rechecked so a corrupted copy can
// never reach a processor.
func ExtractInput(input, directory string, limits map[string]int64) (map[string]string, error) {
	manifest, payload, err := readManifest(input)
	if err != nil {
		return nil, err
	}
	if len(manifest.Files) != len(limits) {
		return nil, errors.New("executor input roles mismatch")
	}
	out := map[string]string{}
	for _, file := range manifest.Files {
		limit, ok := limits[file.Name]
		if !ok || file.Size < 0 || file.Size > limit {
			return nil, errors.New("executor input role invalid")
		}
		offset := int64(0)
		for _, prior := range manifest.Files {
			if prior.Name == file.Name {
				break
			}
			offset += prior.Size
		}
		if offset+file.Size > int64(len(payload)) {
			return nil, errors.New("executor input truncated")
		}
		path := filepath.Join(directory, file.Name)
		if err = os.WriteFile(path, payload[offset:offset+file.Size], 0600); err != nil {
			return nil, err
		}
		out[file.Name] = path
	}
	return out, nil
}

func readManifest(path string) (InputManifest, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return InputManifest{}, nil, err
	}
	newline := -1
	for i, b := range raw {
		if b == '\n' {
			newline = i
			break
		}
		if i > 65536 {
			break
		}
	}
	if newline < 0 || newline > 65536 {
		return InputManifest{}, nil, errors.New("executor input header invalid")
	}
	var manifest InputManifest
	if json.Unmarshal(raw[:newline], &manifest) != nil || manifest.SchemaVersion != 2 {
		return InputManifest{}, nil, errors.New("executor input header invalid")
	}
	return manifest, raw[newline+1:], nil
}
