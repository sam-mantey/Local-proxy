// Package uiprefs persists desktop UI preferences (history filter, table
// layout, split positions, window geometry) in ui.json in the config
// directory. Values are opaque JSON strings owned by the frontend.
package uiprefs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Store is a small key/value file. It is safe for concurrent use.
type Store struct {
	path string
	mu   sync.Mutex
	data map[string]string
}

// Load reads ui.json from dir. A missing or corrupt file yields an empty store.
func Load(dir string) *Store {
	s := &Store{path: filepath.Join(dir, "ui.json"), data: map[string]string{}}
	if b, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(b, &s.data)
		if s.data == nil {
			s.data = map[string]string{}
		}
	}
	return s
}

// All returns a copy of every preference.
func (s *Store) All() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.data))
	for k, v := range s.data {
		out[k] = v
	}
	return out
}

// Get returns the value for key ("" if unset).
func (s *Store) Get(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[key]
}

// Set stores value under key and writes the file atomically.
func (s *Store) Set(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data[key] == value {
		return nil
	}
	s.data[key] = value
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Window is the remembered main-window geometry.
type Window struct {
	W         int  `json:"w"`
	H         int  `json:"h"`
	Maximised bool `json:"max"`
}

// WindowKey is the preference key holding a Window.
const WindowKey = "window"

// Window returns the saved geometry, or def when none (or nonsense) is stored.
func (s *Store) Window(def Window, minW, minH int) Window {
	var w Window
	if err := json.Unmarshal([]byte(s.Get(WindowKey)), &w); err != nil || w.W < minW || w.H < minH || w.W > 16384 || w.H > 16384 {
		return Window{W: def.W, H: def.H, Maximised: w.Maximised && err == nil}
	}
	return w
}
