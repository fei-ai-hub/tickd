package session

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"sync"
	"time"

	"tickd/internal/clock"
)

const (
	// IdleTimeout is the maximum time a session may sit unused.
	IdleTimeout = 30 * time.Minute
	// AbsoluteTimeout caps the total lifetime of a session.
	AbsoluteTimeout = 12 * time.Hour
	maxSessions     = 1000
)

// Session is an authenticated browser session. Sessions are intentionally
// in-memory; a process restart requires the user to log in again.
type Session struct {
	ID                 string
	CSRF               string
	Role               string
	Username           string
	MustChangePassword bool
	CreatedAt          time.Time
	LastSeen           time.Time
	ExpiresAt          time.Time
}

// Manager stores browser sessions.
type Manager struct {
	mu       sync.Mutex
	sessions map[string]*Session
	clock    clock.Clock
}

// NewManager creates an empty session manager.
func NewManager(clk clock.Clock) *Manager {
	if clk == nil {
		clk = clock.System{}
	}
	return &Manager{sessions: make(map[string]*Session), clock: clk}
}

// Create creates a session for role.
func (m *Manager) Create(role, username string, mustChangePassword bool) (*Session, error) {
	id, err := randomToken()
	if err != nil {
		return nil, err
	}
	csrf, err := randomToken()
	if err != nil {
		return nil, err
	}
	now := m.clock.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(now)
	if len(m.sessions) >= maxSessions {
		m.evictOldestLocked()
	}
	s := &Session{
		ID:                 id,
		CSRF:               csrf,
		Role:               role,
		Username:           username,
		MustChangePassword: mustChangePassword,
		CreatedAt:          now,
		LastSeen:           now,
		ExpiresAt:          now.Add(AbsoluteTimeout),
	}
	m.sessions[id] = s
	copy := *s
	return &copy, nil
}

// Get returns a live session and refreshes its idle timer.
func (m *Manager) Get(id string) (*Session, bool) {
	if id == "" {
		return nil, false
	}
	now := m.clock.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, false
	}
	if now.Sub(s.CreatedAt) >= AbsoluteTimeout || now.Sub(s.LastSeen) >= IdleTimeout {
		delete(m.sessions, id)
		return nil, false
	}
	s.LastSeen = now
	copy := *s
	return &copy, true
}

// Delete removes a session.
func (m *Manager) Delete(id string) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, id)
}

// DeleteByRole removes every session for a role. It is used after a password
// change so other browsers authenticated with the old password are logged out.
func (m *Manager) DeleteByRole(role string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	for id, s := range m.sessions {
		if s.Role == role {
			delete(m.sessions, id)
			removed++
		}
	}
	return removed
}

// Len returns the number of live sessions.
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

func (m *Manager) sweepLocked(now time.Time) {
	for id, s := range m.sessions {
		if now.Sub(s.CreatedAt) >= AbsoluteTimeout || now.Sub(s.LastSeen) >= IdleTimeout {
			delete(m.sessions, id)
		}
	}
}

func (m *Manager) evictOldestLocked() {
	var oldestID string
	var oldest time.Time
	for id, s := range m.sessions {
		if oldestID == "" || s.LastSeen.Before(oldest) {
			oldestID = id
			oldest = s.LastSeen
		}
	}
	if oldestID != "" {
		delete(m.sessions, oldestID)
	}
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
