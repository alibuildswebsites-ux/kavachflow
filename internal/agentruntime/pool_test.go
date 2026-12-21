package agentruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibuildswebsites-ux/kavachflow/internal/skills"
)

func TestRuntimePoolRejectsUnapprovedModelsAndInvalidProfilesBeforeInitialization(t *testing.T) {
	pool, err := NewRuntimePool(context.Background(), Config{}, []string{"gemini-3.5-flash-lite", "gemini-2.5-flash-lite"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ForProfile("gemini-pro", ""); !errors.Is(err, ErrModelNotAllowed) {
		t.Fatalf("unapproved model error=%v", err)
	}
	if _, err := pool.ForProfile("gemini-3.5-flash-lite", strings.Repeat("x", 4001)); err == nil {
		t.Fatal("oversized owner instructions accepted")
	}
	if _, err := pool.ForProfile("gemini-3.5-flash-lite", "contains\x00nul"); err == nil {
		t.Fatal("NUL in owner instructions accepted")
	}
	if _, err := pool.ForProfile("gemini-3.5-flash-lite", ""); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("allowed model should reach runtime configuration check, got %v", err)
	}
}

func TestRuntimePoolValidatesAllowlist(t *testing.T) {
	for _, models := range [][]string{nil, {"model", "model"}, {" bad model "}} {
		if _, err := NewRuntimePool(context.Background(), Config{}, models); err == nil {
			t.Fatalf("invalid allowlist accepted: %v", models)
		}
	}
}

func TestRuntimePoolStatsExposeAllowlistWithoutOwnerInstructions(t *testing.T) {
	pool, err := NewRuntimePool(context.Background(), Config{}, []string{"model-b", "model-a"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = pool.ForProfile("model-a", "private owner instructions")
	stats := pool.Stats()
	if stats.RuntimeCreations != 0 || stats.CachedProfiles != 0 || stats.CacheHits != 0 {
		t.Fatalf("failed runtime initialization was counted as ready: %+v", stats)
	}
	if strings.Join(stats.AllowedModels, ",") != "model-a,model-b" {
		t.Fatalf("allowed models are not stable: %v", stats.AllowedModels)
	}
	if strings.Contains(strings.Join(stats.AllowedModels, ","), "private owner instructions") {
		t.Fatal("runtime metrics expose owner instructions")
	}
}

func TestNewSkillToolsetLoadsOnlyInstalledSkillDirectories(t *testing.T) {
	root := t.TempDir()
	id := "0123456789abcdef0123456789abcdef"
	skillDir := filepath.Join(root, id, "frontend-design")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "---\nname: frontend-design\ndescription: Frontend layout and component design guidance.\nlicense: MIT\n---\nPrefer responsive accessible layouts.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	contentHash, err := skillsHashForTest(filepath.Join(root, id, "frontend-design"))
	if err != nil {
		t.Fatal(err)
	}
	metadata := map[string]skills.InstalledMetadata{id: {Name: "frontend-design", ContentHash: contentHash}}
	set, err := newSkillToolset(context.Background(), root, []string{id}, metadata)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := set.Tools(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 3 {
		t.Fatalf("skill toolset tools=%d, want list/load/load-resource", len(tools))
	}
}

func TestNewSkillToolsetRejectsMalformedInstalledSkill(t *testing.T) {
	root := t.TempDir()
	id := "0123456789abcdef0123456789abcdef"
	if err := os.MkdirAll(filepath.Join(root, id, "bad-name"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, id, "bad-name", "SKILL.md"), []byte("no frontmatter"), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata := map[string]skills.InstalledMetadata{id: {Name: "bad-name", ContentHash: strings.Repeat("a", 64)}}
	if _, err := newSkillToolset(context.Background(), root, []string{id}, metadata); err == nil {
		t.Fatal("malformed installed skill was exposed to ADK")
	}
}

func skillsHashForTest(root string) (string, error) {
	return skills.HashInstalledTree(root)
}

func TestRuntimePoolReloadsSkillsInstalledAfterWorkerStartup(t *testing.T) {
	root := t.TempDir()
	id := "0123456789abcdef0123456789abcdef"
	skillDir := filepath.Join(root, id, "late-skill")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "---\nname: late-skill\ndescription: A skill installed after worker startup to verify live registry refresh behavior.\nlicense: MIT\n---\nUse this skill when its task matches.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := skills.HashInstalledTree(skillDir)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := NewRuntimePool(context.Background(), Config{SkillRoot: root, LoadInstalledSkills: func() (map[string]skills.InstalledMetadata, error) {
		return map[string]skills.InstalledMetadata{id: {Name: "late-skill", ContentHash: digest}}, nil
	}}, []string{"gemini-3.5-flash-lite"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.ForProfileWithSkills("gemini-3.5-flash-lite", "", []string{id})
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("runtime did not reach model/database configuration after loading newly installed skill: %v", err)
	}
}

func TestTaskScopedWorkerProfilesHaveDistinctRuntimeKeysAndCanBeReleasedIndividually(t *testing.T) {
	model := "gemini-3.5-flash-lite"
	instructions := "task-specific worker"
	skillIDs := []string{"0123456789abcdef0123456789abcdef"}
	firstKey := runtimeProfileCacheKey("agent-one", model, instructions, skillIDs)
	secondKey := runtimeProfileCacheKey("agent-two", model, instructions, skillIDs)
	if firstKey == secondKey {
		t.Fatal("different task-specific agents share a runtime cache key")
	}
	pool := &RuntimePool{entries: map[string]*Runtime{firstKey: {}, secondKey: {}}}
	if err := pool.CloseAgentProfile("agent-one", model, instructions, skillIDs); err != nil {
		t.Fatal(err)
	}
	if _, exists := pool.entries[firstKey]; exists {
		t.Fatal("released specialist runtime remains cached")
	}
	if _, exists := pool.entries[secondKey]; !exists {
		t.Fatal("releasing one specialist removed another specialist's runtime")
	}
}
