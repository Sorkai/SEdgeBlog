// Command sedge-updater is the optional update sidecar. It is the only process
// that mounts the Docker socket, and it exposes nothing but a Unix socket.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updaterhost"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case "version", "--version", "self-test":
			fmt.Println(version.Version)
			return nil
		case "--describe":
			return json.NewEncoder(os.Stdout).Encode(version.JSON())
		}
	}
	if len(os.Args) != 1 {
		return fmt.Errorf("sedge-updater 不接受参数")
	}
	options, err := updaterhost.FromEnv()
	if err != nil {
		return err
	}
	engine, err := updaterhost.NewEngine(options)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	err = updaterhost.Serve(ctx, engine, options.Socket)
	engine.Wait()
	return err
}
