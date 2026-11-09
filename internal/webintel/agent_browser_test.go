package webintel

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAgentBrowserInstalledDoesNotImplyReady(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "agent-browser")
	marker := filepath.Join(dir, "executed")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf called > "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	provider := NewAgentBrowserProvider(binary, time.Second)
	health := provider.Health(context.Background())
	if !health.Configured || health.Available {
		t.Fatalf("Health() = %+v; installed browser must remain unavailable until isolation is configured", health)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("Health() executed the configured browser binary")
	}
	if _, err := provider.Open(context.Background(), BrowserRequest{URL: "https://example.com"}); err == nil {
		t.Fatal("Open() unexpectedly enabled browser execution")
	}
}
