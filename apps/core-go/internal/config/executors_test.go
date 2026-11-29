package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeImageProcessorFailsClosed(t *testing.T) {
	if version := ProbeImageProcessor(filepath.Join(t.TempDir(), "missing")); version != "" {
		t.Fatalf("missing binary reported a version: %q", version)
	}
	script := filepath.Join(t.TempDir(), "fake-image")
	if e := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'libvips-8.18.6-vips-image-v2\\n'\n"), 0700); e != nil {
		t.Fatal(e)
	}
	if version := ProbeImageProcessor(script); version != "libvips-8.18.6-vips-image-v2" {
		t.Fatalf("probe %q", version)
	}
	failing := filepath.Join(t.TempDir(), "failing-image")
	if e := os.WriteFile(failing, []byte("#!/bin/sh\nexit 3\n"), 0700); e != nil {
		t.Fatal(e)
	}
	if version := ProbeImageProcessor(failing); version != "" {
		t.Fatalf("failing binary reported a version: %q", version)
	}
}

func TestRuntimeDigestPrefersBuiltInFile(t *testing.T) {
	root := t.TempDir()
	if e := os.MkdirAll(filepath.Join(root, "tools"), 0700); e != nil {
		t.Fatal(e)
	}
	digest := strings.Repeat("a", 64)
	if e := os.WriteFile(filepath.Join(root, "tools", "runtime-digest.txt"), []byte(digest+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if got := LoadRuntimeDigest(filepath.Join(root, "missing-node"), root); got != digest {
		t.Fatalf("digest %q", got)
	}
	if got := LoadRuntimeDigest(filepath.Join(root, "missing-node"), t.TempDir()); got != "" {
		t.Fatalf("digest from empty checkout %q", got)
	}
}

func TestRuntimeDigestEnvironmentWins(t *testing.T) {
	digest := strings.Repeat("b", 64)
	t.Setenv("SEDGE_THEME_RUNTIME_DIGEST", digest)
	if got := LoadRuntimeDigest("node", t.TempDir()); got != digest {
		t.Fatalf("environment digest ignored: %q", got)
	}
}
