package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var gitTaskIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type GitWorktree struct {
	TaskID string `json:"task_id"`
	Path   string `json:"path"`
	Base   string `json:"base"`
}

type GitWorktreeDiff struct {
	Worktree  GitWorktree `json:"worktree"`
	Status    string      `json:"status"`
	Patch     string      `json:"patch"`
	Bytes     int         `json:"bytes"`
	Truncated bool        `json:"truncated"`
}

type GitWorktreeManager struct {
	repositoryRoot string
	worktreeRoot   string
	gitBinary      string
	maxDiffBytes   int64
}

func NewGitWorktreeManager(repositoryRoot, worktreeRoot string, maxDiffBytes int64) (*GitWorktreeManager, error) {
	if maxDiffBytes < 1 || maxDiffBytes > 64*1024*1024 {
		return nil, errors.New("git diff limit must be between 1 byte and 64 MiB")
	}
	repositoryRoot, err := canonicalMergeRoot(repositoryRoot)
	if err != nil {
		return nil, fmt.Errorf("repository root: %w", err)
	}
	worktreeRoot, err = preparePrivateDirectory(worktreeRoot)
	if err != nil {
		return nil, fmt.Errorf("worktree root: %w", err)
	}
	if repositoryRoot == worktreeRoot || withinRoot(repositoryRoot, worktreeRoot) || withinRoot(worktreeRoot, repositoryRoot) {
		return nil, errors.New("repository and worktree roots must be separate directory trees")
	}
	m := &GitWorktreeManager{repositoryRoot: repositoryRoot, worktreeRoot: worktreeRoot, gitBinary: "git", maxDiffBytes: maxDiffBytes}
	if _, err := m.git(context.Background(), repositoryRoot, "rev-parse", "--show-toplevel"); err != nil {
		return nil, fmt.Errorf("validate Git repository: %w", err)
	}
	return m, nil
}

func (m *GitWorktreeManager) RepositoryRoot() string { return m.repositoryRoot }
func (m *GitWorktreeManager) WorktreeRoot() string   { return m.worktreeRoot }

func (m *GitWorktreeManager) Create(ctx context.Context, taskID, base string) (GitWorktree, error) {
	if err := ctx.Err(); err != nil {
		return GitWorktree{}, err
	}
	if !gitTaskIDPattern.MatchString(taskID) {
		return GitWorktree{}, errors.New("task ID contains unsupported characters")
	}
	if strings.TrimSpace(base) == "" {
		base = "HEAD"
	}
	resolvedBase, err := m.resolveCommit(ctx, base)
	if err != nil {
		return GitWorktree{}, err
	}
	path := filepath.Join(m.worktreeRoot, taskID)
	if _, err := os.Stat(path); err == nil {
		return GitWorktree{}, errors.New("task already has a managed worktree")
	} else if !errors.Is(err, os.ErrNotExist) {
		return GitWorktree{}, err
	}
	if err := os.MkdirAll(m.worktreeRoot, 0o700); err != nil {
		return GitWorktree{}, err
	}
	if _, err := m.git(ctx, m.repositoryRoot, "worktree", "add", "--detach", path, resolvedBase); err != nil {
		return GitWorktree{}, fmt.Errorf("create detached task worktree: %w", err)
	}
	return GitWorktree{TaskID: taskID, Path: path, Base: resolvedBase}, nil
}

func (m *GitWorktreeManager) Diff(ctx context.Context, worktree GitWorktree) (GitWorktreeDiff, error) {
	path, err := m.validateWorktree(worktree)
	if err != nil {
		return GitWorktreeDiff{}, err
	}
	statusBytes, err := m.git(ctx, path, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return GitWorktreeDiff{}, fmt.Errorf("inspect worktree status: %w", err)
	}
	status := strings.ReplaceAll(strings.TrimSpace(strings.ReplaceAll(string(statusBytes), "\x00", " ")), "\n", " ")
	tracked, err := m.gitBounded(ctx, path, m.maxDiffBytes, "diff", "--binary", "--no-ext-diff", "--no-color", "HEAD", "--")
	if err != nil {
		return GitWorktreeDiff{}, fmt.Errorf("inspect tracked worktree diff: %w", err)
	}
	untracked, err := m.untrackedPatch(ctx, path, m.maxDiffBytes-int64(len(tracked)))
	if err != nil {
		return GitWorktreeDiff{}, err
	}
	patch := append(tracked, untracked...)
	truncated := int64(len(patch)) >= m.maxDiffBytes
	if len(patch) > int(m.maxDiffBytes) {
		patch = patch[:m.maxDiffBytes]
	}
	return GitWorktreeDiff{Worktree: GitWorktree{TaskID: worktree.TaskID, Path: path, Base: worktree.Base}, Status: status, Patch: string(patch), Bytes: len(patch), Truncated: truncated}, nil
}

func (m *GitWorktreeManager) Remove(ctx context.Context, worktree GitWorktree) error {
	path, err := m.validateWorktree(worktree)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if _, err := m.git(ctx, m.repositoryRoot, "worktree", "remove", "--force", path); err != nil {
		return fmt.Errorf("remove managed task worktree: %w", err)
	}
	return nil
}

func (m *GitWorktreeManager) validateWorktree(worktree GitWorktree) (string, error) {
	if !gitTaskIDPattern.MatchString(worktree.TaskID) {
		return "", errors.New("worktree task ID is invalid")
	}
	path, err := filepath.Abs(worktree.Path)
	if err != nil || path != filepath.Join(m.worktreeRoot, worktree.TaskID) || !withinRoot(m.worktreeRoot, path) {
		return "", errors.New("worktree path is outside the managed root")
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		if err != nil {
			return "", err
		}
		return "", errors.New("managed worktree path is not a directory")
	}
	return path, nil
}

func (m *GitWorktreeManager) resolveCommit(ctx context.Context, base string) (string, error) {
	if strings.ContainsAny(base, "\x00\r\n") || strings.HasPrefix(base, "-") || len(base) > 256 {
		return "", errors.New("Git base revision is invalid")
	}
	resolvedBytes, err := m.git(ctx, m.repositoryRoot, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve Git base revision: %w", err)
	}
	resolved := strings.TrimSpace(string(resolvedBytes))
	if len(resolved) != 40 || strings.IndexFunc(resolved, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) }) >= 0 {
		return "", errors.New("Git returned an invalid base commit")
	}
	return resolved, nil
}

func (m *GitWorktreeManager) untrackedPatch(ctx context.Context, path string, remaining int64) ([]byte, error) {
	if remaining <= 0 {
		return nil, nil
	}
	files, err := m.git(ctx, path, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("list untracked worktree files: %w", err)
	}
	paths := strings.Split(strings.TrimSuffix(string(files), "\x00"), "\x00")
	sort.Strings(paths)
	var output bytes.Buffer
	for _, relative := range paths {
		if relative == "" {
			continue
		}
		if _, err := safeRelativeName(filepath.ToSlash(relative)); err != nil {
			return nil, fmt.Errorf("unsafe untracked path: %w", err)
		}
		patch, err := m.gitBounded(ctx, path, remaining, "diff", "--no-index", "--binary", "--no-ext-diff", "--no-color", "--", "/dev/null", relative)
		if err != nil && len(patch) == 0 {
			return nil, fmt.Errorf("inspect untracked file %q: %w", relative, err)
		}
		output.Write(patch)
		remaining -= int64(len(patch))
		if remaining <= 0 {
			break
		}
	}
	return output.Bytes(), nil
}

func (m *GitWorktreeManager) git(ctx context.Context, directory string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, m.gitBinary, append([]string{"-C", directory}, args...)...)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return nil, errors.New(message)
	}
	return stdout.Bytes(), nil
}

func (m *GitWorktreeManager) gitBounded(ctx context.Context, directory string, limit int64, args ...string) ([]byte, error) {
	if limit < 0 {
		return nil, errors.New("Git diff output limit exceeded")
	}
	command := exec.CommandContext(ctx, m.gitBinary, append([]string{"-C", directory}, args...)...)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	limited := io.LimitReader(stdout, limit+1)
	data, readErr := io.ReadAll(limited)
	waitErr := command.Wait()
	if readErr != nil {
		return data, readErr
	}
	if int64(len(data)) > limit {
		return data[:limit], nil
	}
	if waitErr != nil && strings.TrimSpace(stderr.String()) != "" {
		return data, errors.New(strings.TrimSpace(stderr.String()))
	}
	if waitErr != nil {
		return data, waitErr
	}
	return data, nil
}
