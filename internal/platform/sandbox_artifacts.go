package platform

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
)

const MaxSandboxArtifactRegistration = 1000

func validateSandboxArtifact(artifact SandboxArtifact, task Task) (SandboxArtifact, error) {
	assignedAgent := task.AgentID
	if assignedAgent == "" {
		assignedAgent = "parent-orchestrator"
	}
	if artifact.ID == "" || len(artifact.ID) > 128 || artifact.TaskID != task.ID || artifact.AgentID == "" || assignedAgent != artifact.AgentID || task.Status != "running" {
		return SandboxArtifact{}, errors.New("sandbox artifact must belong to the assigned running task")
	}
	if !sha256DigestPattern.MatchString(artifact.SHA256) || artifact.ArtifactID != "sha256:"+artifact.SHA256 {
		return SandboxArtifact{}, errors.New("sandbox artifact must have a matching SHA-256 content address")
	}
	if _, err := NormalizeProjectPath(artifact.Name); err != nil {
		return SandboxArtifact{}, errors.New("sandbox artifact name is not a safe relative path")
	}
	if artifact.Size < 0 || artifact.Size > 1<<30 {
		return SandboxArtifact{}, errors.New("sandbox artifact size is outside the supported range")
	}
	if artifact.Status != "" && artifact.Status != "active" {
		return SandboxArtifact{}, errors.New("new sandbox artifact status must be active")
	}
	now := time.Now().UTC()
	if artifact.CreatedAt.IsZero() {
		artifact.CreatedAt = now
	}
	if artifact.CreatedAt.After(now.Add(time.Minute)) {
		return SandboxArtifact{}, errors.New("sandbox artifact timestamp is in the future")
	}
	artifact.CreatedAt = artifact.CreatedAt.UTC()
	artifact.Status = "active"
	return artifact, nil
}

// RegisterSandboxArtifactsWithAudit atomically records the task ownership of
// exported immutable objects and the corresponding append-only audit event.
// It independently checks task assignment/state; caller lease checks are not
// treated as the repository authorization boundary.
func (s *Store) RegisterSandboxArtifactsWithAudit(ctx context.Context, artifacts []SandboxArtifact, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(artifacts) == 0 || len(artifacts) > MaxSandboxArtifactRegistration {
		return errors.New("sandbox artifact registration count is outside the allowed range")
	}
	taskID, agentID := artifacts[0].TaskID, artifacts[0].AgentID
	if event.Actor != "" && event.Actor != agentID {
		return errors.New("sandbox artifact audit actor must match the assigned agent")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, exists := s.tasks[taskID]
	if !exists {
		return ErrNotFound
	}
	prepared := make([]SandboxArtifact, len(artifacts))
	seen := make(map[string]struct{}, len(artifacts))
	for i, artifact := range artifacts {
		if artifact.TaskID != taskID || artifact.AgentID != agentID {
			return errors.New("one artifact registration cannot span tasks or agents")
		}
		var err error
		prepared[i], err = validateSandboxArtifact(artifact, task)
		if err != nil {
			return err
		}
		if _, duplicate := seen[artifact.ID]; duplicate {
			return errors.New("sandbox artifact registration contains duplicate IDs")
		}
		seen[artifact.ID] = struct{}{}
		if _, exists := s.sandboxArtifacts[artifact.ID]; exists {
			return ErrConflict
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, artifact := range prepared {
		s.sandboxArtifacts[artifact.ID] = artifact
	}
	if event.Actor == "" {
		event.Actor = agentID
	}
	event.TaskID, event.AgentID = taskID, agentID
	event.Action, event.Decision = "sandbox.artifacts_registered", "allow"
	event.Resource = taskID
	event.Result = "count=" + strconv.Itoa(len(prepared))
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) ListSandboxArtifacts(ctx context.Context, before time.Time, beforeID string, limit int) ([]SandboxArtifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 101 || before.IsZero() != (beforeID == "") || strings.TrimSpace(beforeID) != beforeID {
		return nil, errors.New("sandbox artifact cursor or page size is invalid")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]SandboxArtifact, 0, len(s.sandboxArtifacts))
	for _, artifact := range s.sandboxArtifacts {
		if artifact.Status != "active" && artifact.Status != "deleting" {
			continue
		}
		if !before.IsZero() && (artifact.CreatedAt.After(before) || artifact.CreatedAt.Equal(before) && artifact.ID >= beforeID) {
			continue
		}
		items = append(items, artifact)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID > items[j].ID
		}
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

func (s *Store) GetSandboxArtifact(ctx context.Context, id string) (SandboxArtifact, bool, error) {
	if err := ctx.Err(); err != nil {
		return SandboxArtifact{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	artifact, exists := s.sandboxArtifacts[id]
	if !exists || artifact.Status != "active" {
		return SandboxArtifact{}, false, nil
	}
	return artifact, true, nil
}

func (s *Store) BeginOrphanArtifactDeletionWithAudit(ctx context.Context, artifactID string, size int64, event AuditEvent) (OrphanArtifactDeletion, bool, error) {
	if err := ctx.Err(); err != nil {
		return OrphanArtifactDeletion{}, false, err
	}
	if !strings.HasPrefix(artifactID, "sha256:") || !sha256DigestPattern.MatchString(strings.TrimPrefix(artifactID, "sha256:")) || size < 0 || size > 1<<30 || (event.Actor != "owner" && event.Actor != "system") {
		return OrphanArtifactDeletion{}, false, errors.New("orphan artifact deletion requires a valid digest, size and owner/system actor")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return OrphanArtifactDeletion{}, false, err
	}
	referenced := false
	for _, artifact := range s.sandboxArtifacts {
		if artifact.ArtifactID == artifactID && (artifact.Status == "active" || artifact.Status == "deleting") {
			referenced = true
			break
		}
	}
	if !referenced {
		for _, proposal := range s.mergeProposals {
			if proposal.ArtifactID == artifactID {
				referenced = true
				break
			}
		}
	}
	existing, exists := s.orphanArtifactDeletions[artifactID]
	if referenced {
		if exists && existing.Status == "deleting" {
			existing.Status = "preserved"
			s.orphanArtifactDeletions[artifactID] = existing
			event.Action, event.Decision, event.Resource, event.Result = "sandbox.orphan_artifact.preserved", "allow", artifactID, "referenced content retained"
			appendAuditLocked(s, event)
			return existing, false, nil
		}
		return OrphanArtifactDeletion{}, false, nil
	}
	if exists {
		if existing.Status == "preserved" {
			return existing, false, nil
		}
		if existing.Status == "deleted" {
			if existing.Size != size {
				return OrphanArtifactDeletion{}, false, ErrConflict
			}
			existing.Status = "deleting"
			s.orphanArtifactDeletions[artifactID] = existing
			event.Action, event.Decision, event.Resource, event.Result = "sandbox.orphan_artifact.deletion_started", "allow", artifactID, "size="+strconv.FormatInt(size, 10)
			appendAuditLocked(s, event)
			return existing, true, nil
		}
		if existing.Size != size {
			return OrphanArtifactDeletion{}, false, ErrConflict
		}
		return existing, true, nil
	}
	deletion := OrphanArtifactDeletion{ArtifactID: artifactID, Size: size, Status: "deleting"}
	s.orphanArtifactDeletions[artifactID] = deletion
	event.Action, event.Decision, event.Resource, event.Result = "sandbox.orphan_artifact.deletion_started", "allow", artifactID, "size="+strconv.FormatInt(size, 10)
	appendAuditLocked(s, event)
	return deletion, true, nil
}

func (s *Store) ListPendingOrphanArtifactDeletions(ctx context.Context, limit int) ([]OrphanArtifactDeletion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 5000 {
		return nil, errors.New("orphan artifact deletion batch must be between 1 and 5000")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]OrphanArtifactDeletion, 0)
	for _, item := range s.orphanArtifactDeletions {
		if item.Status == "deleting" {
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ArtifactID < items[j].ArtifactID })
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

func (s *Store) CompleteOrphanArtifactDeletionWithAudit(ctx context.Context, artifactID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Actor != "owner" && event.Actor != "system" {
		return errors.New("orphan artifact deletion requires owner or system actor")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item, exists := s.orphanArtifactDeletions[artifactID]
	if !exists {
		return ErrNotFound
	}
	if item.Status == "deleted" {
		return nil
	}
	if item.Status != "deleting" {
		return ErrConflict
	}
	item.Status = "deleted"
	s.orphanArtifactDeletions[artifactID] = item
	event.Action, event.Decision, event.Resource, event.Result = "sandbox.orphan_artifact.deleted", "allow", artifactID, "size="+strconv.FormatInt(item.Size, 10)
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) ListExpiredSandboxArtifacts(ctx context.Context, cutoff time.Time, limit int) ([]SandboxArtifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cutoff.IsZero() || cutoff.After(time.Now().UTC()) || limit < 1 || limit > 5000 {
		return nil, errors.New("sandbox artifact retention cutoff or batch is invalid")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]SandboxArtifact, 0)
	for _, artifact := range s.sandboxArtifacts {
		if (artifact.Status == "active" || artifact.Status == "deleting") && !artifact.CreatedAt.After(cutoff) && s.sandboxArtifactContentUnreferencedLocked(artifact.ID, artifact.ArtifactID) {
			items = append(items, artifact)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

func (s *Store) BeginSandboxArtifactDeletionWithAudit(ctx context.Context, id string, event AuditEvent) (SandboxArtifactDeletion, error) {
	if err := ctx.Err(); err != nil {
		return SandboxArtifactDeletion{}, err
	}
	if event.Actor != "owner" && event.Actor != "system" {
		return SandboxArtifactDeletion{}, errors.New("sandbox artifact deletion requires owner or system actor")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	artifact, exists := s.sandboxArtifacts[id]
	if !exists {
		return SandboxArtifactDeletion{}, ErrNotFound
	}
	if artifact.Status == "deleted" {
		return SandboxArtifactDeletion{Artifact: artifact, AlreadyDeleted: true, RemoveContent: s.sandboxArtifactContentUnreferencedLocked(id, artifact.ArtifactID)}, nil
	}
	if artifact.Status != "active" && artifact.Status != "deleting" {
		return SandboxArtifactDeletion{}, ErrConflict
	}
	for _, proposal := range s.mergeProposals {
		if proposal.ArtifactID == artifact.ArtifactID {
			return SandboxArtifactDeletion{}, ErrConflict
		}
	}
	removeContent := s.sandboxArtifactContentUnreferencedLocked(id, artifact.ArtifactID)
	if artifact.Status == "active" {
		artifact.Status = "deleting"
		s.sandboxArtifacts[id] = artifact
		event.TaskID, event.AgentID = artifact.TaskID, artifact.AgentID
		event.Action, event.Decision = "sandbox.artifact.deletion_started", "allow"
		event.Resource, event.Result = artifact.Name, "artifact="+artifact.ID
		appendAuditLocked(s, event)
	}
	return SandboxArtifactDeletion{Artifact: artifact, RemoveContent: removeContent}, nil
}

func (s *Store) sandboxArtifactContentUnreferencedLocked(exceptID, artifactID string) bool {
	for id, artifact := range s.sandboxArtifacts {
		if id != exceptID && artifact.ArtifactID == artifactID && (artifact.Status == "active" || artifact.Status == "deleting") {
			return false
		}
	}
	for _, proposal := range s.mergeProposals {
		if proposal.ArtifactID == artifactID {
			return false
		}
	}
	return true
}

func (s *Store) CompleteSandboxArtifactDeletionWithAudit(ctx context.Context, id string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Actor != "owner" && event.Actor != "system" {
		return errors.New("sandbox artifact deletion completion requires owner or system actor")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	artifact, exists := s.sandboxArtifacts[id]
	if !exists {
		return ErrNotFound
	}
	if artifact.Status == "deleted" {
		return nil
	}
	if artifact.Status != "deleting" {
		return ErrConflict
	}
	artifact.Status = "deleted"
	s.sandboxArtifacts[id] = artifact
	event.TaskID, event.AgentID = artifact.TaskID, artifact.AgentID
	event.Action, event.Decision = "sandbox.artifact.deleted", "allow"
	event.Resource, event.Result = artifact.Name, "artifact="+artifact.ID
	appendAuditLocked(s, event)
	return nil
}
