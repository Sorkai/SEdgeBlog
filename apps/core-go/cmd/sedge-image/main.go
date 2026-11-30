package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/imageprocess"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--describe" {
		data := version.JSON()
		data["processorVersion"] = imageprocess.ProcessorVersion()
		if json.NewEncoder(os.Stdout).Encode(data) != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(imageprocess.ProcessorVersion())
		return
	}
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	if err := lowerOomPriority(); err != nil {
		// Best effort only: a kernel without writable procfs must not break
		// image processing. The core's queue and byte limits remain the guard.
		fmt.Fprintln(os.Stderr, "OOM_ADJ_UNAVAILABLE")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	work := os.Getenv("SEDGE_IMAGE_WORK")
	if work == "" {
		work = "/work"
	}
	ffprobe := os.Getenv("SEDGE_FFPROBE")
	if ffprobe == "" {
		ffprobe = "/usr/bin/ffprobe"
	}
	options := imageprocess.RunOptions{WorkRoot: work, FFprobe: ffprobe}
	if e := imageprocess.Run(ctx, os.Stdin, os.Stdout, options); e != nil {
		fmt.Fprintln(os.Stderr, `{"error":{"code":"MEDIA_EXECUTOR_FAILED"}}`)
		os.Exit(1)
	}
}

func lowerOomPriority() error {
	return os.WriteFile("/proc/self/oom_score_adj", []byte("500"), 0644)
}
