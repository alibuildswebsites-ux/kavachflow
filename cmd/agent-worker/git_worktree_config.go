package main

import (
	"errors"
	"strconv"
	"strings"

	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
)

type gitWorktreeRuntimeConfig struct {
	RepositoryRoot string
	WorktreeRoot   string
	MaxDiffBytes   int64
}

func parseGitWorktreeConfig(lookup func(string) string) (gitWorktreeRuntimeConfig, bool, error) {
	repositoryRoot := strings.TrimSpace(lookup("KAVACHFLOW_PROJECT_ROOT"))
	worktreeRoot := strings.TrimSpace(lookup("KAVACHFLOW_GIT_WORKTREE_ROOT"))
	if repositoryRoot == "" && worktreeRoot == "" {
		return gitWorktreeRuntimeConfig{}, false, nil
	}
	if repositoryRoot == "" || worktreeRoot == "" {
		return gitWorktreeRuntimeConfig{}, false, errors.New("KAVACHFLOW_PROJECT_ROOT and KAVACHFLOW_GIT_WORKTREE_ROOT must be configured together")
	}
	maxDiffBytes := int64(4 * 1024 * 1024)
	if value := strings.TrimSpace(lookup("KAVACHFLOW_GIT_MAX_DIFF_BYTES")); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed < 1 || parsed > 64*1024*1024 {
			return gitWorktreeRuntimeConfig{}, false, errors.New("KAVACHFLOW_GIT_MAX_DIFF_BYTES must be between 1 and 67108864")
		}
		maxDiffBytes = parsed
	}
	if _, err := sandbox.NewGitWorktreeManager(repositoryRoot, worktreeRoot, maxDiffBytes); err != nil {
		return gitWorktreeRuntimeConfig{}, false, err
	}
	return gitWorktreeRuntimeConfig{RepositoryRoot: repositoryRoot, WorktreeRoot: worktreeRoot, MaxDiffBytes: maxDiffBytes}, true, nil
}
