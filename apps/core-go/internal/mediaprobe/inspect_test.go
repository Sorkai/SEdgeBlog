package mediaprobe

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

const pngHeader = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"

func writeFile(t *testing.T, name string, body []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mp4Header() []byte {
	body := make([]byte, 64)
	copy(body[4:], []byte("ftypisom"))
	return body
}

// fakeProbe writes an ffprobe stand-in. The base name must be exactly "ffprobe"
// because Inspect refuses to run anything else.
func fakeProbe(t *testing.T, payload string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "ffprobe")
	if err := os.WriteFile(path, []byte("#!/bin/sh\ncat <<'JSON'\n"+payload+"\nJSON\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInspectAcceptsImageBySignature(t *testing.T) {
	path := writeFile(t, "a.png", []byte(pngHeader+"payload"))
	result, err := Inspect(context.Background(), path, "image", "")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if result.MIME != "image/png" || result.Ext != "png" {
		t.Fatalf("MIME/Ext = %q/%q, want image/png/png", result.MIME, result.Ext)
	}
	if got := result.PeakRSSKiB; got <= 0 {
		t.Errorf("PeakRSSKiB = %d, want the resident high-water mark", got)
	}
}

func TestInspectRejectsMismatchedOrEmptyFiles(t *testing.T) {
	cases := []struct {
		name string
		body []byte
		kind string
		want string
	}{
		{"empty", nil, "image", "文件超过该类型的大小限制"},
		{"unknown signature", []byte("just some text"), "image", "文件内容与名称或声明类型不符，请重新导出文件"},
		{"image declared as video", []byte(pngHeader + "payload"), "video", "文件内容与名称或声明类型不符，请重新导出文件"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := writeFile(t, "asset.bin", c.body)
			_, err := Inspect(context.Background(), path, c.kind, "")
			if err == nil || err.Error() != c.want {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}

func TestInspectRequiresExecutableFFprobe(t *testing.T) {
	path := writeFile(t, "clip.mp4", mp4Header())
	for _, probe := range []string{"", "ffprobe", "/usr/local/bin/ffmpeg"} {
		_, err := Inspect(context.Background(), path, "video", probe)
		if err == nil || err.Error() != "音视频检查未完成，请检查文件与媒体组件" {
			t.Errorf("Inspect(ffprobe=%q) error = %v, want the media component message", probe, err)
		}
	}
}

func TestInspectProbesStreams(t *testing.T) {
	path := writeFile(t, "clip.mp4", mp4Header())
	const playable = `{"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080}],"format":{"duration":"12.500000"}}`
	result, err := Inspect(context.Background(), path, "video", fakeProbe(t, playable))
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if !result.Playable {
		t.Error("Playable = false, want true for h264 in mp4")
	}
	if result.Width == nil || result.Height == nil || *result.Width != 1920 || *result.Height != 1080 {
		t.Fatalf("dimensions = %v x %v, want 1920 x 1080", result.Width, result.Height)
	}
}

func TestInspectFlagsUnplayableCodecWithoutFailing(t *testing.T) {
	path := writeFile(t, "clip.mp4", mp4Header())
	const hevc = `{"streams":[{"codec_type":"video","codec_name":"hevc","width":1280,"height":720}],"format":{"duration":"3"}}`
	result, err := Inspect(context.Background(), path, "video", fakeProbe(t, hevc))
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if result.Playable {
		t.Error("Playable = true, want false for hevc in mp4")
	}
}

func TestInspectRejectsOutOfRangeMedia(t *testing.T) {
	path := writeFile(t, "clip.mp4", mp4Header())
	cases := map[string]string{
		"too long":   `{"streams":[{"codec_type":"video","codec_name":"h264","width":640,"height":360}],"format":{"duration":"90000"}}`,
		"too wide":   `{"streams":[{"codec_type":"video","codec_name":"h264","width":20000,"height":360}],"format":{"duration":"3"}}`,
		"no streams": `{"streams":[],"format":{"duration":"3"}}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Inspect(context.Background(), path, "video", fakeProbe(t, payload))
			if err == nil || err.Error() != "音视频容器无效或超出尺寸/时长上限" {
				t.Fatalf("error = %v, want the range message", err)
			}
		})
	}
}

func TestInspectRejectsBrokenProbeOutput(t *testing.T) {
	path := writeFile(t, "clip.mp4", mp4Header())
	_, err := Inspect(context.Background(), path, "video", fakeProbe(t, "not json"))
	if err == nil || err.Error() != "音视频检查未完成，请重新导出文件" {
		t.Fatalf("error = %v, want the malformed-probe message", err)
	}
}

func TestInspectRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	if _, err := Inspect(context.Background(), dir, "image", ""); err == nil {
		t.Fatal("a directory was accepted as an image")
	}
}
