package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

const maxOwnerSessionTTL = 8 * time.Hour

type SessionStore interface {
	Put(context.Context, string, []byte, time.Duration) error
	Get(context.Context, string) ([]byte, bool, error)
	Take(context.Context, string) ([]byte, bool, error)
	Delete(context.Context, string) error
}

type OwnerSession struct {
	Subject   string
	CSRFToken string
	MFAClaim  string
	MFAValue  string
	ExpiresAt time.Time
	csrfHash  []byte
}

type SessionManager struct{ store SessionStore }

type sessionRecord struct {
	Subject   string    `json:"subject"`
	CSRFToken string    `json:"csrf_token"`
	MFAClaim  string    `json:"mfa_claim,omitempty"`
	MFAValue  string    `json:"mfa_value,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

func NewSessionManager(store SessionStore) (*SessionManager, error) {
	if store == nil {
		return nil, errors.New("owner session store is required")
	}
	return &SessionManager{store: store}, nil
}

func (m *SessionManager) Issue(ctx context.Context, subject string, identityExpiry time.Time) (string, OwnerSession, error) {
	return m.IssueWithAssurance(ctx, subject, identityExpiry, "", "")
}

func (m *SessionManager) IssueWithAssurance(ctx context.Context, subject string, identityExpiry time.Time, mfaClaim, mfaValue string) (string, OwnerSession, error) {
	if subject == "" {
		return "", OwnerSession{}, errors.New("owner subject is required")
	}
	if (mfaClaim == "") != (mfaValue == "") {
		return "", OwnerSession{}, errors.New("MFA claim and value must be provided together")
	}
	now := time.Now().UTC()
	expires := now.Add(maxOwnerSessionTTL)
	if !identityExpiry.IsZero() && identityExpiry.Before(expires) {
		expires = identityExpiry.UTC()
	}
	if !expires.After(now) {
		return "", OwnerSession{}, errors.New("owner identity has expired")
	}
	rawSession, err := randomToken()
	if err != nil {
		return "", OwnerSession{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", OwnerSession{}, err
	}
	record := sessionRecord{Subject: subject, CSRFToken: csrf, MFAClaim: mfaClaim, MFAValue: mfaValue, ExpiresAt: expires}
	data, err := json.Marshal(record)
	if err != nil {
		return "", OwnerSession{}, fmt.Errorf("encode owner session: %w", err)
	}
	if err := m.store.Put(ctx, sessionKey(rawSession), data, time.Until(expires)); err != nil {
		return "", OwnerSession{}, fmt.Errorf("persist owner session: %w", err)
	}
	return rawSession, OwnerSession{Subject: subject, CSRFToken: csrf, MFAClaim: mfaClaim, MFAValue: mfaValue, ExpiresAt: expires}, nil
}

func (m *SessionManager) Lookup(ctx context.Context, rawSession string) (OwnerSession, bool, error) {
	if rawSession == "" {
		return OwnerSession{}, false, nil
	}
	data, found, err := m.store.Get(ctx, sessionKey(rawSession))
	if err != nil || !found {
		return OwnerSession{}, found, err
	}
	var record sessionRecord
	if err := json.Unmarshal(data, &record); err != nil || record.Subject == "" || !record.ExpiresAt.After(time.Now().UTC()) {
		_ = m.store.Delete(ctx, sessionKey(rawSession))
		return OwnerSession{}, false, nil
	}
	if record.CSRFToken == "" {
		_ = m.store.Delete(ctx, sessionKey(rawSession))
		return OwnerSession{}, false, nil
	}
	csrfHash := sha256.Sum256([]byte(record.CSRFToken))
	return OwnerSession{Subject: record.Subject, CSRFToken: record.CSRFToken, MFAClaim: record.MFAClaim, MFAValue: record.MFAValue, csrfHash: csrfHash[:], ExpiresAt: record.ExpiresAt}, true, nil
}

func (s OwnerSession) VerifyCSRF(token string) bool {
	if token == "" || len(s.csrfHash) != sha256.Size {
		return false
	}
	provided := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(s.csrfHash, provided[:]) == 1
}

func (m *SessionManager) Revoke(ctx context.Context, rawSession string) error {
	if rawSession == "" {
		return nil
	}
	return m.store.Delete(ctx, sessionKey(rawSession))
}

func sessionKey(raw string) string {
	digest := sha256.Sum256([]byte(raw))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func randomToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate session credential: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

type MemorySessionStore struct {
	mu      sync.Mutex
	entries map[string]memorySession
}

type memorySession struct {
	data []byte
	exp  time.Time
}

func NewMemorySessionStore() *MemorySessionStore {
	return &MemorySessionStore{entries: make(map[string]memorySession)}
}

func (s *MemorySessionStore) Put(ctx context.Context, key string, data []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if key == "" || ttl <= 0 {
		return errors.New("session key and positive TTL are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[key] = memorySession{data: append([]byte(nil), data...), exp: time.Now().Add(ttl)}
	return nil
}

func (s *MemorySessionStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[key]
	if ok && !entry.exp.After(time.Now()) {
		delete(s.entries, key)
		ok = false
	}
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), entry.data...), true, nil
}

func (s *MemorySessionStore) Take(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[key]
	delete(s.entries, key)
	if !ok || !entry.exp.After(time.Now()) {
		return nil, false, nil
	}
	return append([]byte(nil), entry.data...), true, nil
}

func (s *MemorySessionStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.entries, key)
	s.mu.Unlock()
	return nil
}
