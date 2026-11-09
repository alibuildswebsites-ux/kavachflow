package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseSandboxConfigDisabledByDefault(t *testing.T) {
	config, enabled, err := parseSandboxConfig(func(string) string { return "" })
	if err != nil || enabled {
		t.Fatalf("default sandbox config = %+v enabled=%v err=%v", config, enabled, err)
	}
}

func TestParseSandboxConfigRequiresCompleteRootlessConfiguration(t *testing.T) {
	image := "registry.example/worker@sha256:" + strings.Repeat("a", 64)
	cases := []struct {
		name   string
		values map[string]string
	}{
		{name: "image without Docker socket", values: map[string]string{"KAVACHFLOW_SANDBOX_IMAGE": image, "KAVACHFLOW_SANDBOX_ARTIFACT_ROOT": "/var/lib/kavachflow/artifacts"}},
		{name: "image without artifact root", values: map[string]string{"KAVACHFLOW_SANDBOX_IMAGE": image, "KAVACHFLOW_SANDBOX_DOCKER_HOST": "unix:///run/user/1000/docker.sock"}},
		{name: "Docker socket without image", values: map[string]string{"KAVACHFLOW_SANDBOX_DOCKER_HOST": "unix:///run/user/1000/docker.sock"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := parseSandboxConfig(func(key string) string { return test.values[key] }); err == nil {
				t.Fatal("incomplete sandbox configuration accepted")
			}
		})
	}
}

func TestParseSandboxConfigRequiresPinnedImageAndUnixSocket(t *testing.T) {
	base := map[string]string{
		"KAVACHFLOW_SANDBOX_IMAGE":         "registry.example/worker:latest",
		"KAVACHFLOW_SANDBOX_DOCKER_HOST":   "tcp://127.0.0.1:2375",
		"KAVACHFLOW_SANDBOX_ARTIFACT_ROOT": "/var/lib/kavachflow/artifacts",
	}
	for _, key := range []string{"KAVACHFLOW_SANDBOX_IMAGE", "KAVACHFLOW_SANDBOX_DOCKER_HOST"} {
		t.Run(key, func(t *testing.T) {
			values := map[string]string{}
			for k, v := range base {
				values[k] = v
			}
			if key == "KAVACHFLOW_SANDBOX_IMAGE" {
				values[key] = "registry.example/worker:latest"
			} else {
				values[key] = "tcp://127.0.0.1:2375"
			}
			if _, _, err := parseSandboxConfig(func(k string) string { return values[k] }); err == nil {
				t.Fatal("unsafe sandbox endpoint/image accepted")
			}
		})
	}
}

func TestParseSandboxConfigAppliesValidatedLimits(t *testing.T) {
	values := map[string]string{
		"KAVACHFLOW_SANDBOX_IMAGE":           "registry.example/worker@sha256:" + strings.Repeat("b", 64),
		"KAVACHFLOW_SANDBOX_DOCKER_HOST":     "unix:///run/user/1000/docker.sock",
		"KAVACHFLOW_SANDBOX_ARTIFACT_ROOT":   "/var/lib/kavachflow/artifacts",
		"KAVACHFLOW_SANDBOX_WORKSPACE_ROOT":  "/tmp/kavachflow/workspaces",
		"KAVACHFLOW_SANDBOX_WORKSPACE_BYTES": "67108864",
		"KAVACHFLOW_SANDBOX_ARTIFACT_BYTES":  "33554432",
		"KAVACHFLOW_SANDBOX_ARTIFACT_FILES":  "50",
		"KAVACHFLOW_SANDBOX_TIMEOUT":         "10m",
	}
	config, enabled, err := parseSandboxConfig(func(key string) string { return values[key] })
	if err != nil || !enabled {
		t.Fatalf("sandbox config = %+v enabled=%v err=%v", config, enabled, err)
	}
	if config.WorkspaceRoot != "/tmp/kavachflow/workspaces" || config.ArtifactRoot != "/var/lib/kavachflow/artifacts" || config.WorkspaceBytes != 64*1024*1024 || config.ArtifactBytes != 32*1024*1024 || config.ArtifactFiles != 50 || config.Timeout != 10*time.Minute {
		t.Fatalf("sandbox config values = %+v", config)
	}
}

func TestParseSandboxConfigRejectsInvalidLimits(t *testing.T) {
	base := map[string]string{
		"KAVACHFLOW_SANDBOX_IMAGE":         "registry.example/worker@sha256:" + strings.Repeat("c", 64),
		"KAVACHFLOW_SANDBOX_DOCKER_HOST":   "unix:///run/user/1000/docker.sock",
		"KAVACHFLOW_SANDBOX_ARTIFACT_ROOT": "/var/lib/kavachflow/artifacts",
	}
	for key, value := range map[string]string{
		"KAVACHFLOW_SANDBOX_WORKSPACE_BYTES": "0",
		"KAVACHFLOW_SANDBOX_ARTIFACT_BYTES":  "-1",
		"KAVACHFLOW_SANDBOX_ARTIFACT_FILES":  "1001",
		"KAVACHFLOW_SANDBOX_TIMEOUT":         "31m",
	} {
		t.Run(key, func(t *testing.T) {
			values := map[string]string{}
			for k, v := range base {
				values[k] = v
			}
			values[key] = value
			if _, _, err := parseSandboxConfig(func(k string) string { return values[k] }); err == nil {
				t.Fatalf("invalid value %q for %s accepted", value, key)
			}
		})
	}
}
