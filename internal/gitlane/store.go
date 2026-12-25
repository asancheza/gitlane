package gitlane

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type Resource struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Action    string `json:"action"`
}

type Run struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"projectId"`
	Action    string     `json:"action"`
	Status    string     `json:"status"`
	Phase     string     `json:"phase"`
	Revision  string     `json:"revision"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	Log       string     `json:"log"`
	Error     string     `json:"error,omitempty"`
	Resources []Resource `json:"resources"`
}

type Store struct {
	mu   sync.RWMutex
	path string
	runs []Run
	lock *os.File
}

func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "runs.json"), runs: []Run{}}
	lock, err := os.OpenFile(filepath.Join(dir, "engine.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("run history already has a writer: %w", err)
	}
	s.lock = lock
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	content, err := os.ReadFile(s.path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(content, &s.runs); err != nil {
			return nil, fmt.Errorf("read run history: %w", err)
		}
		for i := range s.runs {
			if s.runs[i].Status == "running" {
				now := time.Now().UTC()
				s.runs[i].Status = "interrupted"
				s.runs[i].Error = "Engine restarted. Inspect any existing Job or applied resources before retrying."
				s.runs[i].EndedAt = &now
			}
		}
	}
	if err := s.save(s.runs); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

func (s *Store) Close() error {
	return s.lock.Close()
}

func (s *Store) List() []Run {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Run, len(s.runs))
	for i, run := range s.runs {
		result[i] = run
		result[i].Resources = append([]Resource{}, run.Resources...)
	}
	return result
}

func (s *Store) Put(run Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]Run{}, s.runs...)
	found := false
	for i := range next {
		if next[i].ID == run.ID {
			next[i] = run
			found = true
			break
		}
	}
	if !found {
		next = append([]Run{run}, next...)
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.runs = next
	return nil
}

func (s *Store) save(runs []Run) error {
	content, err := json.MarshalIndent(runs, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(s.path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(content)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(s.path+".tmp", s.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
