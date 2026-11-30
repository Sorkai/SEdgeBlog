package updaterhost

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
	"golang.org/x/sys/unix"
)

// RecoveryState captures the exact pre-update rollback coordinates on disk so
// a sidecar restart mid-StateRestarting can verify health or restore `.env.bak`.
type RecoveryState struct {
	RunID         string `json:"runId"`
	OldImageRef   string `json:"oldImageRef"`
	OldImageID    string `json:"oldImageId,omitempty"`
	EnvBackupPath string `json:"envBackupPath"`
}

// State is the sidecar's durable memory. It survives a core restart, which is
// exactly when the admin page reconnects and asks what happened.
type State struct {
	Managed   bool           `json:"managed"`
	Current   string         `json:"current"`
	Latest    string         `json:"latest"`
	CheckedAt string         `json:"checkedAt"`
	Run       *updater.Run   `json:"run"`
	Recovery  *RecoveryState `json:"recovery,omitempty"`
}

type Store struct {
	path string
	mu   sync.Mutex
}

func NewStore(dir string) *Store {
	return &Store{path: filepath.Join(dir, "state.json")}
}

func readRegularBounded(path string, maxBytes int64) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("file is not a regular file")
	}
	if info.Size() > maxBytes {
		return nil, errors.New("file exceeds size limit")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, errors.New("file exceeds size limit")
	}
	return raw, nil
}

func (s *Store) Load() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var state State
	raw, err := readRegularBounded(s.path, 1<<20)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOENT) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err = json.Unmarshal(raw, &state); err != nil {
		return State{}, errors.New("updater state unreadable")
	}
	state.Managed = true
	return state, nil
}

func (s *Store) Save(state State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state.Managed = true
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(s.path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".state-")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if _, err = temp.Write(raw); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Chmod(name, 0600); err != nil {
		return err
	}
	if err = os.Rename(name, s.path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func (s *Store) Cleanup() {
	// A run that was mid-flight when the sidecar died has no owner any more.
	// Report it as failed instead of leaving "restarting" forever.
	state, err := s.Load()
	if err != nil || state.Run == nil {
		return
	}
	if !state.Run.Terminal() && state.Run.State != updater.StateIdle {
		state.Run.State = updater.StateFailed
		state.Run.Message = "更新边车重启，未能确认上一个任务的结果"
		state.Run.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		state.Recovery = nil
		if saveErr := s.Save(state); saveErr != nil {
			slog.Warn("failed to persist cleanup state", "error", saveErr.Error())
		}
	}
}
