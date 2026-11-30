// Package mediaprobe is the pure-Go half of attachment inspection: file
// signature sniffing plus an optional ffprobe call for audio and video. It links
// no imaging library, so the resident core can use it without libvips.
package mediaprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
)

// Inspect validates the file itself, then probes streams when the kind needs it.
// Errors are user-facing Chinese messages; callers map them to HTTP failures.
func Inspect(ctx context.Context, path, kind, ffprobe string) (protocol.InspectResult, error) {
	result := protocol.InspectResult{}
	before, e := os.Lstat(path)
	if e != nil || !before.Mode().IsRegular() {
		return result, errors.New("上传文件不完整，请重新选择")
	}
	f, e := os.Open(path)
	if e != nil {
		return result, errors.New("上传文件不完整，请重新选择")
	}
	info, e := f.Stat()
	if e != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > protocol.KindLimit(kind) {
		f.Close()
		return result, errors.New("文件超过该类型的大小限制")
	}
	head := make([]byte, 4096)
	n, _ := io.ReadFull(f, head)
	f.Close()
	result.MIME, result.Ext = protocol.Signature(head[:n])
	if result.MIME == "" {
		return result, errors.New("文件内容与名称或声明类型不符，请重新导出文件")
	}
	found, ok := protocol.Types[result.MIME]
	if !ok || found.Kind != kind {
		return result, errors.New("文件内容与名称或声明类型不符，请重新导出文件")
	}
	if kind == "image" || kind == "pdf" {
		result.PeakRSSKiB = PeakRSSKiB()
		return result, nil
	}
	if ffprobe == "" || !filepath.IsAbs(ffprobe) || filepath.Base(ffprobe) != "ffprobe" {
		return result, errors.New("音视频检查未完成，请检查文件与媒体组件")
	}
	output, code, peak, e := probeCommand(ctx, ffprobe, path)
	if e != nil || code != 0 {
		return result, errors.New("音视频检查未完成，请检查文件与媒体组件")
	}
	var data struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if json.Unmarshal([]byte(output), &data) != nil {
		return result, errors.New("音视频检查未完成，请重新导出文件")
	}
	duration, durErr := strconv.ParseFloat(data.Format.Duration, 64)
	if data.Format.Duration != "" && durErr != nil {
		return result, errors.New("音视频容器无效或超出尺寸/时长上限")
	}
	if len(data.Streams) == 0 || math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 || duration > 86400 {
		return result, errors.New("音视频容器无效或超出尺寸/时长上限")
	}
	videos, audios := 0, 0
	playable := true
	for _, s := range data.Streams {
		switch s.CodecType {
		case "video":
			videos++
			if s.Width <= 0 || s.Height <= 0 || s.Width > protocol.DimensionLimit || s.Height > protocol.DimensionLimit {
				return result, errors.New("音视频容器无效或超出尺寸/时长上限")
			}
			if result.Width == nil {
				w, h := s.Width, s.Height
				result.Width, result.Height = &w, &h
			}
			allowed := "vp8 vp9 av1"
			if result.MIME == "video/mp4" {
				allowed = "h264"
			}
			if !word(allowed, s.CodecName) {
				playable = false
			}
		case "audio":
			audios++
			allowed := "mp3 aac vorbis opus"
			if kind == "video" {
				allowed = "opus vorbis"
				if result.MIME == "video/mp4" {
					allowed = "aac mp3"
				}
			}
			if !word(allowed, s.CodecName) {
				playable = false
			}
		}
	}
	if kind == "audio" {
		playable = playable && videos == 0 && audios > 0
	} else {
		playable = playable && videos > 0
	}
	result.Playable, result.PeakRSSKiB = playable, peak
	return result, nil
}

func word(words, s string) bool {
	for _, w := range strings.Fields(words) {
		if s == w {
			return true
		}
	}
	return false
}

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if remaining := b.limit - b.Len(); remaining > 0 {
		if len(p) < remaining {
			b.Buffer.Write(p)
		} else {
			b.Buffer.Write(p[:remaining])
		}
	}
	return len(p), nil
}

func probeCommand(ctx context.Context, command, path string) (stdout string, code int, peak int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command,
		"-v", "error",
		"-protocol_whitelist", "file",
		"-probesize", "5000000",
		"-analyzeduration", "5000000",
		"-show_entries", "format=format_name,duration:stream=codec_type,codec_name,width,height",
		"-of", "json",
		"-i", path,
	)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return nil
	}
	out := &limitedBuffer{limit: 65536}
	stderr := &limitedBuffer{limit: 65536}
	cmd.Stdout = out
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	if err = cmd.Start(); err != nil {
		return "", -1, 0, errors.New("media command unavailable")
	}
	err = cmd.Wait()
	if cmd.ProcessState != nil {
		if usage, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok && usage != nil {
			peak = int64(usage.Maxrss)
			if runtime.GOOS == "darwin" {
				peak /= 1024
			}
		}
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return "", -1, peak, errors.New("media command unavailable")
		}
	}
	return out.String(), cmd.ProcessState.ExitCode(), peak, nil
}

// PeakRSSKiB reports the process high-water mark. It is advisory evidence, not
// a limit: the container memory ceiling remains the enforcement point.
func PeakRSSKiB() int64 {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return 0
	}
	rss := int64(usage.Maxrss)
	if runtime.GOOS == "darwin" {
		rss /= 1024
	}
	return rss
}
