package config

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/executor"
)

// LoadExecutors builds the in-process executor. Every processor is optional:
// a missing binary disables that capability instead of failing startup, so a
// text-only blog still runs without libvips or Node.
func LoadExecutors(ctx context.Context, db *database.Store) (*executor.Manager, error) {
	dataDir := filepath.Dir(db.Path)
	root := os.Getenv("SEDGE_EXECUTOR_ROOT")
	if root == "" {
		root = filepath.Join(dataDir, "executor-tasks")
	}
	absoluteRoot, e := filepath.Abs(root)
	if e != nil {
		return nil, e
	}
	workRoot := os.Getenv("SEDGE_TMP_DIR")
	if workRoot == "" {
		workRoot = filepath.Join(dataDir, "tmp")
	}
	workRoot, e = filepath.Abs(workRoot)
	if e != nil {
		return nil, e
	}
	codeRoot := os.Getenv("SEDGE_CODE_ROOT")
	if codeRoot == "" {
		codeRoot = "."
	}
	codeRoot, e = filepath.Abs(codeRoot)
	if e != nil {
		return nil, e
	}
	node := resolveBinary("SEDGE_NODE_BIN", "node")
	media := resolveBinary("SEDGE_IMAGE_BIN", "sedge-image")
	ffprobe := resolveBinary("SEDGE_FFPROBE", "ffprobe")
	manager := executor.New(db, executor.Options{
		Root:     absoluteRoot,
		Node:     node,
		CodeRoot: codeRoot,
		Media:    media,
		FFprobe:  ffprobe,
		WorkRoot: workRoot,
	})
	if e = manager.Initialize(ctx); e != nil {
		return nil, e
	}
	return manager, nil
}

func resolveBinary(env, fallback string) string {
	value := os.Getenv(env)
	if value == "" {
		value = fallback
	}
	if resolved, e := exec.LookPath(value); e == nil {
		return resolved
	}
	return value
}

// ProbeImageProcessor runs the bundled binary once and returns its version.
// A missing or failing binary disables image processing; it never blocks the
// core from serving text.
func ProbeImageProcessor(binary string) string {
	if binary == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "--version")
	command.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	output, err := command.Output()
	if err != nil {
		return ""
	}
	version := strings.TrimSpace(string(output))
	if len(version) == 0 || len(version) > 120 {
		return ""
	}
	return version
}

// LoadRuntimeDigest returns the theme runtime identity used to freeze theme
// snapshots. Precedence: an explicit environment value, the digest written into
// the image at build time, then a one-off Node call in a developer checkout.
// An empty digest disables theme installation instead of inventing an identity.
func LoadRuntimeDigest(node, codeRoot string) string {
	if value := strings.TrimSpace(os.Getenv("SEDGE_THEME_RUNTIME_DIGEST")); value != "" {
		return value
	}
	if codeRoot == "" {
		return ""
	}
	if raw, err := os.ReadFile(filepath.Join(codeRoot, "tools", "runtime-digest.txt")); err == nil {
		value := strings.TrimSpace(string(raw))
		if validDigest(value) {
			return value
		}
	}
	script := filepath.Join(codeRoot, "tools", "print-runtime-digest.ts")
	if _, err := os.Stat(script); err != nil {
		return ""
	}
	if _, err := os.Stat(node); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, "--import", "tsx", script)
	command.Dir = codeRoot
	command.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + codeRoot, "NODE_ENV=production"}
	output, err := command.Output()
	if err != nil {
		return ""
	}
	value := strings.TrimSpace(string(output))
	if !validDigest(value) {
		return ""
	}
	return value
}

func validDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
