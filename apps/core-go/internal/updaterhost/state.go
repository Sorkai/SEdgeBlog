package updaterhost

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
)

// State is the sidecar's durable memory. It survives a core restart, which is
// exactly when the admin page reconnects and asks what happened.
type State struct {
	Managed   bool         `json:"managed"`
	Current   string       `json:"current"`
	Latest    string       `json:"latest"`
	CheckedAt string       `json:"checkedAt"`
	Run       *updater.Run `json:"run"`
}

type Store struct {
	path string
	mu   sync.Mutex
}

func NewStore(dir string) *Store {
	return &Store{path: filepath.Join(dir, "state.json")}
}

func (s *Store) Load() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var state State
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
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
	return os.Rename(name, s.path)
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
		_ = s.Save(state)
	}
}
