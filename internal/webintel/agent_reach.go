package webintel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"
)

type AgentReachConfig struct {
	Binary  string
	Timeout time.Duration
}

type AgentReachProvider struct {
	binary  string
	timeout time.Duration
}

func NewAgentReachProvider(config AgentReachConfig) *AgentReachProvider {
	binary := config.Binary
	if binary == "" {
		binary = "agent-reach"
	}
	timeout := config.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &AgentReachProvider{binary: binary, timeout: timeout}
}

func (p *AgentReachProvider) Name() string { return "agent-reach" }

func (p *AgentReachProvider) Health(ctx context.Context) ProviderHealth {
	checkedAt := time.Now().UTC()
	if _, err := exec.LookPath(p.binary); err != nil {
		return ProviderHealth{
			Name:       p.Name(),
			Kind:       ProviderKindRouter,
			Available:  false,
			Configured: false,
			Message:    "agent-reach executable is not installed",
			CheckedAt:  checkedAt,
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	command := exec.CommandContext(probeCtx, p.binary, "doctor", "--json")
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Run(); err != nil {
		return ProviderHealth{
			Name:       p.Name(),
			Kind:       ProviderKindRouter,
			Available:  false,
			Configured: true,
			Message:    "agent-reach doctor failed",
			CheckedAt:  checkedAt,
			Details:    map[string]string{"error": err.Error()},
		}
	}

	var report map[string]struct {
		Status        string `json:"status"`
		ActiveBackend string `json:"active_backend"`
	}
	details := map[string]string{}
	if err := json.Unmarshal(output.Bytes(), &report); err == nil {
		for name, channel := range report {
			details[name] = channel.Status
			if channel.ActiveBackend != "" {
				details[name+".backend"] = channel.ActiveBackend
			}
		}
	} else {
		details["raw"] = strings.TrimSpace(output.String())
	}
	return ProviderHealth{
		Name:       p.Name(),
		Kind:       ProviderKindRouter,
		Available:  true,
		Configured: true,
		Message:    "agent-reach doctor completed",
		CheckedAt:  checkedAt,
		Details:    details,
	}
}

var _ HealthProvider = (*AgentReachProvider)(nil)

var errAgentReachUnavailable = errors.New("agent-reach unavailable")
