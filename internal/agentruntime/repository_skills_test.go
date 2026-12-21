package agentruntime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/skills"
)

func TestRepositorySkillToolsetExposesOnlyApprovedSkillsAndLoadsInstructions(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	root := t.TempDir()
	id := "0123456789abcdef0123456789abcdef"
	skillDir := filepath.Join(root, id, "agent-protocol")
	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "---\nname: agent-protocol\ndescription: Guidance for coordinating agents through structured messages.\nlicense: MIT\n---\nUse explicit request IDs and verify replies.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "references", "protocol.md"), []byte("Protocol details."), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := skills.HashInstalledTree(skillDir)
	if err != nil {
		t.Fatal(err)
	}
	store.PutSkill(platform.Skill{ID: id, Name: "agent-protocol", ContentHash: digest, SecurityStatus: "passed", Compatibility: "installed:" + id + ";license:MIT"})
	store.PutSkill(platform.Skill{ID: "abcdef0123456789abcdef0123456789", Name: "unapproved", ContentHash: strings.Repeat("0", 64), SecurityStatus: "pending", Compatibility: "installed:abcdef0123456789abcdef0123456789;license:MIT"})

	set, err := NewRepositorySkillToolset(ctx, store, root)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := set.Tools(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 3 {
		t.Fatalf("parent skill tools=%d, want list/load/load-resource", len(tools))
	}
	for _, want := range []string{"list_skills", "load_skill", "load_skill_resource"} {
		found := false
		for _, item := range tools {
			if item.Name() == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("parent skill toolset is missing %q", want)
		}
	}

	source := &repositorySkillSource{repository: store, root: root}
	frontmatters, err := source.ListFrontmatters(ctx)
	if err != nil || len(frontmatters) != 1 || frontmatters[0].Name != "agent-protocol" {
		t.Fatalf("approved frontmatters=%+v err=%v", frontmatters, err)
	}
	instructions, err := source.LoadInstructions(ctx, "agent-protocol")
	if err != nil || !strings.Contains(instructions, "verify replies") {
		t.Fatalf("loaded instructions=%q err=%v", instructions, err)
	}
	resources, err := source.ListResources(ctx, "agent-protocol", "references")
	if err != nil || len(resources) != 1 || resources[0] != "references/protocol.md" {
		t.Fatalf("skill resources=%v err=%v", resources, err)
	}
}

func TestRepositorySkillSourceRefreshesRegistryWithoutRestart(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	root := t.TempDir()
	set, err := NewRepositorySkillToolset(ctx, store, root)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := set.Tools(nil)
	if err != nil || len(tools) != 3 {
		t.Fatalf("live parent skill toolset tools=%d err=%v", len(tools), err)
	}
	source := &repositorySkillSource{repository: store, root: root}
	before, err := source.ListFrontmatters(ctx)
	if err != nil || len(before) != 0 {
		t.Fatalf("initial skills=%v err=%v", before, err)
	}
	id := "fedcba9876543210fedcba9876543210"
	skillDir := filepath.Join(root, id, "late-skill")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "---\nname: late-skill\ndescription: A skill installed after parent runtime creation.\nlicense: MIT\n---\nThis skill is now available.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := skills.HashInstalledTree(skillDir)
	if err != nil {
		t.Fatal(err)
	}
	store.PutSkill(platform.Skill{ID: id, Name: "late-skill", ContentHash: digest, SecurityStatus: "passed", Compatibility: "installed:" + id + ";license:MIT"})
	after, err := source.ListFrontmatters(ctx)
	if err != nil || len(after) != 1 || after[0].Name != "late-skill" {
		t.Fatalf("refreshed skills=%v err=%v", after, err)
	}
	instructions, err := source.LoadInstructions(ctx, "late-skill")
	if err != nil || !strings.Contains(instructions, "available") {
		t.Fatalf("late skill instructions=%q err=%v", instructions, err)
	}
}

func TestRepositorySkillSourceRejectsTamperedApprovedSkill(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	root := t.TempDir()
	id := "0123456789abcdef0123456789abcdef"
	skillDir := filepath.Join(root, id, "trusted-skill")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "---\nname: trusted-skill\ndescription: A registered skill used to test integrity validation.\nlicense: MIT\n---\nOriginal instruction.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := skills.HashInstalledTree(skillDir)
	if err != nil {
		t.Fatal(err)
	}
	store.PutSkill(platform.Skill{ID: id, Name: "trusted-skill", ContentHash: digest, SecurityStatus: "passed", Compatibility: "installed:" + id + ";license:MIT"})
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(strings.Replace(manifest, "Original", "Tampered", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	source := &repositorySkillSource{repository: store, root: root}
	if _, err := source.ListFrontmatters(ctx); err == nil || !strings.Contains(err.Error(), "integrity validation failed") {
		t.Fatalf("tampered approved skill was not rejected: %v", err)
	}
}

// TestRepositorySkillToolsetAgainstConfiguredRegistry is an optional read-only
// smoke test for staging/production deployments. It does not create tasks,
// write database rows, or invoke a model.
func TestRepositorySkillToolsetAgainstConfiguredRegistry(t *testing.T) {
	databaseURL := strings.TrimSpace(os.Getenv("KAVACHFLOW_SKILL_SMOKE_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set KAVACHFLOW_SKILL_SMOKE_DATABASE_URL to smoke-test a configured PostgreSQL skill registry")
	}
	root := strings.TrimSpace(os.Getenv("KAVACHFLOW_SKILLS_ROOT"))
	if root == "" {
		t.Fatal("KAVACHFLOW_SKILLS_ROOT is required when the skill registry smoke test is enabled")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := platform.NewPostgresStore(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to configured skill registry: %v", err)
	}
	defer store.Close()
	if err := store.SchemaReady(ctx); err != nil {
		t.Fatalf("configured database schema is not ready: %v", err)
	}
	source := &repositorySkillSource{repository: store, root: root}
	frontmatters, err := source.ListFrontmatters(ctx)
	if err != nil {
		t.Fatalf("load approved installed skills: %v", err)
	}
	if len(frontmatters) == 0 {
		t.Fatal("configured approved-skill registry contains no loadable skills")
	}
	for _, frontmatter := range frontmatters {
		instructions, err := source.LoadInstructions(ctx, frontmatter.Name)
		if err != nil || strings.TrimSpace(instructions) == "" {
			t.Fatalf("load instructions for %q: err=%v empty=%t", frontmatter.Name, err, strings.TrimSpace(instructions) == "")
		}
	}
	set, err := NewRepositorySkillToolset(ctx, store, root)
	if err != nil {
		t.Fatalf("create parent SkillToolset: %v", err)
	}
	tools, err := set.Tools(nil)
	if err != nil || len(tools) != 3 {
		t.Fatalf("parent SkillToolset tools=%d err=%v", len(tools), err)
	}
}
