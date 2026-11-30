package credentials

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"
)

type Key struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Label     string    `json:"label"`
	Masked    string    `json:"masked"`
	CreatedAt time.Time `json:"created_at"`
}

type Manager struct {
	mu    sync.RWMutex
	vault *Vault
	keys  map[string]Key
}

func NewManager(masterKey []byte) (*Manager, error) {
	if len(masterKey) == 0 {
		masterKey = make([]byte, 32)
		if _, err := rand.Read(masterKey); err != nil {
			return nil, err
		}
	}
	vault, err := NewVault(masterKey)
	if err != nil {
		return nil, err
	}
	return &Manager{vault: vault, keys: map[string]Key{}}, nil
}

func (m *Manager) Add(provider, label, value string) (Key, error) {
	provider, label, value = strings.TrimSpace(provider), strings.TrimSpace(label), strings.TrimSpace(value)
	if provider == "" || len(provider) > 64 || len(label) > 128 || value == "" || len(value) > 4096 {
		return Key{}, errors.New("provider, label and API key are invalid")
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return Key{}, err
	}
	id := "key_" + hex.EncodeToString(idBytes)
	if _, err := m.vault.Put(id, []byte(value)); err != nil {
		return Key{}, err
	}
	masked := value
	if len(masked) > 8 {
		masked = masked[:4] + strings.Repeat("•", len(masked)-8) + masked[len(masked)-4:]
	} else {
		masked = strings.Repeat("•", len(masked))
	}
	key := Key{ID: id, Provider: provider, Label: label, Masked: masked, CreatedAt: time.Now().UTC()}
	m.mu.Lock()
	m.keys[id] = key
	m.mu.Unlock()
	return key, nil
}

func (m *Manager) List() []Key {
	m.mu.RLock()
	defer m.mu.RUnlock()
	items := make([]Key, 0, len(m.keys))
	for _, key := range m.keys {
		items = append(items, key)
	}
	return items
}

func (m *Manager) Delete(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.keys[id]; !ok {
		return false
	}
	delete(m.keys, id)
	m.vault.Delete(SecretRef{ID: id})
	return true
}

func (m *Manager) GetSecret(id string) ([]byte, bool, error) {
	m.mu.RLock()
	_, ok := m.keys[id]
	m.mu.RUnlock()
	if !ok {
		return nil, false, nil
	}
	value, err := m.vault.Get(SecretRef{ID: id})
	return value, true, err
}
