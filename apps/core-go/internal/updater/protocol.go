// Package updater is the protocol shared by the resident core and the
// `sedge-updater` sidecar. The core asks the sidecar over a Unix socket; there
// is no TCP listener, no signed envelope and no offline feed.
package updater

import (
	"errors"
	"strings"
	"time"
)

// State is the sidecar's view of one update attempt. A run is durable: the
// core may reconnect while the sidecar restarts the core container.
type State string

const (
	StateIdle       State = "idle"
	StateChecking   State = "checking"
	StatePulling    State = "pulling"
	StateBackingUp  State = "backing-up"
	StateRestarting State = "restarting"
	StateSucceeded  State = "succeeded"
	StateRolledBack State = "rolled_back"
	StateFailed     State = "failed"
)

// Run is one update attempt. From/To are image tags (`vX.Y.Z`), never digest
// slices: the repository is fixed by configuration and only stable tags are
// accepted.
type Run struct {
	ID         string `json:"id"`
	State      State  `json:"state"`
	From       string `json:"from"`
	To         string `json:"to"`
	BackupPath string `json:"backupPath"`
	Message    string `json:"message"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

func (r Run) Terminal() bool {
	return r.State == StateSucceeded || r.State == StateRolledBack || r.State == StateFailed
}

// Status is the sidecar's current answer for the admin page.
type Status struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	CheckedAt string `json:"checkedAt"`
	Run       *Run   `json:"run"`
}

// CheckResult is what the sidecar reports after listing registry tags.
type CheckResult struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	CheckedAt string `json:"checkedAt"`
}

// ApplyRequest asks for one specific stable tag. Anything else is rejected by
// both the core route schema and the sidecar.
type ApplyRequest struct {
	Tag string `json:"tag"`
}

// Error is the sidecar's structured failure. It never contains credentials or
// registry URLs with embedded tokens.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Unavailable means the socket is missing or the sidecar is not listening.
// The core treats it as "更新边车未启动" rather than a failed update.
var Unavailable = errors.New("updater unavailable")

// StableTag reports whether the tag is exactly vMAJOR.MINOR.PATCH. Floating
// tags such as `latest` or commit digests are never installable.
func StableTag(tag string) bool {
	if len(tag) < 6 || len(tag) > 64 || tag[0] != 'v' {
		return false
	}
	parts := strings.Split(tag[1:], ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || len(part) > 6 {
			return false
		}
		if len(part) > 1 && part[0] == '0' {
			return false
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

// CompareTags orders two stable tags by SemVer precedence. A valid X.Y.Z /
// vX.Y.Z version always sorts newer than a non-semver label (e.g. development
// or sha-xxxxxxxx).
func CompareTags(a, b string) int {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if okA != okB {
		if okA {
			return 1
		}
		return -1
	}
	if !okA {
		return strings.Compare(a, b)
	}
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func parseSemver(tag string) ([3]int, bool) {
	var out [3]int
	trimmed := strings.TrimPrefix(tag, "v")
	if !StableTag("v" + trimmed) {
		return out, false
	}
	parts := strings.Split(trimmed, ".")
	for i := 0; i < 3; i++ {
		out[i] = atoi(parts[i])
	}
	return out, true
}

func atoi(value string) int {
	n := 0
	for _, c := range value {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
		if n > 1_000_000 {
			return 1_000_000
		}
	}
	return n
}

// Now is the single timestamp format used across the socket protocol.
func Now() string { return time.Now().UTC().Format(time.RFC3339) }

// Deadline bounds a single sidecar call. Pulling and restarting happen in the
// sidecar's own goroutine, so the HTTP call only waits for acceptance.
const Deadline = 10 * time.Second

// LongDeadline covers a synchronous status poll that must read the durable run
// file from a busy sidecar.
const LongDeadline = 15 * time.Second
