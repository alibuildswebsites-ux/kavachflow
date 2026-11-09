package credentials

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io"
	"sync"
)

type SecretRef struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
}

// Vault stores ciphertext only. In production the master key should come from
// a KMS/Secret Manager envelope, never from source control or agent context.
type Vault struct {
	mu     sync.RWMutex
	aead   cipher.AEAD
	values map[string][]byte
}

func NewVault(masterKey []byte) (*Vault, error) {
	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead, values: map[string][]byte{}}, nil
}
func (v *Vault) Put(id string, plaintext []byte) (SecretRef, error) {
	if id == "" {
		return SecretRef{}, errors.New("secret ID is required")
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return SecretRef{}, err
	}
	sealed := v.aead.Seal(nonce, nonce, plaintext, nil)
	v.mu.Lock()
	v.values[id] = append([]byte(nil), sealed...)
	v.mu.Unlock()
	return SecretRef{ID: id, Provider: "kavachflow-vault"}, nil
}
func (v *Vault) Get(ref SecretRef) ([]byte, error) {
	v.mu.RLock()
	sealed, ok := v.values[ref.ID]
	v.mu.RUnlock()
	if !ok {
		return nil, errors.New("secret reference not found")
	}
	nonceSize := v.aead.NonceSize()
	if len(sealed) < nonceSize {
		return nil, errors.New("invalid ciphertext")
	}
	return v.aead.Open(nil, sealed[:nonceSize], sealed[nonceSize:], nil)
}
func (v *Vault) Delete(ref SecretRef) { v.mu.Lock(); delete(v.values, ref.ID); v.mu.Unlock() }
