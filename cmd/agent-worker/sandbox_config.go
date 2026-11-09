package main

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var sandboxImagePattern = regexp.MustCompile(`^[^\s@]+@sha256:[a-fA-F0-9]{64}$`)

type sandboxRuntimeConfig struct {
	Image          string
	DockerHost     string
	DockerBinary   string
	WorkspaceRoot  string
	ArtifactRoot   string
	WorkspaceBytes int64
	ArtifactBytes  int64
	ArtifactFiles  int
	Timeout        time.Duration
}

func parseSandboxConfig(lookup func(string) string) (sandboxRuntimeConfig, bool, error) {
	image := strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_IMAGE"))
	keys := []string{
		"KAVACHFLOW_SANDBOX_DOCKER_HOST", "KAVACHFLOW_SANDBOX_DOCKER_BINARY", "KAVACHFLOW_SANDBOX_WORKSPACE_ROOT",
		"KAVACHFLOW_SANDBOX_ARTIFACT_ROOT", "KAVACHFLOW_SANDBOX_WORKSPACE_BYTES", "KAVACHFLOW_SANDBOX_ARTIFACT_BYTES",
		"KAVACHFLOW_SANDBOX_ARTIFACT_FILES", "KAVACHFLOW_SANDBOX_TIMEOUT",
	}
	configured := false
	for _, key := range keys {
		if strings.TrimSpace(lookup(key)) != "" {
			configured = true
		}
	}
	if image == "" {
		if configured {
			return sandboxRuntimeConfig{}, false, errors.New("sandbox settings require KAVACHFLOW_SANDBOX_IMAGE")
		}
		return sandboxRuntimeConfig{}, false, nil
	}
	if !sandboxImagePattern.MatchString(image) {
		return sandboxRuntimeConfig{}, false, errors.New("KAVACHFLOW_SANDBOX_IMAGE must be pinned by sha256 digest")
	}
	config := sandboxRuntimeConfig{
		Image: image, DockerHost: strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_DOCKER_HOST")),
		DockerBinary:   strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_DOCKER_BINARY")),
		WorkspaceRoot:  strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_WORKSPACE_ROOT")),
		ArtifactRoot:   strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_ARTIFACT_ROOT")),
		WorkspaceBytes: 64 * 1024 * 1024, ArtifactBytes: 32 * 1024 * 1024,
		ArtifactFiles: 50, Timeout: 5 * time.Minute,
	}
	if config.DockerHost == "" {
		return sandboxRuntimeConfig{}, false, errors.New("sandbox requires KAVACHFLOW_SANDBOX_DOCKER_HOST pointing to a dedicated rootless Docker Unix socket")
	}
	socket, err := url.Parse(config.DockerHost)
	if err != nil || socket.Scheme != "unix" || !filepath.IsAbs(socket.Path) || socket.Host != "" {
		return sandboxRuntimeConfig{}, false, errors.New("KAVACHFLOW_SANDBOX_DOCKER_HOST must be a unix:///absolute/path socket")
	}
	if config.ArtifactRoot == "" {
		return sandboxRuntimeConfig{}, false, errors.New("KAVACHFLOW_SANDBOX_ARTIFACT_ROOT must point to owner-managed artifact storage")
	}
	if config.DockerBinary == "" {
		config.DockerBinary = "docker"
	}
	if config.WorkspaceRoot == "" {
		config.WorkspaceRoot = "/tmp/kavachflow/workspaces"
	}
	if value := strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_WORKSPACE_BYTES")); value != "" {
		config.WorkspaceBytes, err = strconv.ParseInt(value, 10, 64)
		if err != nil || config.WorkspaceBytes < 1 || config.WorkspaceBytes > 512*1024*1024 {
			return sandboxRuntimeConfig{}, false, errors.New("KAVACHFLOW_SANDBOX_WORKSPACE_BYTES must be between 1 and 536870912")
		}
	}
	if value := strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_ARTIFACT_BYTES")); value != "" {
		config.ArtifactBytes, err = strconv.ParseInt(value, 10, 64)
		if err != nil || config.ArtifactBytes < 1 || config.ArtifactBytes > 1024*1024*1024 {
			return sandboxRuntimeConfig{}, false, errors.New("KAVACHFLOW_SANDBOX_ARTIFACT_BYTES must be between 1 and 1073741824")
		}
	}
	if value := strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_ARTIFACT_FILES")); value != "" {
		config.ArtifactFiles, err = strconv.Atoi(value)
		if err != nil || config.ArtifactFiles < 1 || config.ArtifactFiles > 1000 {
			return sandboxRuntimeConfig{}, false, errors.New("KAVACHFLOW_SANDBOX_ARTIFACT_FILES must be between 1 and 1000")
		}
	}
	if value := strings.TrimSpace(lookup("KAVACHFLOW_SANDBOX_TIMEOUT")); value != "" {
		config.Timeout, err = time.ParseDuration(value)
		if err != nil || config.Timeout <= 0 || config.Timeout > 30*time.Minute {
			return sandboxRuntimeConfig{}, false, errors.New("KAVACHFLOW_SANDBOX_TIMEOUT must be positive and no greater than 30m")
		}
	}
	return config, true, nil
}

func (c sandboxRuntimeConfig) String() string {
	return fmt.Sprintf("image=%s workspace_bytes=%d artifact_bytes=%d artifact_files=%d timeout=%s", c.Image, c.WorkspaceBytes, c.ArtifactBytes, c.ArtifactFiles, c.Timeout)
}
