package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestParseGitWorktreeConfigRequiresSeparateRootsAndValidLimit(t *testing.T) {
	projectRoot, worktreeRoot := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(projectRoot, "file.txt"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init"}, {"add", "file.txt"}, {"commit", "-m", "initial"}} {
		command := exec.Command("git", append([]string{"-C", projectRoot}, args...)...)
		command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	values := map[string]string{
		"KAVACHFLOW_PROJECT_ROOT":      projectRoot,
		"KAVACHFLOW_GIT_WORKTREE_ROOT": worktreeRoot,
	}
	getenv := func(key string) string { return values[key] }
	config, enabled, err := parseGitWorktreeConfig(getenv)
	if err != nil || !enabled || config.MaxDiffBytes == 0 {
		t.Fatalf("config=%+v enabled=%v err=%v", config, enabled, err)
	}
	values["KAVACHFLOW_GIT_MAX_DIFF_BYTES"] = "0"
	if _, _, err := parseGitWorktreeConfig(getenv); err == nil {
		t.Fatal("invalid Git diff limit accepted")
	}
	delete(values, "KAVACHFLOW_PROJECT_ROOT")
	if _, _, err := parseGitWorktreeConfig(getenv); err == nil {
		t.Fatal("missing project root accepted")
	}
}
