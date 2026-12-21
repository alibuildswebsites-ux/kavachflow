//go:build integration

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
)

func TestSandboxStartupPreflightUsesConfiguredRootlessDaemon(t *testing.T) {
	dockerHost := os.Getenv("KAVACHFLOW_SANDBOX_DOCKER_HOST")
	image := os.Getenv("KAVACHFLOW_SANDBOX_TEST_IMAGE")
	if dockerHost == "" && image == "" {
		if os.Getenv("KAVACHFLOW_REQUIRE_ROOTLESS_SANDBOX") == "1" {
			t.Fatal("rootless Docker integration environment is required")
		}
		t.Skip("rootless Docker integration environment not configured; set KAVACHFLOW_SANDBOX_DOCKER_HOST and KAVACHFLOW_SANDBOX_TEST_IMAGE to enable")
	}
	if dockerHost == "" || image == "" {
		t.Fatal("KAVACHFLOW_SANDBOX_DOCKER_HOST and KAVACHFLOW_SANDBOX_TEST_IMAGE must be configured together")
	}
	workspaceRoot := filepath.Join(t.TempDir(), "workspaces")
	artifactRoot := filepath.Join(t.TempDir(), "artifacts")
	values := map[string]string{
		"KAVACHFLOW_SANDBOX_IMAGE":          image,
		"KAVACHFLOW_SANDBOX_DOCKER_HOST":    dockerHost,
		"KAVACHFLOW_SANDBOX_WORKSPACE_ROOT": workspaceRoot,
		"KAVACHFLOW_SANDBOX_ARTIFACT_ROOT":  artifactRoot,
	}
	config, enabled, err := parseSandboxConfig(func(key string) string { return values[key] })
	if err != nil || !enabled {
		t.Fatalf("parseSandboxConfig() = %+v enabled=%v err=%v", config, enabled, err)
	}
	manager, err := sandbox.NewWorkspaceManager(sandbox.WorkspaceConfig{
		Root: config.WorkspaceRoot, ArtifactRoot: config.ArtifactRoot, MaxWorkspaceBytes: config.WorkspaceBytes,
		MaxArtifactBytes: config.ArtifactBytes, MaxArtifactFiles: config.ArtifactFiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	runner := sandbox.Runner{
		DockerBinary: config.DockerBinary, DockerHost: config.DockerHost, AllowedImages: map[string]struct{}{config.Image: {}},
		WorkspaceRoot: manager.Root(), Timeout: config.Timeout, Policy: sandbox.DefaultPolicy(),
	}
	if err := runner.ValidateReady(t.Context()); err != nil {
		t.Fatalf("configured rootless sandbox failed startup preflight: %v", err)
	}
}
