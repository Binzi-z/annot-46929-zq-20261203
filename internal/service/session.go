package service

import (
	"sync"
	"time"

	"example.com/service-pilot/s10/internal/catalog"
)

// Selection is the customer's current (possibly partial) choice: at most one
// value per group. A complete deliverable set assigns exactly one value to
// every group of the targeted component.
type Selection = map[catalog.GroupID]catalog.ValueID

// Session stores one configurator session's saved selection.
type Session struct {
	ID          string    `json:"id"`
	ComponentID string    `json:"component_id,omitempty"`
	Selection   Selection `json:"selection"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// SessionStore is a concurrency-safe in-memory session repository.
type SessionStore struct {
	mu       sync.RWMutex
	sessions map[string]*Session
}

// NewSessionStore creates an empty session store.
func NewSessionStore() *SessionStore {
	return &SessionStore{sessions: make(map[string]*Session)}
}

// Save stores (a copy of) the selection for id, creating or replacing the
// session.
func (s *SessionStore) Save(id, componentID string, sel Selection) *Session {
	cp := make(Selection, len(sel))
	for g, v := range sel {
		cp[g] = v
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := &Session{ID: id, ComponentID: componentID, Selection: cp, UpdatedAt: time.Now()}
	s.sessions[id] = sess
	out := *sess
	out.Selection = cp
	return &out
}

// Get returns a copy of the session.
func (s *SessionStore) Get(id string) (Session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[id]
	if !ok {
		return Session{}, false
	}
	cp := make(Selection, len(sess.Selection))
	for g, v := range sess.Selection {
		cp[g] = v
	}
	return Session{ID: sess.ID, ComponentID: sess.ComponentID, Selection: cp, UpdatedAt: sess.UpdatedAt}, true
}
