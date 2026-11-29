package imageprocess

import (
	"context"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/mediaprobe"
)

// Inspect stays as the executor-side entry point; the implementation lives in
// the pure-Go mediaprobe package so the resident core can use it without libvips.
func Inspect(ctx context.Context, path, kind, ffprobe string) (protocol.InspectResult, error) {
	return mediaprobe.Inspect(ctx, path, kind, ffprobe)
}
