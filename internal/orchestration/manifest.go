package orchestration

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

const (
	ManifestVersion     = 1
	MaxManifestLifetime = 2 * time.Hour
	MaxManifestLLMCalls = 20
)

var manifestTools = map[string]struct{}{
	"search_web":             {},
	"open_url":               {},
	"sandbox_exec":           {},
	"delegate_task":          {},
	"send_agent_message":     {},
	"read_agent_messages":    {},
	"wait_agent_reply":       {},
	"claim_workspace_file":   {},
	"release_workspace_file": {},
	"propose_artifact_merge": {},
}

var manifestMemoryScopes = map[string]struct{}{
	"task-private": {},
	"workspace":    {},
}

type ManifestSigner struct {
	privateKey ed25519.PrivateKey
	publicKey  ed25519.PublicKey
	keyID      string
}

func NewManifestSignerFromBase64(encoded string) (*ManifestSigner, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, errors.New("manifest signing key is required")
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		key, err = base64.RawStdEncoding.DecodeString(encoded)
	}
	if err != nil {
		return nil, errors.New("manifest signing key must be base64-encoded Ed25519 private key material")
	}
	return NewManifestSigner(key)
}

// NewManifestSigner accepts a 32-byte Ed25519 seed or a complete 64-byte
// private key. Callers are responsible for loading it from an owner-managed
// secret store; the signer never generates an ephemeral production key.
func NewManifestSigner(key []byte) (*ManifestSigner, error) {
	var privateKey ed25519.PrivateKey
	switch len(key) {
	case ed25519.SeedSize:
		privateKey = ed25519.NewKeyFromSeed(append([]byte(nil), key...))
	case ed25519.PrivateKeySize:
		privateKey = append(ed25519.PrivateKey(nil), key...)
	default:
		return nil, fmt.Errorf("manifest signing key must be %d-byte seed or %d-byte private key", ed25519.SeedSize, ed25519.PrivateKeySize)
	}
	publicKey := append(ed25519.PublicKey(nil), privateKey.Public().(ed25519.PublicKey)...)
	digest := sha256.Sum256(publicKey)
	return &ManifestSigner{privateKey: privateKey, publicKey: publicKey, keyID: hex.EncodeToString(digest[:8])}, nil
}

func GenerateManifestSigner() (*ManifestSigner, error) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(publicKey)
	return &ManifestSigner{privateKey: privateKey, publicKey: append(ed25519.PublicKey(nil), publicKey...), keyID: hex.EncodeToString(digest[:8])}, nil
}

func (s *ManifestSigner) KeyID() string {
	if s == nil {
		return ""
	}
	return s.keyID
}

func (s *ManifestSigner) PublicKey() ed25519.PublicKey {
	if s == nil {
		return nil
	}
	return append(ed25519.PublicKey(nil), s.publicKey...)
}

func (s *ManifestSigner) Sign(manifest platform.AgentManifest) (platform.SignedAgentManifest, error) {
	if s == nil || len(s.privateKey) != ed25519.PrivateKeySize {
		return platform.SignedAgentManifest{}, errors.New("manifest signer is not configured")
	}
	normalized, err := normalizeManifest(manifest, time.Now().UTC())
	if err != nil {
		return platform.SignedAgentManifest{}, err
	}
	payload, err := json.Marshal(normalized)
	if err != nil {
		return platform.SignedAgentManifest{}, fmt.Errorf("serialize manifest: %w", err)
	}
	return platform.SignedAgentManifest{KeyID: s.keyID, Manifest: normalized, Signature: ed25519.Sign(s.privateKey, payload)}, nil
}

func (s *ManifestSigner) Verify(signed platform.SignedAgentManifest, now time.Time) error {
	if s == nil || len(s.publicKey) != ed25519.PublicKeySize {
		return errors.New("manifest verifier is not configured")
	}
	if signed.KeyID == "" || signed.KeyID != s.keyID {
		return errors.New("manifest signing key ID is not trusted")
	}
	if len(signed.Signature) != ed25519.SignatureSize {
		return errors.New("manifest signature has an invalid length")
	}
	manifest, err := normalizeManifest(signed.Manifest, now.UTC())
	if err != nil {
		return err
	}
	payload, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("serialize manifest: %w", err)
	}
	if !ed25519.Verify(s.publicKey, payload, signed.Signature) {
		return errors.New("manifest signature verification failed")
	}
	return nil
}

type agentMessageSigningPayload struct {
	ID               string    `json:"id"`
	TaskID           string    `json:"task_id"`
	SenderAgentID    string    `json:"sender_agent_id"`
	RecipientAgentID string    `json:"recipient_agent_id"`
	Nonce            string    `json:"nonce"`
	KeyID            string    `json:"key_id"`
	Kind             string    `json:"kind"`
	InReplyTo        string    `json:"in_reply_to,omitempty"`
	Content          string    `json:"content"`
	ContentHash      string    `json:"content_sha256"`
	CreatedAt        time.Time `json:"created_at"`
}

func (s *ManifestSigner) SignAgentMessage(message platform.AgentMessage) (platform.AgentMessage, error) {
	if s == nil || len(s.privateKey) != ed25519.PrivateKeySize {
		return platform.AgentMessage{}, errors.New("agent message signer is not configured")
	}
	message.KeyID = s.keyID
	normalized, err := normalizeAgentMessage(message)
	if err != nil {
		return platform.AgentMessage{}, err
	}
	payload, err := json.Marshal(messageSigningPayload(normalized))
	if err != nil {
		return platform.AgentMessage{}, fmt.Errorf("serialize agent message: %w", err)
	}
	normalized.Signature = ed25519.Sign(s.privateKey, payload)
	return normalized, nil
}

func (s *ManifestSigner) VerifyAgentMessage(message platform.AgentMessage) error {
	if s == nil || len(s.publicKey) != ed25519.PublicKeySize {
		return errors.New("agent message verifier is not configured")
	}
	if message.KeyID == "" || message.KeyID != s.keyID {
		return errors.New("agent message signing key ID is not trusted")
	}
	if len(message.Signature) != ed25519.SignatureSize {
		return errors.New("agent message signature has an invalid length")
	}
	normalized, err := normalizeAgentMessage(message)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(messageSigningPayload(normalized))
	if err != nil {
		return fmt.Errorf("serialize agent message: %w", err)
	}
	if !ed25519.Verify(s.publicKey, payload, message.Signature) {
		return errors.New("agent message signature verification failed")
	}
	return nil
}

func normalizeAgentMessage(message platform.AgentMessage) (platform.AgentMessage, error) {
	if strings.TrimSpace(message.ID) == "" || strings.TrimSpace(message.TaskID) == "" || strings.TrimSpace(message.SenderAgentID) == "" || strings.TrimSpace(message.RecipientAgentID) == "" || message.SenderAgentID == message.RecipientAgentID {
		return platform.AgentMessage{}, errors.New("agent message ID, task, distinct sender and recipient are required")
	}
	if len(message.Nonce) < 32 || len(message.Nonce) > 128 {
		return platform.AgentMessage{}, errors.New("agent message nonce must be between 32 and 128 characters")
	}
	if message.Kind == "" {
		message.Kind = "coordination"
	}
	switch message.Kind {
	case "coordination", "result", "blocker", "review_request", "request":
		if message.InReplyTo != "" {
			return platform.AgentMessage{}, errors.New("only reply messages may reference another message")
		}
	case "reply":
		if strings.TrimSpace(message.InReplyTo) == "" {
			return platform.AgentMessage{}, errors.New("reply messages must reference the request they answer")
		}
	default:
		return platform.AgentMessage{}, errors.New("agent message kind is invalid")
	}
	if err := platform.ValidateAgentMessageContent(message.Kind, message.Content); err != nil {
		return platform.AgentMessage{}, err
	}
	if strings.TrimSpace(message.KeyID) == "" {
		return platform.AgentMessage{}, errors.New("agent message key ID is required")
	}
	if message.CreatedAt.IsZero() {
		return platform.AgentMessage{}, errors.New("agent message creation time is required")
	}
	message.CreatedAt = message.CreatedAt.UTC()
	if message.CreatedAt.After(time.Now().UTC().Add(5 * time.Minute)) {
		return platform.AgentMessage{}, errors.New("agent message creation time is too far in the future")
	}
	digest := sha256.Sum256([]byte(message.Content))
	expected := hex.EncodeToString(digest[:])
	if message.ContentHash != "" && !strings.EqualFold(message.ContentHash, expected) {
		return platform.AgentMessage{}, errors.New("agent message content hash does not match its content")
	}
	message.ContentHash = expected
	return message, nil
}

func messageSigningPayload(message platform.AgentMessage) agentMessageSigningPayload {
	return agentMessageSigningPayload{
		ID: message.ID, TaskID: message.TaskID, SenderAgentID: message.SenderAgentID,
		RecipientAgentID: message.RecipientAgentID, Nonce: message.Nonce, KeyID: message.KeyID,
		Kind: message.Kind, InReplyTo: message.InReplyTo, Content: message.Content,
		ContentHash: message.ContentHash, CreatedAt: message.CreatedAt.UTC(),
	}
}

func normalizeManifest(manifest platform.AgentManifest, now time.Time) (platform.AgentManifest, error) {
	if manifest.Version != ManifestVersion {
		return platform.AgentManifest{}, errors.New("unsupported agent manifest version")
	}
	if strings.TrimSpace(manifest.TaskID) == "" || strings.TrimSpace(manifest.ParentTaskID) == "" || strings.TrimSpace(manifest.AgentID) == "" || strings.TrimSpace(manifest.IssuerAgentID) == "" {
		return platform.AgentManifest{}, errors.New("manifest task, parent, agent and issuer IDs are required")
	}
	if manifest.TaskID == manifest.ParentTaskID || manifest.AgentID == manifest.IssuerAgentID {
		return platform.AgentManifest{}, errors.New("manifest parent/child task and agent identities must be distinct")
	}
	if strings.TrimSpace(manifest.Model) == "" || len(manifest.Model) > 128 {
		return platform.AgentManifest{}, errors.New("manifest model is required and must be at most 128 bytes")
	}
	if manifest.ProfileVersion == 0 {
		manifest.ProfileVersion = 1
	}
	if manifest.MaxLLMCalls < 1 || manifest.MaxLLMCalls > MaxManifestLLMCalls {
		return platform.AgentManifest{}, fmt.Errorf("manifest max LLM calls must be between 1 and %d", MaxManifestLLMCalls)
	}
	manifest.ExpiresAt = manifest.ExpiresAt.UTC()
	if !manifest.ExpiresAt.After(now) || manifest.ExpiresAt.After(now.Add(MaxManifestLifetime)) {
		return platform.AgentManifest{}, fmt.Errorf("manifest expiry must be in the future and no more than %s away", MaxManifestLifetime)
	}
	if strings.TrimSpace(manifest.Nonce) == "" || len(manifest.Nonce) < 32 || len(manifest.Nonce) > 128 {
		return platform.AgentManifest{}, errors.New("manifest nonce must be between 32 and 128 characters")
	}
	tools, err := normalizeAllowlist(manifest.AllowedTools, manifestTools, "tool")
	if err != nil {
		return platform.AgentManifest{}, err
	}
	scopes, err := normalizeAllowlist(manifest.MemoryScopes, manifestMemoryScopes, "memory scope")
	if err != nil {
		return platform.AgentManifest{}, err
	}
	manifest.AllowedTools, manifest.MemoryScopes = tools, scopes
	return manifest, nil
}

func normalizeAllowlist(values []string, supported map[string]struct{}, label string) ([]string, error) {
	if len(values) > 16 {
		return nil, fmt.Errorf("manifest %s allowlist exceeds 16 entries", label)
	}
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("manifest %s allowlist contains an empty entry", label)
		}
		if _, ok := supported[value]; !ok {
			return nil, fmt.Errorf("manifest %s %q is not supported", label, value)
		}
		if _, exists := set[value]; exists {
			return nil, fmt.Errorf("manifest %s %q is duplicated", label, value)
		}
		set[value] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out, nil
}

func NewManifestNonce() (string, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("generate manifest nonce: %w", err)
	}
	return hex.EncodeToString(nonce[:]), nil
}
