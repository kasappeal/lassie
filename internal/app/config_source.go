package app

import (
	"sync"

	"github.com/kasappeal/Collie/internal/domain"
)

// ConfigSource holds the active global configuration and pins an immutable
// snapshot for each running task run so a live reload never shifts a run's
// settings mid-execution.
type ConfigSource struct {
	mu        sync.Mutex
	current   domain.Config
	snapshots map[string]domain.Config
}

// NewConfigSource creates a configuration source seeded with initial.
func NewConfigSource(initial domain.Config) *ConfigSource {
	return &ConfigSource{
		current:   initial,
		snapshots: make(map[string]domain.Config),
	}
}

// Current returns the active configuration for new work and catalog queries.
func (s *ConfigSource) Current() domain.Config {
	if s == nil {
		return domain.Config{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// Snapshot returns the configuration pinned for runID, capturing the current
// configuration on first use.
func (s *ConfigSource) Snapshot(runID string) domain.Config {
	if s == nil {
		return domain.Config{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if snapshot, ok := s.snapshots[runID]; ok {
		return snapshot
	}
	if s.snapshots == nil {
		s.snapshots = make(map[string]domain.Config)
	}
	s.snapshots[runID] = s.current
	return s.current
}

// Release removes a run's pinned configuration snapshot once the run has
// reached a terminal state.
func (s *ConfigSource) Release(runID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.snapshots, runID)
}

// Replace atomically swaps the active configuration. Pinned per-run snapshots
// remain untouched.
func (s *ConfigSource) Replace(cfg domain.Config) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = cfg
}

// Set is an alias for Replace.
func (s *ConfigSource) Set(cfg domain.Config) {
	s.Replace(cfg)
}
