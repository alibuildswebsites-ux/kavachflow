package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitTestRun(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return string(output)
}

func TestGitWorktreeManagerCreatesInspectsAndRemovesDetachedTaskTree(t *testing.T) {
	repository := t.TempDir()
	worktrees := t.TempDir()
	if err := os.WriteFile(filepath.Join(repository, "README.md"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTestRun(t, repository, "init", "--initial-branch=main")
	gitTestRun(t, repository, "add", "README.md")
	gitTestRun(t, repository, "commit", "-m", "initial")
	manager, err := NewGitWorktreeManager(repository, worktrees, 64*1024)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := manager.Create(context.Background(), "task-1", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if tree.Base == "HEAD" || len(tree.Base) != 40 {
		t.Fatalf("worktree base=%q", tree.Base)
	}
	if err := os.WriteFile(filepath.Join(tree.Path, "README.md"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree.Path, "new.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diff, err := manager.Diff(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff.Status, "README.md") || !strings.Contains(diff.Status, "new.txt") || !strings.Contains(diff.Patch, "changed") || !strings.Contains(diff.Patch, "new") {
		t.Fatalf("worktree diff=%+v", diff)
	}
	if err := manager.Remove(context.Background(), tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed worktree remains: %v", err)
	}
}

func TestGitWorktreeManagerRejectsUnsafeInputsAndBoundsDiff(t *testing.T) {
	repository, worktrees := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(repository, "file.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTestRun(t, repository, "init")
	gitTestRun(t, repository, "add", "file.txt")
	gitTestRun(t, repository, "commit", "-m", "initial")
	manager, err := NewGitWorktreeManager(repository, worktrees, 32)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Create(context.Background(), "../escape", "HEAD"); err == nil {
		t.Fatal("unsafe task ID accepted")
	}
	if _, err := manager.Create(context.Background(), "task-unsafe", "--help"); err == nil {
		t.Fatal("option-like base revision accepted")
	}
	tree, err := manager.Create(context.Background(), "bounded", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree.Path, "file.txt"), []byte(strings.Repeat("x", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	diff, err := manager.Diff(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Bytes > 32 || !diff.Truncated {
		t.Fatalf("bounded diff=%+v", diff)
	}
	if err := manager.Remove(context.Background(), tree); err != nil {
		t.Fatal(err)
	}
}
