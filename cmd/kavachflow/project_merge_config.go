package main

import (
	"errors"
	"strconv"
	"strings"

	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
)

func parseProjectMergeConfig(getenv func(string) string) (*sandbox.ProjectMerger, bool, error) {
	projectRoot := strings.TrimSpace(getenv("KAVACHFLOW_PROJECT_ROOT"))
	artifactRoot := strings.TrimSpace(getenv("KAVACHFLOW_SANDBOX_ARTIFACT_ROOT"))
	if projectRoot == "" && artifactRoot == "" {
		return nil, false, nil
	}
	if projectRoot == "" || artifactRoot == "" {
		return nil, false, errors.New("KAVACHFLOW_PROJECT_ROOT and KAVACHFLOW_SANDBOX_ARTIFACT_ROOT must be configured together")
	}
	maxBytes := sandbox.DefaultMaxMergeBytes
	if configured := strings.TrimSpace(getenv("KAVACHFLOW_PROJECT_MERGE_MAX_BYTES")); configured != "" {
		value, err := strconv.ParseInt(configured, 10, 64)
		if err != nil || value < 1 || value > 256*1024*1024 {
			return nil, false, errors.New("KAVACHFLOW_PROJECT_MERGE_MAX_BYTES must be between 1 byte and 256 MiB")
		}
		maxBytes = value
	}
	merger, err := sandbox.NewProjectMerger(projectRoot, artifactRoot, maxBytes)
	if err != nil {
		return nil, false, err
	}
	return merger, true, nil
}
