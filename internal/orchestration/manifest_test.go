package orchestration

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func testManifest(t *testing.T) platform.AgentManifest {
	t.Helper()
	nonce, err := NewManifestNonce()
	if err != nil {
		t.Fatal(err)
	}
	return platform.AgentManifest{
		Version: ManifestVersion, TaskID: "child-task", ParentTaskID: "parent-task",
		AgentID: "worker-agent", IssuerAgentID: "parent-agent",
		AllowedTools: []string{"open_url", "search_web"}, MemoryScopes: []string{"task-private"},
		Model: "gemini-3.5-flash-lite", MaxLLMCalls: 5, ExpiresAt: time.Now().UTC().Add(30 * time.Minute), Nonce: nonce,
	}
}

func TestManifestSignerSignsAndVerifiesCanonicalAllowlist(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	signer, err := NewManifestSigner(seed)
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest(t)
	manifest.AllowedTools = []string{"search_web", "open_url"}
	signed, err := signer.Sign(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if signed.KeyID != signer.KeyID() || len(signed.Signature) != ed25519.SignatureSize {
		t.Fatalf("signed manifest metadata = %+v", signed)
	}
	if err := signer.Verify(signed, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if len(signed.Manifest.AllowedTools) != 2 || signed.Manifest.AllowedTools[0] != "open_url" || signed.Manifest.AllowedTools[1] != "search_web" {
		t.Fatalf("manifest allowlist was not canonicalized: %#v", signed.Manifest.AllowedTools)
	}
	encoded := base64.StdEncoding.EncodeToString(seed)
	reloaded, err := NewManifestSignerFromBase64(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := reloaded.Verify(signed, time.Now().UTC()); err != nil {
		t.Fatalf("persisted manifest did not verify after reloading stable key: %v", err)
	}
}

func TestManifestSignerRejectsTamperingWrongKeyAndExpiry(t *testing.T) {
	signer, err := GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(testManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	changed := signed
	changed.Manifest.AgentID = "other-agent"
	if err := signer.Verify(changed, time.Now().UTC()); err == nil {
		t.Fatal("tampered agent identity was accepted")
	}
	other, err := GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Verify(signed, time.Now().UTC()); err == nil {
		t.Fatal("manifest signed by another key was accepted")
	}
	if err := signer.Verify(signed, signed.Manifest.ExpiresAt.Add(time.Second)); err == nil {
		t.Fatal("expired manifest was accepted")
	}
}

func TestManifestSignerRejectsEscalationAndInvalidBounds(t *testing.T) {
	signer, err := GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		change func(*platform.AgentManifest)
	}{
		{name: "unsupported tool", change: func(m *platform.AgentManifest) { m.AllowedTools = []string{"host_shell"} }},
		{name: "unsupported memory scope", change: func(m *platform.AgentManifest) { m.MemoryScopes = []string{"owner-global"} }},
		{name: "excessive model calls", change: func(m *platform.AgentManifest) { m.MaxLLMCalls = MaxManifestLLMCalls + 1 }},
		{name: "zero model calls", change: func(m *platform.AgentManifest) { m.MaxLLMCalls = 0 }},
		{name: "excessive lifetime", change: func(m *platform.AgentManifest) { m.ExpiresAt = time.Now().Add(MaxManifestLifetime + time.Minute) }},
		{name: "expired", change: func(m *platform.AgentManifest) { m.ExpiresAt = time.Now().Add(-time.Second) }},
		{name: "duplicate tool", change: func(m *platform.AgentManifest) { m.AllowedTools = []string{"search_web", "search_web"} }},
		{name: "invalid version", change: func(m *platform.AgentManifest) { m.Version++ }},
		{name: "same task identity", change: func(m *platform.AgentManifest) { m.ParentTaskID = m.TaskID }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			manifest := testManifest(t)
			test.change(&manifest)
			if _, err := signer.Sign(manifest); err == nil {
				t.Fatal("invalid manifest was signed")
			}
		})
	}
}

func TestManifestSignerRejectsMissingOrMalformedKey(t *testing.T) {
	if _, err := NewManifestSignerFromBase64(""); err == nil {
		t.Fatal("empty signing key accepted")
	}
	if _, err := NewManifestSignerFromBase64("not-base64!"); err == nil {
		t.Fatal("malformed signing key accepted")
	}
	if _, err := NewManifestSigner([]byte("too short")); err == nil {
		t.Fatal("short signing key accepted")
	}
}

func TestManifestAllowsDurableAgentReplyWait(t *testing.T) {
	signer, err := GenerateManifestSigner()
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest(t)
	manifest.AllowedTools = []string{"send_agent_message", "read_agent_messages", "wait_agent_reply"}
	signed, err := signer.Sign(manifest)
	if err != nil {
		t.Fatalf("sign manifest with durable wait capability: %v", err)
	}
	if err := signer.Verify(signed, time.Now().UTC()); err != nil {
		t.Fatalf("verify manifest with durable wait capability: %v", err)
	}
}
