package webintel

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

type BrowserRequest struct {
	URL string `json:"url"`
}
type BrowserResponse struct {
	Provider    string    `json:"provider"`
	URL         string    `json:"url"`
	Text        string    `json:"text"`
	RetrievedAt time.Time `json:"retrieved_at"`
}
type BrowserProvider interface {
	HealthProvider
	Open(context.Context, BrowserRequest) (BrowserResponse, error)
}

type AgentBrowserProvider struct {
	Binary string
}

func NewAgentBrowserProvider(binary string, _ time.Duration) *AgentBrowserProvider {
	if binary == "" {
		binary = "agent-browser"
	}
	return &AgentBrowserProvider{Binary: binary}
}
func (p *AgentBrowserProvider) Name() string { return "agent-browser" }
func (p *AgentBrowserProvider) Health(ctx context.Context) ProviderHealth {
	checked := time.Now().UTC()
	if err := ctx.Err(); err != nil {
		return ProviderHealth{Name: p.Name(), Kind: ProviderKindBrowser, Available: false, Configured: false, Message: "browser capability check canceled", CheckedAt: checked}
	}
	if _, err := exec.LookPath(p.Binary); err != nil {
		return ProviderHealth{Name: p.Name(), Kind: ProviderKindBrowser, Available: false, Configured: false, Message: "agent-browser is not installed; browser fallback is disabled", CheckedAt: checked}
	}
	// Presence is not readiness: Open remains disabled until a separately
	// isolated browser worker enforces network, profile, download and runtime policy.
	return ProviderHealth{Name: p.Name(), Kind: ProviderKindBrowser, Available: false, Configured: true, Message: "agent-browser is installed; browser execution is disabled until isolated worker policy is configured", CheckedAt: checked, Details: map[string]string{"binary": strings.TrimSpace(p.Binary)}}
}
func (p *AgentBrowserProvider) Open(ctx context.Context, request BrowserRequest) (BrowserResponse, error) {
	return BrowserResponse{}, errBrowserIsolationUnavailable
}

var errBrowserIsolationUnavailable = errors.New("agent-browser execution is disabled until isolated worker policy is configured")
