package platform

import (
	"context"
	"errors"
	"regexp"
	"time"
)

var gitCommitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

type TaskWorktree struct {
	TaskID         string    `json:"task_id"`
	AgentID        string    `json:"agent_id"`
	Path           string    `json:"path"`
	RepositoryRoot string    `json:"repository_root"`
	BaseCommit     string    `json:"base_commit"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func validateTaskWorktree(item TaskWorktree, task Task, agent Agent) (TaskWorktree, error) {
	if item.TaskID == "" || item.TaskID != task.ID || item.AgentID == "" || item.AgentID != task.AgentID || agent.ID != item.AgentID || agent.Role != "worker" || task.Status != "running" {
		return TaskWorktree{}, errors.New("task worktree must belong to the assigned running worker")
	}
	if item.Path == "" || item.RepositoryRoot == "" || !gitCommitPattern.MatchString(item.BaseCommit) {
		return TaskWorktree{}, errors.New("task worktree path, repository root and base commit are required")
	}
	if item.Status != "" && item.Status != "active" {
		return TaskWorktree{}, errors.New("new task worktree status must be active")
	}
	now := time.Now().UTC()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	item.CreatedAt = item.CreatedAt.UTC()
	item.UpdatedAt = now
	item.Status = "active"
	return item, nil
}

func (s *Store) CreateTaskWorktreeWithAudit(ctx context.Context, item TaskWorktree, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[item.TaskID]
	if !ok {
		return ErrNotFound
	}
	agent, ok := s.agents[item.AgentID]
	if !ok {
		return ErrNotFound
	}
	prepared, err := validateTaskWorktree(item, task, agent)
	if err != nil {
		return err
	}
	if existing, ok := s.taskWorktrees[item.TaskID]; ok && existing.Status == "active" {
		return ErrConflict
	}
	if existing, ok := s.taskWorktrees[item.TaskID]; ok && existing.Status == "removed" {
		if existing.AgentID != prepared.AgentID || existing.Path != prepared.Path || existing.RepositoryRoot != prepared.RepositoryRoot || existing.BaseCommit != prepared.BaseCommit {
			return ErrConflict
		}
	}
	for _, existing := range s.taskWorktrees {
		if existing.Status == "active" && existing.Path == item.Path {
			return ErrConflict
		}
	}
	if existing, ok := s.taskWorktrees[item.TaskID]; ok && existing.Status == "removed" {
		existing.Status = "active"
		existing.UpdatedAt = prepared.UpdatedAt
		s.taskWorktrees[item.TaskID] = existing
	} else {
		s.taskWorktrees[item.TaskID] = prepared
	}
	event.TaskID, event.AgentID = item.TaskID, item.AgentID
	event.Action, event.Decision, event.Resource, event.Result = "task.worktree_created", "allow", item.Path, item.BaseCommit
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) GetTaskWorktree(ctx context.Context, taskID string) (TaskWorktree, bool, error) {
	if err := ctx.Err(); err != nil {
		return TaskWorktree{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	item, ok := s.taskWorktrees[taskID]
	if !ok || item.Status != "active" {
		return TaskWorktree{}, false, nil
	}
	return item, true, nil
}

func (s *Store) MarkTaskWorktreeRemovedWithAudit(ctx context.Context, taskID, agentID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.taskWorktrees[taskID]
	if !ok {
		return ErrNotFound
	}
	if item.AgentID != agentID || item.Status != "active" {
		return ErrConflict
	}
	item.Status = "removed"
	item.UpdatedAt = time.Now().UTC()
	s.taskWorktrees[taskID] = item
	event.TaskID, event.AgentID = taskID, agentID
	event.Action, event.Decision, event.Resource, event.Result = "task.worktree_removed", "allow", item.Path, "removed"
	appendAuditLocked(s, event)
	return nil
}
