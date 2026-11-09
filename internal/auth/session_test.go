package auth

import (
	"context"
	"testing"
	"time"
)

func TestSessionManagerIssuesCSRFBoundRevocableSession(t *testing.T) {
	manager, err := NewSessionManager(NewMemorySessionStore())
	if err != nil {
		t.Fatal(err)
	}
	raw, issued, err := manager.IssueWithAssurance(context.Background(), "owner-subject", time.Now().Add(2*time.Hour), "amr", "otp")
	if err != nil {
		t.Fatal(err)
	}
	if raw == "" || issued.Subject != "owner-subject" || issued.CSRFToken == "" || time.Until(issued.ExpiresAt) > 2*time.Hour {
		t.Fatalf("unexpected issued session: %+v", issued)
	}
	loaded, found, err := manager.Lookup(context.Background(), raw)
	if err != nil || !found || loaded.Subject != issued.Subject || loaded.CSRFToken != issued.CSRFToken || loaded.MFAClaim != "amr" || loaded.MFAValue != "otp" {
		t.Fatalf("session lookup = %+v, found=%v, err=%v", loaded, found, err)
	}
	if !loaded.VerifyCSRF(issued.CSRFToken) || loaded.VerifyCSRF("wrong-token") {
		t.Fatal("CSRF token validation did not bind the request to the session")
	}
	if err := manager.Revoke(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if _, found, err := manager.Lookup(context.Background(), raw); err != nil || found {
		t.Fatalf("revoked session lookup found=%v err=%v", found, err)
	}
}

func TestSessionManagerRejectsExpiredIdentity(t *testing.T) {
	manager, err := NewSessionManager(NewMemorySessionStore())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.Issue(context.Background(), "owner", time.Now().Add(-time.Second)); err == nil {
		t.Fatal("expired identity created a session")
	}
}
