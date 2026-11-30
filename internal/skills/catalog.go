package skills

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	adkskill "google.golang.org/adk/v2/tool/skilltoolset/skill"
)

const (
	maxSearchCandidates = 50
	maxSkillFiles       = 100
	maxSkillBytes       = 8 << 20
)

var (
	repositoryNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	commitPattern         = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
)

type Candidate struct {
	Repository            string    `json:"repository"`
	SkillPath             string    `json:"skill_path"`
	CommitSHA             string    `json:"commit_sha"`
	Stars                 int       `json:"stars"`
	Forks                 int       `json:"forks"`
	OpenIssues            int       `json:"open_issues"`
	PushedAt              time.Time `json:"pushed_at"`
	License               string    `json:"license,omitempty"`
	RepositoryLicense     string    `json:"repository_license,omitempty"`
	Compatibility         string    `json:"compatibility,omitempty"`
	Language              string    `json:"language,omitempty"`
	Description           string    `json:"description,omitempty"`
	SkillPreview          string    `json:"skill_preview,omitempty"`
	RepositoryDescription string    `json:"repository_description,omitempty"`
	Score                 float64   `json:"score"`
	ScoreNotes            []string  `json:"score_notes"`
}

type InstalledMetadata struct {
	Name        string `json:"name"`
	ContentHash string `json:"content_hash"`
}

// VerifyInstalled checks the on-disk immutable skill tree against the exact
// content hash persisted in the skill registry before exposing it to an ADK
// runtime. It rejects symlinks, special files and oversized content.
func HashInstalledTree(skillDirectory string) (string, error) { return hashSkillTree(skillDirectory) }

func VerifyInstalled(skillDirectory, expectedHash string) error {
	if strings.TrimSpace(expectedHash) == "" || len(expectedHash) != 64 {
		return errors.New("installed skill content hash is missing or invalid")
	}
	actual, err := hashSkillTree(skillDirectory)
	if err != nil {
		return err
	}
	if !strings.EqualFold(actual, expectedHash) {
		return errors.New("installed skill bytes differ from the persisted content hash")
	}
	manifestPath := filepath.Join(skillDirectory, "SKILL.md")
	file, err := os.Open(manifestPath)
	if err != nil {
		return errors.New("installed skill has no readable SKILL.md")
	}
	frontmatter, parseErr := adkskill.Parse(bufio.NewReader(file))
	closeErr := file.Close()
	if parseErr != nil || closeErr != nil || frontmatter == nil {
		return errors.New("installed skill has invalid Agent Skills frontmatter")
	}
	if strings.TrimSpace(frontmatter.Name) != filepath.Base(skillDirectory) {
		return errors.New("installed skill name does not match its directory")
	}
	return nil
}

type InstallResult struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Repository  string `json:"repository"`
	SkillPath   string `json:"skill_path"`
	CommitSHA   string `json:"commit_sha"`
	License     string `json:"license"`
	ContentHash string `json:"content_hash"`
	InstallPath string `json:"install_path"`
	Files       int    `json:"files"`
	Bytes       int64  `json:"bytes"`
}

type Catalog struct {
	GHBinary  string
	GitBinary string
	Root      string
	Now       func() time.Time
}

func NewCatalog(root string) (*Catalog, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, errors.New("skill installation root is required")
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("create skill installation root: %w", err)
	}
	return &Catalog{GHBinary: "gh", GitBinary: "git", Root: root, Now: time.Now}, nil
}

func (c *Catalog) Search(ctx context.Context, query string, limit int) ([]Candidate, error) {
	if c == nil || c.Root == "" {
		return nil, errors.New("skill catalog is not configured")
	}
	query = strings.TrimSpace(query)
	if query == "" || len(query) > 240 || strings.ContainsRune(query, '\x00') {
		return nil, errors.New("skill search query must be 1 to 240 bytes")
	}
	if limit <= 0 || limit > maxSearchCandidates {
		limit = 20
	}
	gh := c.GHBinary
	if gh == "" {
		gh = "gh"
	}
	searchQuery := "filename:SKILL.md " + query
	cmd := exec.CommandContext(ctx, gh, "api", "-X", "GET", "search/code", "-f", "q="+searchQuery, "-F", "per_page=50")
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
	output, err := cmd.Output()
	var searchErr error
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			searchErr = fmt.Errorf("authenticated GitHub code search failed: %s", strings.TrimSpace(string(exitErr.Stderr)))
		} else {
			searchErr = fmt.Errorf("run GitHub code search: %w", err)
		}
	}
	seen := make(map[string]struct{})
	candidates := make([]Candidate, 0, limit)
	if searchErr == nil {
		var result struct {
			Items []struct {
				Path       string `json:"path"`
				Repository struct {
					FullName string `json:"full_name"`
				} `json:"repository"`
			} `json:"items"`
		}
		if err := json.Unmarshal(output, &result); err != nil {
			searchErr = fmt.Errorf("decode GitHub code-search response: %w", err)
		} else {
			for _, item := range result.Items {
				repo := strings.TrimSpace(item.Repository.FullName)
				skillPath := path.Dir(path.Clean(item.Path))
				if repo == "" || !repositoryNamePattern.MatchString(repo) || !fs.ValidPath(skillPath) || skillPath == "." || strings.HasPrefix(skillPath, "../") {
					continue
				}
				key := strings.ToLower(repo + "//" + skillPath)
				if _, exists := seen[key]; exists {
					continue
				}
				seen[key] = struct{}{}
				candidate, err := c.candidateMetadata(ctx, repo, skillPath)
				if err != nil {
					continue
				}
				candidates = append(candidates, candidate)
				if len(candidates) >= limit*2 {
					break
				}
			}
		}
	}
	// GitHub code search is not available to every valid token configuration,
	// and it can return only repository-root SKILL.md files. Fall back to
	// repository search plus immutable Git tree inspection so nested skill
	// directories remain discoverable without broadening token permissions.
	if len(candidates) == 0 {
		treeCandidates, treeErr := c.searchRepositoryTrees(ctx, gh, query, limit, seen)
		if treeErr == nil {
			candidates = append(candidates, treeCandidates...)
		} else if searchErr != nil {
			return nil, fmt.Errorf("%v; repository-tree fallback failed: %w", searchErr, treeErr)
		} else if len(treeCandidates) == 0 {
			return []Candidate{}, nil
		}
	}
	slices.SortFunc(candidates, func(a, b Candidate) int {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		if a.Repository < b.Repository {
			return -1
		}
		if a.Repository > b.Repository {
			return 1
		}
		return strings.Compare(a.SkillPath, b.SkillPath)
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	if len(candidates) == 0 {
		return []Candidate{}, nil
	}
	return candidates, nil
}

func (c *Catalog) searchRepositoryTrees(ctx context.Context, gh, query string, limit int, seen map[string]struct{}) ([]Candidate, error) {
	queries := []string{"agent skills in:readme"}
	terms := strings.Join(strings.Fields(query), " ")
	if terms != "" && !strings.EqualFold(terms, "agent skills") {
		queries = append(queries, terms+" skills in:readme")
	}
	candidates := make([]Candidate, 0, limit)
	seenRepos := make(map[string]struct{})
	inspected := 0
	for _, repoQuery := range queries {
		searchCommand := exec.CommandContext(ctx, gh, "api", "-X", "GET", "search/repositories", "-f", "q="+repoQuery, "-F", "per_page=30", "-f", "sort=stars", "-f", "order=desc")
		searchCommand.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
		searchOutput, err := searchCommand.Output()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return nil, fmt.Errorf("GitHub repository search failed: %s", strings.TrimSpace(string(exitErr.Stderr)))
			}
			return nil, fmt.Errorf("run GitHub repository search: %w", err)
		}
		var result struct {
			Items []struct {
				FullName      string `json:"full_name"`
				DefaultBranch string `json:"default_branch"`
			} `json:"items"`
		}
		if err := json.Unmarshal(searchOutput, &result); err != nil {
			return nil, fmt.Errorf("decode GitHub repository-search response: %w", err)
		}
		for _, repo := range result.Items {
			name := strings.TrimSpace(repo.FullName)
			if !repositoryNamePattern.MatchString(name) || repo.DefaultBranch == "" {
				continue
			}
			keyRepo := strings.ToLower(name)
			if _, exists := seenRepos[keyRepo]; exists {
				continue
			}
			seenRepos[keyRepo] = struct{}{}
			treeEndpoint := "repos/" + name + "/git/trees/" + url.PathEscape(repo.DefaultBranch)
			treeCommand := exec.CommandContext(ctx, gh, "api", "-X", "GET", treeEndpoint, "-F", "recursive=1")
			treeCommand.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
			treeOutput, err := treeCommand.Output()
			if err != nil {
				continue
			}
			var tree struct {
				Truncated bool `json:"truncated"`
				Tree      []struct {
					Path string `json:"path"`
					Type string `json:"type"`
				} `json:"tree"`
			}
			if json.Unmarshal(treeOutput, &tree) != nil || tree.Truncated {
				continue
			}
			for _, entry := range tree.Tree {
				if entry.Type != "blob" || path.Base(entry.Path) != "SKILL.md" {
					continue
				}
				skillPath := path.Dir(path.Clean(entry.Path))
				if !fs.ValidPath(skillPath) || skillPath == "." || strings.HasPrefix(skillPath, "../") {
					continue
				}
				key := strings.ToLower(name + "//" + skillPath)
				if _, exists := seen[key]; exists {
					continue
				}
				seen[key] = struct{}{}
				inspected++
				candidate, err := c.candidateMetadata(ctx, name, skillPath)
				if err == nil {
					candidates = append(candidates, candidate)
				}
				if len(candidates) >= limit*2 || inspected >= maxSearchCandidates {
					return candidates, nil
				}
			}
			if len(seenRepos) >= 12 {
				break
			}
		}
		if len(candidates) > 0 || len(seenRepos) >= 12 {
			break
		}
	}
	return candidates, nil
}

type repoMetadata struct {
	FullName      string `json:"full_name"`
	Stargazers    int    `json:"stargazers_count"`
	Forks         int    `json:"forks_count"`
	OpenIssues    int    `json:"open_issues_count"`
	PushedAt      string `json:"pushed_at"`
	DefaultBranch string `json:"default_branch"`
	Description   string `json:"description"`
	Language      string `json:"language"`
	Archived      bool   `json:"archived"`
	Private       bool   `json:"private"`
	License       *struct {
		SPDX string `json:"spdx_id"`
	} `json:"license"`
}

func (c *Catalog) candidateMetadata(ctx context.Context, repository, skillPath string) (Candidate, error) {
	gh := c.GHBinary
	if gh == "" {
		gh = "gh"
	}
	output, err := exec.CommandContext(ctx, gh, "api", "repos/"+repository).Output()
	if err != nil {
		return Candidate{}, err
	}
	var meta repoMetadata
	if err := json.Unmarshal(output, &meta); err != nil {
		return Candidate{}, err
	}
	if meta.Archived || meta.Private || meta.DefaultBranch == "" {
		return Candidate{}, errors.New("repository is archived, private, or has no default branch; only public repositories with verifiable provenance can be installed")
	}
	commitOutput, err := exec.CommandContext(ctx, gh, "api", "-X", "GET", "repos/"+repository+"/commits", "-F", "per_page=1").Output()
	if err != nil {
		return Candidate{}, err
	}
	var commits []struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(commitOutput, &commits); err != nil || len(commits) == 0 || !commitPattern.MatchString(commits[0].SHA) {
		return Candidate{}, errors.New("could not resolve immutable repository commit")
	}
	commitSHA := commits[0].SHA
	pushed, _ := time.Parse(time.RFC3339, meta.PushedAt)
	repoLicense := ""
	if meta.License != nil {
		repoLicense = meta.License.SPDX
	}
	endpoint := "repos/" + repository + "/contents/" + skillPath + "/SKILL.md"
	manifestOutput, err := exec.CommandContext(ctx, gh, "api", "-X", "GET", endpoint, "-f", "ref="+strings.ToLower(commitSHA)).Output()
	if err != nil {
		return Candidate{}, fmt.Errorf("read pinned SKILL.md metadata: %w", err)
	}
	var contentResponse struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		Size     int    `json:"size"`
	}
	if err := json.Unmarshal(manifestOutput, &contentResponse); err != nil {
		return Candidate{}, err
	}
	if contentResponse.Encoding != "base64" || contentResponse.Size <= 0 || contentResponse.Size > 256*1024 {
		return Candidate{}, errors.New("skill manifest is not base64 content within the 256 KiB limit")
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(contentResponse.Content, "\n", ""))
	if err != nil || len(decoded) != contentResponse.Size {
		return Candidate{}, errors.New("could not decode exact pinned SKILL.md contents")
	}
	if !utf8.Valid(decoded) {
		return Candidate{}, errors.New("candidate SKILL.md is not valid UTF-8")
	}
	frontmatter, err := adkskill.Parse(bufio.NewReader(bytes.NewReader(decoded)))
	if err != nil || frontmatter == nil || strings.TrimSpace(frontmatter.Name) == "" || strings.TrimSpace(frontmatter.Description) == "" {
		return Candidate{}, errors.New("candidate SKILL.md has missing or invalid Agent Skills metadata")
	}
	license := strings.TrimSpace(frontmatter.License)
	if license == "" {
		license = repoLicense
	}
	preview := strings.TrimSpace(string(decoded))
	if len(preview) > 1800 {
		preview = preview[:1800] + "\n[skill preview truncated; full pinned content is downloaded only after selection]"
	}
	candidate := Candidate{Repository: repository, SkillPath: skillPath, CommitSHA: strings.ToLower(commitSHA), Stars: meta.Stargazers, Forks: meta.Forks, OpenIssues: meta.OpenIssues, PushedAt: pushed, License: license, RepositoryLicense: repoLicense, Compatibility: frontmatter.Compatibility, Language: meta.Language, Description: frontmatter.Description, SkillPreview: preview, RepositoryDescription: meta.Description}
	candidate.Score, candidate.ScoreNotes = c.score(meta, frontmatter)
	return candidate, nil
}

func (c *Catalog) score(meta repoMetadata, frontmatter *adkskill.Frontmatter) (float64, []string) {
	now := time.Now().UTC()
	if c.Now != nil {
		now = c.Now().UTC()
	}
	score, notes := 0.0, []string{}
	popularity := math.Min(30, math.Log1p(float64(meta.Stargazers))*3.2) + math.Min(10, math.Log1p(float64(meta.Forks))*2.0)
	score += popularity
	notes = append(notes, fmt.Sprintf("popularity %.1f/40 from %d stars and %d forks", popularity, meta.Stargazers, meta.Forks))
	pushed, _ := time.Parse(time.RFC3339, meta.PushedAt)
	freshness := 0.0
	if !pushed.IsZero() {
		days := now.Sub(pushed).Hours() / 24
		switch {
		case days <= 30:
			freshness = 20
		case days <= 90:
			freshness = 16
		case days <= 180:
			freshness = 12
		case days <= 365:
			freshness = 7
		case days <= 730:
			freshness = 3
		}
	}
	score += freshness
	notes = append(notes, fmt.Sprintf("maintenance %.1f/20 based on last repository push", freshness))
	repositoryQuality := 0.0
	if meta.Description != "" {
		repositoryQuality += 5
	}
	if meta.Language != "" {
		repositoryQuality += 3
	}
	if meta.License != nil && meta.License.SPDX != "NOASSERTION" && meta.License.SPDX != "" {
		repositoryQuality += 7
	}
	if meta.OpenIssues == 0 {
		repositoryQuality += 3
	} else {
		repositoryQuality += math.Max(0, 3-math.Log1p(float64(meta.OpenIssues))*0.5)
	}
	score += repositoryQuality
	notes = append(notes, fmt.Sprintf("repository quality %.1f/18 from description, language, license and issue load", repositoryQuality))
	skillQuality := 0.0
	if frontmatter != nil {
		descriptionLength := len(strings.TrimSpace(frontmatter.Description))
		switch {
		case descriptionLength >= 80:
			skillQuality += 10
		case descriptionLength >= 30:
			skillQuality += 7
		case descriptionLength > 0:
			skillQuality += 3
		}
		if strings.TrimSpace(frontmatter.License) != "" {
			skillQuality += 5
		}
		if strings.TrimSpace(frontmatter.Compatibility) != "" {
			skillQuality += 4
		}
		if len(frontmatter.AllowedTools) > 0 && len(frontmatter.AllowedTools) <= 12 {
			skillQuality += 3
		}
	}
	score += skillQuality
	notes = append(notes, fmt.Sprintf("Agent Skill metadata quality %.1f/22 from description, skill license, compatibility and bounded tool declarations", skillQuality))
	return math.Round(score*10) / 10, notes
}

func (c *Catalog) Install(ctx context.Context, candidate Candidate) (InstallResult, error) {
	if c == nil || c.Root == "" {
		return InstallResult{}, errors.New("skill catalog is not configured")
	}
	if !repositoryNamePattern.MatchString(candidate.Repository) || !commitPattern.MatchString(candidate.CommitSHA) || !fs.ValidPath(candidate.SkillPath) || candidate.SkillPath == "." {
		return InstallResult{}, errors.New("repository, skill path or immutable commit is invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	gh := c.GHBinary
	if gh == "" {
		gh = "gh"
	}
	verify, err := exec.CommandContext(ctx, gh, "api", "repos/"+candidate.Repository+"/commits/"+candidate.CommitSHA).Output()
	if err != nil {
		return InstallResult{}, fmt.Errorf("verify GitHub commit: %w", err)
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(verify, &commit); err != nil || !strings.EqualFold(commit.SHA, candidate.CommitSHA) {
		return InstallResult{}, errors.New("GitHub did not confirm the requested immutable commit")
	}
	repositoryOutput, err := exec.CommandContext(ctx, gh, "api", "repos/"+candidate.Repository).Output()
	if err != nil {
		return InstallResult{}, fmt.Errorf("verify skill repository licensing: %w", err)
	}
	var repositoryInfo struct {
		Private  bool `json:"private"`
		Archived bool `json:"archived"`
		License  *struct {
			SPDX string `json:"spdx_id"`
		} `json:"license"`
	}
	if err := json.Unmarshal(repositoryOutput, &repositoryInfo); err != nil {
		return InstallResult{}, err
	}
	if repositoryInfo.Private || repositoryInfo.Archived {
		return InstallResult{}, errors.New("only public, non-archived repositories can supply installed skills")
	}
	repositoryLicense := ""
	if repositoryInfo.License != nil {
		repositoryLicense = strings.TrimSpace(repositoryInfo.License.SPDX)
	}
	git := c.GitBinary
	if git == "" {
		git = "git"
	}
	temp, err := os.MkdirTemp(c.Root, ".skill-checkout-")
	if err != nil {
		return InstallResult{}, err
	}
	defer os.RemoveAll(temp)
	clone := exec.CommandContext(ctx, git, "-c", "core.hooksPath=/dev/null", "clone", "--filter=blob:none", "--no-checkout", "--depth=1", "https://github.com/"+candidate.Repository+".git", temp)
	clone.Env = skillGitEnvironment(os.Environ(), temp)
	if output, err := clone.CombinedOutput(); err != nil {
		return InstallResult{}, fmt.Errorf("clone skill repository: %w: %s", err, strings.TrimSpace(string(output)))
	}
	fetch := exec.CommandContext(ctx, git, "-C", temp, "-c", "core.hooksPath=/dev/null", "fetch", "--depth=1", "origin", candidate.CommitSHA)
	fetch.Env = skillGitEnvironment(os.Environ(), temp)
	if output, err := fetch.CombinedOutput(); err != nil {
		return InstallResult{}, fmt.Errorf("fetch pinned skill commit: %w: %s", err, strings.TrimSpace(string(output)))
	}
	sparseInit := exec.CommandContext(ctx, git, "-C", temp, "-c", "core.hooksPath=/dev/null", "sparse-checkout", "init", "--cone")
	sparseInit.Env = skillGitEnvironment(os.Environ(), temp)
	if output, err := sparseInit.CombinedOutput(); err != nil {
		return InstallResult{}, fmt.Errorf("initialize bounded sparse checkout: %w: %s", err, strings.TrimSpace(string(output)))
	}
	sparseSet := exec.CommandContext(ctx, git, "-C", temp, "-c", "core.hooksPath=/dev/null", "sparse-checkout", "set", "--cone", candidate.SkillPath)
	sparseSet.Env = skillGitEnvironment(os.Environ(), temp)
	if output, err := sparseSet.CombinedOutput(); err != nil {
		return InstallResult{}, fmt.Errorf("select skill directory for sparse checkout: %w: %s", err, strings.TrimSpace(string(output)))
	}
	checkout := exec.CommandContext(ctx, git, "-C", temp, "-c", "core.hooksPath=/dev/null", "checkout", "--detach", candidate.CommitSHA)
	checkout.Env = skillGitEnvironment(os.Environ(), temp)
	if output, err := checkout.CombinedOutput(); err != nil {
		return InstallResult{}, fmt.Errorf("checkout pinned skill commit: %w: %s", err, strings.TrimSpace(string(output)))
	}
	source := filepath.Join(temp, filepath.FromSlash(candidate.SkillPath))
	if info, err := os.Stat(source); err != nil || !info.IsDir() {
		return InstallResult{}, errors.New("selected skill directory does not exist at the pinned commit")
	}
	if info, err := os.Lstat(filepath.Join(source, "SKILL.md")); err != nil || !info.Mode().IsRegular() {
		return InstallResult{}, errors.New("selected path must contain a regular SKILL.md file")
	}
	identity := sha256.Sum256([]byte(candidate.Repository + "\x00" + candidate.SkillPath + "\x00" + strings.ToLower(candidate.CommitSHA)))
	id := hex.EncodeToString(identity[:16])
	stageRoot, err := os.MkdirTemp(c.Root, ".stage-"+id+"-")
	if err != nil {
		return InstallResult{}, err
	}
	defer os.RemoveAll(stageRoot)
	frontmatterFile, err := os.Open(filepath.Join(source, "SKILL.md"))
	if err != nil {
		return InstallResult{}, errors.New("open selected skill frontmatter")
	}
	frontmatter, parseErr := adkskill.Parse(bufio.NewReader(frontmatterFile))
	closeErr := frontmatterFile.Close()
	if parseErr != nil || closeErr != nil || frontmatter == nil {
		return InstallResult{}, errors.New("skill does not contain valid Agent Skills frontmatter")
	}
	name := strings.TrimSpace(frontmatter.Name)
	if name == "" || len(name) > 64 || strings.ContainsAny(name, `/\\\x00`) || name == "." || name == ".." {
		return InstallResult{}, errors.New("skill frontmatter name is invalid")
	}
	license := strings.TrimSpace(frontmatter.License)
	if license == "" {
		license = repositoryLicense
	}
	if license == "" || strings.EqualFold(license, "NOASSERTION") {
		return InstallResult{}, errors.New("skill was not installed because neither its Agent Skills metadata nor its GitHub repository declares a verifiable SPDX license")
	}
	copyRoot := filepath.Join(stageRoot, name)
	files, bytes, hash, err := copySkillTree(source, copyRoot)
	if err != nil {
		return InstallResult{}, err
	}
	filesystem := adkskill.NewFileSystemSource(os.DirFS(stageRoot))
	frontmatters, err := filesystem.ListFrontmatters(ctx)
	if err != nil || len(frontmatters) != 1 || frontmatters[0].Name != name {
		return InstallResult{}, errors.New("skill directory and Agent Skills frontmatter name must match")
	}
	scan, err := Scan(copyRoot)
	if err != nil {
		return InstallResult{}, fmt.Errorf("scan downloaded skill: %w", err)
	}
	if scan.SecurityStatus != "passed" {
		return InstallResult{}, fmt.Errorf("skill rejected by static security scan: %s", strings.Join(scan.Findings, "; "))
	}
	installRoot := filepath.Join(c.Root, id)
	if err := os.MkdirAll(c.Root, 0o750); err != nil {
		return InstallResult{}, err
	}
	if _, statErr := os.Lstat(installRoot); errors.Is(statErr, os.ErrNotExist) {
		if renameErr := os.Rename(stageRoot, installRoot); renameErr != nil {
			// A concurrent request for the same pinned skill may have won the
			// atomic install race. Verify its bytes rather than trusting it.
			if _, retryStatErr := os.Lstat(installRoot); retryStatErr != nil {
				return InstallResult{}, fmt.Errorf("publish immutable skill package: %w", renameErr)
			}
		}
	} else if statErr != nil {
		return InstallResult{}, statErr
	}
	installedHash, err := hashSkillTree(filepath.Join(installRoot, name))
	if err != nil {
		return InstallResult{}, fmt.Errorf("verify existing immutable skill package: %w", err)
	}
	if installedHash != hash {
		return InstallResult{}, errors.New("installed skill directory does not match the discovered commit's content hash")
	}
	return InstallResult{ID: id, Name: name, Repository: candidate.Repository, SkillPath: candidate.SkillPath, CommitSHA: strings.ToLower(candidate.CommitSHA), License: license, ContentHash: hash, InstallPath: installRoot, Files: files, Bytes: bytes}, nil
}

func skillGitEnvironment(base []string, privateHome string) []string {
	filtered := make([]string, 0, len(base)+6)
	for _, entry := range base {
		if strings.HasPrefix(entry, "HOME=") || strings.HasPrefix(entry, "XDG_CONFIG_HOME=") || strings.HasPrefix(entry, "GIT_CONFIG_GLOBAL=") || strings.HasPrefix(entry, "GIT_CONFIG_NOSYSTEM=") || strings.HasPrefix(entry, "GIT_CONFIG_PARAMETERS=") || strings.HasPrefix(entry, "GIT_TERMINAL_PROMPT=") || strings.HasPrefix(entry, "GIT_LFS_SKIP_SMUDGE=") || strings.HasPrefix(entry, "GH_TOKEN=") || strings.HasPrefix(entry, "GITHUB_TOKEN=") || strings.HasPrefix(entry, "GIT_ASKPASS=") || strings.HasPrefix(entry, "SSH_ASKPASS=") || strings.HasPrefix(entry, "GIT_SSH=") || strings.HasPrefix(entry, "GIT_SSH_COMMAND=") || strings.HasPrefix(entry, "SSH_AUTH_SOCK=") {
			continue
		}
		filtered = append(filtered, entry)
	}
	return append(filtered, "HOME="+privateHome, "XDG_CONFIG_HOME="+privateHome, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1")
}

func writeSkillFileHash(digest hash.Hash, relativePath string, content []byte) {
	_, _ = fmt.Fprintf(digest, "%s\x00%d\x00", relativePath, len(content))
	_, _ = digest.Write(content)
}

func hashSkillTree(root string) (string, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("installed skill root is not a regular directory")
	}
	hash := sha256.New()
	files, total, directories := 0, int64(0), 0
	err = filepath.WalkDir(root, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, filePath)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		depth := len(strings.Split(filepath.ToSlash(rel), "/"))
		if depth > 16 {
			return errors.New("installed skill exceeds maximum directory depth")
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("installed skill contains symlink %q", rel)
		}
		if entry.IsDir() {
			directories++
			if directories > 256 {
				return errors.New("installed skill exceeds maximum directory count")
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("installed skill contains non-regular file %q", rel)
		}
		files++
		total += info.Size()
		if files > maxSkillFiles || total > maxSkillBytes {
			return errors.New("installed skill exceeds file-count or 8 MiB limit")
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		writeSkillFileHash(hash, filepath.ToSlash(rel), data)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func copySkillTree(source, destination string) (int, int64, string, error) {
	var files int
	var total int64
	var directories int
	hash := sha256.New()
	err := filepath.WalkDir(source, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, filePath)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(destination, 0o700)
		}
		if len(strings.Split(filepath.ToSlash(rel), "/")) > 16 {
			return errors.New("skill exceeds maximum directory depth")
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("skill contains symlink %q", rel)
		}
		if entry.IsDir() {
			directories++
			if directories > 256 {
				return errors.New("skill exceeds maximum directory count")
			}
			return os.MkdirAll(filepath.Join(destination, rel), 0o700)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("skill contains non-regular file %q", rel)
		}
		files++
		total += info.Size()
		if files > maxSkillFiles || total > maxSkillBytes {
			return errors.New("skill exceeds file-count or 8 MiB installation limit")
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		writeSkillFileHash(hash, filepath.ToSlash(rel), data)
		target := filepath.Join(destination, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		return 0, 0, "", err
	}
	return files, total, hex.EncodeToString(hash.Sum(nil)), nil
}
