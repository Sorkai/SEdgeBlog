package imageprocess

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRealMediaInspection(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	probe, e := exec.LookPath("ffprobe")
	if e != nil {
		t.Skip("ffprobe not installed")
	}
	ffmpeg, e := exec.LookPath("ffmpeg")
	if e != nil {
		t.Skip("ffmpeg not installed")
	}
	audio := filepath.Join(root, "tone.mp3")
	cmd := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=1000:duration=0.1", "-c:a", "libmp3lame", audio)
	if output, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("audio fixture %v %s", e, output)
	}
	inspected, e := Inspect(ctx, audio, "audio", probe)
	if e != nil || inspected.MIME != "audio/mpeg" || !inspected.Playable {
		t.Fatalf("audio inspect %v %v", inspected, e)
	}
	wrong := filepath.Join(root, "wrong.bin")
	if e = os.WriteFile(wrong, []byte("ID3not a valid audio stream"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = Inspect(ctx, wrong, "audio", probe); e == nil {
		t.Fatal("invalid audio container accepted")
	}
	symlink := filepath.Join(root, "link.mp3")
	if e = os.Symlink(audio, symlink); e != nil {
		t.Fatal(e)
	}
	if _, e = Inspect(ctx, symlink, "audio", probe); e == nil {
		t.Fatal("symlink input accepted")
	}
}
