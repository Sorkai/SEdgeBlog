package safego

import (
	"fmt"
	"log/slog"
	"runtime/debug"
)

// Recover catches panics in background goroutines, logs the stack trace, and
// invokes an optional hook so a single panic cannot tear down the process.
func Recover(name string, onPanic func(any)) {
	if p := recover(); p != nil {
		slog.Error("background goroutine panic", "goroutine", name, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		if onPanic != nil {
			onPanic(p)
		}
	}
}
