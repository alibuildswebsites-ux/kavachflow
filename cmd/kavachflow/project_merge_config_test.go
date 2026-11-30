package main

import (
	"strings"
	"testing"
)

func TestParseProjectMergeConfigIsDisabledUntilBothRootsAreExplicit(t *testing.T) {
	merger, enabled, err := parseProjectMergeConfig(func(string) string { return "" })
	if err != nil || enabled || merger != nil {
		t.Fatalf("disabled config merger=%v enabled=%v err=%v", merger, enabled, err)
	}
	for _, config := range []map[string]string{
		{"KAVACHFLOW_PROJECT_ROOT": "/tmp/project"},
		{"KAVACHFLOW_SANDBOX_ARTIFACT_ROOT": "/tmp/artifacts"},
	} {
		_, _, err := parseProjectMergeConfig(func(name string) string { return config[name] })
		if err == nil {
			t.Fatalf("incomplete merge config accepted: %#v", config)
		}
	}
}

func TestParseProjectMergeConfigRequiresExistingSeparateRootsAndBoundedLimit(t *testing.T) {
	project, artifacts := t.TempDir(), t.TempDir()
	config := map[string]string{"KAVACHFLOW_PROJECT_ROOT": project, "KAVACHFLOW_SANDBOX_ARTIFACT_ROOT": artifacts}
	merger, enabled, err := parseProjectMergeConfig(func(name string) string { return config[name] })
	if err != nil || !enabled || merger == nil {
		t.Fatalf("valid config merger=%v enabled=%v err=%v", merger, enabled, err)
	}
	config["KAVACHFLOW_PROJECT_MERGE_MAX_BYTES"] = "0"
	if _, _, err := parseProjectMergeConfig(func(name string) string { return config[name] }); err == nil {
		t.Fatal("zero merge size limit accepted")
	}
	config["KAVACHFLOW_PROJECT_MERGE_MAX_BYTES"] = "not-a-number"
	if _, _, err := parseProjectMergeConfig(func(name string) string { return config[name] }); err == nil {
		t.Fatal("non-numeric merge size limit accepted")
	}
	config["KAVACHFLOW_PROJECT_MERGE_MAX_BYTES"] = ""
	config["KAVACHFLOW_SANDBOX_ARTIFACT_ROOT"] = project
	_, _, err = parseProjectMergeConfig(func(name string) string { return config[name] })
	if err == nil || !strings.Contains(err.Error(), "separate") {
		t.Fatalf("overlapping project and artifact roots error=%v", err)
	}
}
