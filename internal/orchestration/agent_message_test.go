package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func TestAgentMessageSignatureBindsTaskSenderRecipientNonceAndContent(t *testing.T) {
	signer, err := NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	message := platform.AgentMessage{
		ID: "message-1", TaskID: "child-task-1", SenderAgentID: "worker-a", RecipientAgentID: "worker-b",
		Nonce: "0123456789abcdef0123456789abcdef", Kind: "result", Content: `{"summary":"The source list is ready."}`, CreatedAt: time.Now().UTC(),
	}
	signed, err := signer.SignAgentMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	if err := signer.VerifyAgentMessage(signed); err != nil {
		t.Fatalf("valid signed message rejected: %v", err)
	}
	if signed.Kind != "result" {
		t.Fatalf("signed message kind = %q, want result", signed.Kind)
	}
	mutations := []struct {
		name string
		edit func(*platform.AgentMessage)
	}{
		{name: "task", edit: func(m *platform.AgentMessage) { m.TaskID = "other-task" }},
		{name: "sender", edit: func(m *platform.AgentMessage) { m.SenderAgentID = "owner" }},
		{name: "recipient", edit: func(m *platform.AgentMessage) { m.RecipientAgentID = "owner" }},
		{name: "nonce", edit: func(m *platform.AgentMessage) { m.Nonce = "fedcba9876543210fedcba9876543210" }},
		{name: "content", edit: func(m *platform.AgentMessage) { m.Content = "changed" }},
		{name: "kind", edit: func(m *platform.AgentMessage) { m.Kind = "blocker" }},
		{name: "timestamp", edit: func(m *platform.AgentMessage) { m.CreatedAt = m.CreatedAt.Add(time.Second) }},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			changed := signed
			changed.Signature = append([]byte(nil), signed.Signature...)
			mutation.edit(&changed)
			if err := signer.VerifyAgentMessage(changed); err == nil {
				t.Fatal("tampered signed message verified")
			}
		})
	}
	if len(signed.Signature) != 64 || len(signed.ContentHash) != 64 || signed.KeyID == "" {
		t.Fatalf("signed envelope is incomplete: %+v", signed)
	}
}

func TestAgentReplySignatureBindsRequestCorrelation(t *testing.T) {
	signer, err := NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	message := platform.AgentMessage{
		ID: "reply-1", TaskID: "child-task-1", SenderAgentID: "worker-b", RecipientAgentID: "worker-a",
		Nonce: strings.Repeat("n", 32), Kind: "reply", InReplyTo: "request-1",
		Content: "The requested verification is complete.", CreatedAt: time.Now().UTC(),
	}
	signed, err := signer.SignAgentMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	changed := signed
	changed.InReplyTo = "request-2"
	if err := signer.VerifyAgentMessage(changed); err == nil {
		t.Fatal("reply correlation ID was not covered by the signature")
	}
}

func TestAgentMessageSignatureRejectsInvalidEnvelope(t *testing.T) {
	signer, err := NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	base := platform.AgentMessage{ID: "m", TaskID: "t", SenderAgentID: "a", RecipientAgentID: "b", Nonce: strings.Repeat("n", 32), Content: "message", CreatedAt: time.Now().UTC()}
	for _, test := range []struct {
		name string
		edit func(*platform.AgentMessage)
	}{
		{name: "blank content", edit: func(m *platform.AgentMessage) { m.Content = " " }},
		{name: "unsupported kind", edit: func(m *platform.AgentMessage) { m.Kind = "execute" }},
		{name: "short nonce", edit: func(m *platform.AgentMessage) { m.Nonce = "short" }},
		{name: "same sender and recipient", edit: func(m *platform.AgentMessage) { m.RecipientAgentID = m.SenderAgentID }},
		{name: "mismatched hash", edit: func(m *platform.AgentMessage) { m.ContentHash = strings.Repeat("0", 64) }},
		{name: "future timestamp", edit: func(m *platform.AgentMessage) { m.CreatedAt = time.Now().UTC().Add(10 * time.Minute) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			message := base
			test.edit(&message)
			if _, err := signer.SignAgentMessage(message); err == nil {
				t.Fatal("invalid message was signed")
			}
		})
	}
	legacy := base
	legacy.Kind = ""
	legacySigned, err := signer.SignAgentMessage(legacy)
	if err != nil || legacySigned.Kind != "coordination" {
		t.Fatalf("legacy message default kind = %q, err=%v", legacySigned.Kind, err)
	}
}
