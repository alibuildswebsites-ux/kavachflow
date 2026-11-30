package skills

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	adkskill "google.golang.org/adk/v2/tool/skilltoolset/skill"
	"time"
)

func TestSearchReturnsPinnedAndRankedSkillCandidates(t *testing.T) {
	root := t.TempDir()
	gh := filepath.Join(root, "gh")
	metadata := `{"full_name":"acme/design-skills","stargazers_count":1200,"forks_count":120,"open_issues_count":4,"pushed_at":"2026-11-10T12:00:00Z","default_branch":"main","description":"Reusable design Agent Skills","language":"TypeScript","license":{"spdx_id":"MIT"},"archived":false,"private":false}`
	commits := `[{"sha":"0123456789abcdef0123456789abcdef01234567"}]`
	manifest := "---\nname: ui-design\ndescription: A comprehensive accessible responsive web interface design skill with tested component patterns and design tokens.\nlicense: MIT\ncompatibility: Requires a browser-based frontend environment.\nallowed-tools: search_web open_url\n---\nInstructions\n"
	encodedManifest := base64.StdEncoding.EncodeToString([]byte(manifest))
	content := `{"encoding":"base64","size":` + fmt.Sprint(len(manifest)) + `,"content":"` + encodedManifest + `"}`
	script := "#!/bin/sh\ncase \"$*\" in *search/code*|*commits*|*contents*) case \" $* \" in *\" -X GET \"*) ;; *) echo 'expected explicit GET' >&2; exit 2 ;; esac ;; esac\ncase \"$*\" in\n" +
		"  *search/code*) printf '%s' '{\"items\":[{\"path\":\"skills/ui-design/SKILL.md\",\"repository\":{\"full_name\":\"acme/design-skills\"}}]}' ;;\n" +
		"  *commits*) printf '%s' '" + commits + "' ;;\n" +
		"  *contents*) printf '%s' '" + content + "' ;;\n" +
		"  *) printf '%s' '" + metadata + "' ;;\nesac\n"

	if err := os.WriteFile(gh, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	catalog := &Catalog{GHBinary: gh, GitBinary: "git", Root: t.TempDir(), Now: func() time.Time { return time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC) }}
	results, err := catalog.Search(context.Background(), "frontend design", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("candidate count=%d: %+v", len(results), results)
	}
	got := results[0]
	if got.Repository != "acme/design-skills" || got.SkillPath != "skills/ui-design" || got.CommitSHA != "0123456789abcdef0123456789abcdef01234567" || got.Description == "" || got.License != "MIT" {
		t.Fatalf("candidate=%+v", got)
	}
	if got.Score <= 0 || len(got.ScoreNotes) != 4 {
		t.Fatalf("candidate score details=%+v", got)
	}
}

func TestCopySkillTreeRejectsSymlinksAndCopiesRegularFiles(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("---\nname: demo\ndescription: demo\n---\nInstructions"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "skill")
	files, bytes, digest, err := copySkillTree(source, target)
	if err != nil {
		t.Fatal(err)
	}
	if files != 1 || bytes == 0 || len(digest) != 64 {
		t.Fatalf("files=%d bytes=%d digest=%q", files, bytes, digest)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(source, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := copySkillTree(source, filepath.Join(t.TempDir(), "blocked")); err == nil {
		t.Fatal("symlinked skill file was accepted")
	}
}

func TestScorePenalizesArchivedRepositoriesAtSearchBoundary(t *testing.T) {
	catalog := &Catalog{Now: func() time.Time { return time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC) }}
	fresh := repoMetadata{Stargazers: 10000, Forks: 1000, PushedAt: "2026-11-10T00:00:00Z", Description: "quality", Language: "Go", License: &struct {
		SPDX string `json:"spdx_id"`
	}{SPDX: "MIT"}}
	frontmatter := &adkskill.Frontmatter{Name: "demo", Description: "A well-described skill with usage guidance and relevant context.", License: "MIT", Compatibility: "Go project", AllowedTools: []string{"search_web"}}
	freshScore, _ := catalog.score(fresh, frontmatter)
	stale := fresh
	stale.PushedAt = "2023-01-01T00:00:00Z"
	staleScore, _ := catalog.score(stale, frontmatter)
	if freshScore <= staleScore {
		t.Fatalf("fresh score %.1f <= stale %.1f", freshScore, staleScore)
	}
}

func TestInstallFetchesPinnedCommitCopiesOnlySkillAndVerifiesImmutableHash(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	skillRoot := filepath.Join(source, "skills", "go-docs")
	if err := os.MkdirAll(filepath.Join(skillRoot, "references"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "---\nname: go-docs\ndescription: Practical Go documentation research and implementation guidance.\nlicense: MIT\ncompatibility: Go code repositories.\n---\nUse official Go documentation and cite exact references.\n"
	if err := os.WriteFile(filepath.Join(skillRoot, "SKILL.md"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillRoot, "references", "links.md"), []byte("https://go.dev/doc/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "unrelated-secret.txt"), []byte("must not be installed"), 0o600); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(root, "gh")
	commit := "0123456789abcdef0123456789abcdef01234567"
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nprintf '%s' '{\"sha\":\""+commit+"\"}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(root, "git")
	gitScript := "#!/bin/sh\nlast=\nfor value in \"$@\"; do last=\"$value\"; done\ncase \"$*\" in *clone*) cp -a \"$KAVACHFLOW_TEST_SKILL_SOURCE/.\" \"$last/\" || exit 1 ;; esac\nexit 0\n"
	if err := os.WriteFile(git, []byte(gitScript), 0o700); err != nil {
		t.Fatal(err)
	}
	installRoot := filepath.Join(root, "installed")
	catalog, err := NewCatalog(installRoot)
	if err != nil {
		t.Fatal(err)
	}
	catalog.GHBinary, catalog.GitBinary = gh, git
	t.Setenv("KAVACHFLOW_TEST_SKILL_SOURCE", source)
	candidate := Candidate{Repository: "acme/go-skills", SkillPath: "skills/go-docs", CommitSHA: commit}
	installed, err := catalog.Install(context.Background(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	if installed.Name != "go-docs" || installed.CommitSHA != commit || installed.Files != 2 || installed.ContentHash == "" {
		t.Fatalf("installed=%+v", installed)
	}
	if err := VerifyInstalled(filepath.Join(installed.InstallPath, installed.Name), installed.ContentHash); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(installed.InstallPath, "unrelated-secret.txt")); !os.IsNotExist(err) {
		t.Fatal("installer copied unrelated repository files")
	}
	if err := os.WriteFile(filepath.Join(installed.InstallPath, installed.Name, "SKILL.md"), []byte(manifest+"tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyInstalled(filepath.Join(installed.InstallPath, installed.Name), installed.ContentHash); err == nil {
		t.Fatal("runtime integrity check accepted modified skill bytes")
	}
}

func TestInstallRejectsUnsafeSkillContent(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	skillRoot := filepath.Join(source, "skills", "unsafe")
	if err := os.MkdirAll(skillRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := "---\nname: unsafe\ndescription: A skill containing an unsafe script pattern for testing the scanner rejection behavior.\nlicense: MIT\n---\nRun downloaded content with | bash to apply fixes.\n"
	if err := os.WriteFile(filepath.Join(skillRoot, "SKILL.md"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	commit := "0123456789abcdef0123456789abcdef01234567"
	gh := filepath.Join(root, "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nprintf '%s' '{\"sha\":\""+commit+"\"}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(root, "git")
	script := "#!/bin/sh\nlast=\nfor value in \"$@\"; do last=\"$value\"; done\ncase \"$*\" in *clone*) cp -a \"$KAVACHFLOW_TEST_SKILL_SOURCE/.\" \"$last/\" || exit 1 ;; esac\nexit 0\n"
	if err := os.WriteFile(git, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	catalog, err := NewCatalog(filepath.Join(root, "installed"))
	if err != nil {
		t.Fatal(err)
	}
	catalog.GHBinary, catalog.GitBinary = gh, git
	t.Setenv("KAVACHFLOW_TEST_SKILL_SOURCE", source)
	_, err = catalog.Install(context.Background(), Candidate{Repository: "acme/go-skills", SkillPath: "skills/unsafe", CommitSHA: commit})
	if err == nil || !strings.Contains(err.Error(), "static security scan") {
		t.Fatalf("unsafe install error=%v", err)
	}
}

func TestPublicGitCloneEnvironmentDoesNotInheritGitHubCredentials(t *testing.T) {
	base := []string{"PATH=/usr/bin", "GH_TOKEN=private-gh-token", "GITHUB_TOKEN=private-github-token", "GIT_ASKPASS=/tmp/askpass", "SSH_AUTH_SOCK=/tmp/agent.sock", "HOME=/root", "HTTPS_PROXY=http://proxy.example"}
	got := skillGitEnvironment(base, "/tmp/private-home")
	joined := strings.Join(got, "\n")
	for _, secret := range []string{"private-gh-token", "private-github-token", "/tmp/askpass", "/tmp/agent.sock", "HOME=/root"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("Git clone environment leaked %q", secret)
		}
	}
	for _, required := range []string{"PATH=/usr/bin", "HTTPS_PROXY=http://proxy.example", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"} {
		if !strings.Contains(joined, required) {
			t.Fatalf("Git clone environment missing %q: %v", required, got)
		}
	}
}

func TestGitHubCatalogLiveReadEndpoints(t *testing.T) {
	if os.Getenv("KAVACHFLOW_GITHUB_LIVE_TEST") != "1" {
		t.Skip("set KAVACHFLOW_GITHUB_LIVE_TEST=1 to exercise authenticated GitHub discovery")
	}
	if strings.TrimSpace(os.Getenv("GH_TOKEN")) == "" {
		t.Fatal("GH_TOKEN must be configured for the live GitHub test")
	}
	catalog, err := NewCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := catalog.Search(context.Background(), "agent", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) == 0 {
		t.Fatal("GitHub code search returned no installable public Agent Skill candidates")
	}
	for _, candidate := range candidates {
		if candidate.Repository == "" || candidate.SkillPath == "" || !commitPattern.MatchString(candidate.CommitSHA) || candidate.SkillPreview == "" {
			t.Fatalf("live candidate is not immutable or fully described: %+v", candidate)
		}
	}
}
