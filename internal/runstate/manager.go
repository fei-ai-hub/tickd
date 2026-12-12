package runstate

import (
	"context"
	"sync"
	"sync/atomic"
)

// Manager tracks cancellation functions for active runs and a process-wide
// shutdown flag. It is intentionally in-memory: run truth stays in SQLite.
type Manager struct {
	mu       sync.Mutex
	cancels  map[string]context.CancelFunc
	shutting atomic.Bool
}

// New creates an empty manager.
func New() *Manager {
	return &Manager{cancels: make(map[string]context.CancelFunc)}
}

// Register associates a run with its cancellation function.
func (m *Manager) Register(runID string, cancel context.CancelFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancels[runID] = cancel
}

// Unregister removes a run's cancellation function.
func (m *Manager) Unregister(runID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.cancels, runID)
}

// Cancel requests cancellation of a running attempt.
func (m *Manager) Cancel(runID string) bool {
	m.mu.Lock()
	cancel, ok := m.cancels[runID]
	m.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

// CancelAll cancels every active run.
func (m *Manager) CancelAll() int {
	m.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(m.cancels))
	for _, cancel := range m.cancels {
		cancels = append(cancels, cancel)
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return len(cancels)
}

// SetShuttingDown records whether the process is shutting down.
func (m *Manager) SetShuttingDown(v bool) { m.shutting.Store(v) }

// ShuttingDown reports whether the process is shutting down.
func (m *Manager) ShuttingDown() bool { return m.shutting.Load() }
