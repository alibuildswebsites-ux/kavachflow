package platform

import (
	"errors"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"time"
)

const MaxFileClaimLifetime = 15 * time.Minute

var sha256DigestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// FileClaim is a short-lived lease over one normalized project-relative path.
// Claims are scoped to a task tree so sibling agents cannot edit overlapping
// paths at the same time. A claim does not grant host filesystem access.
type FileClaim struct {
	ID         string     `json:"id"`
	RootTaskID string     `json:"root_task_id"`
	TaskID     string     `json:"task_id"`
	AgentID    string     `json:"agent_id"`
	Path       string     `json:"path"`
	Status     string     `json:"status"`
	ExpiresAt  time.Time  `json:"expires_at"`
	CreatedAt  time.Time  `json:"created_at"`
	ReleasedAt *time.Time `json:"released_at,omitempty"`
}

// MergeProposal points at an immutable content-addressed artifact. Review and
// application are separate, audited transitions; a proposal never writes files
// merely because an agent created it.
type MergeProposal struct {
	ID            string     `json:"id"`
	RootTaskID    string     `json:"root_task_id"`
	TaskID        string     `json:"task_id"`
	AgentID       string     `json:"agent_id"`
	ClaimID       string     `json:"claim_id"`
	TargetPath    string     `json:"target_path"`
	ArtifactID    string     `json:"artifact_id"`
	ContentSHA256 string     `json:"content_sha256"`
	BaseSHA256    string     `json:"base_sha256,omitempty"`
	Status        string     `json:"status"`
	ReviewNote    string     `json:"review_note,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	ReviewedAt    *time.Time `json:"reviewed_at,omitempty"`
	AppliedAt     *time.Time `json:"applied_at,omitempty"`
}

// SandboxArtifact is the durable ownership record for one immutable object
// exported by a task's isolated sandbox. ArtifactID is a content address, not
// an authorization credential; API reads still require owner authentication.
type SandboxArtifact struct {
	ID         string    `json:"id"`
	TaskID     string    `json:"task_id"`
	AgentID    string    `json:"agent_id"`
	ArtifactID string    `json:"artifact_id"`
	Name       string    `json:"name"`
	SHA256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

// SandboxArtifactDeletion describes a durable deletion reservation. The
// content-addressed file is removed only when no other live inventory row or
// merge proposal references it.
type SandboxArtifactDeletion struct {
	Artifact       SandboxArtifact
	RemoveContent  bool
	AlreadyDeleted bool
}

type OrphanArtifactDeletion struct {
	ArtifactID string
	Size       int64
	Status     string
}

// NormalizeProjectPath permits a single canonical, relative POSIX file path.
// It rejects traversal, absolute paths, backslashes, control bytes, empty path
// components, and excessively long values before any filesystem operation.
func NormalizeProjectPath(value string) (string, error) {
	if value == "" || len(value) > 512 || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\\\x00") || !fs.ValidPath(value) || path.IsAbs(value) || value == "." || path.Clean(value) != value {
		return "", errors.New("project path must be a canonical relative POSIX path of at most 512 bytes")
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("project path contains a control character")
		}
	}
	return value, nil
}

func pathsOverlap(left, right string) bool {
	return left == right || strings.HasPrefix(left, right+"/") || strings.HasPrefix(right, left+"/")
}

func validOptionalSHA256(value string) bool {
	return value == "" || sha256DigestPattern.MatchString(value)
}
