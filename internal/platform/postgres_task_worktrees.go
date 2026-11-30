package platform

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (s *PostgresStore) CreateTaskWorktreeWithAudit(ctx context.Context, item TaskWorktree, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	var task Task
	if err := tx.QueryRow(ctx, `select id,coalesce(agent_id,''),status from tasks where id=$1 for update`, item.TaskID).Scan(&task.ID, &task.AgentID, &task.Status); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	var agent Agent
	if err := tx.QueryRow(ctx, `select id,role,status from agents where id=$1`, item.AgentID).Scan(&agent.ID, &agent.Role, &agent.Status); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	prepared, err := validateTaskWorktree(item, task, agent)
	if err != nil {
		return err
	}
	var status string
	err = tx.QueryRow(ctx, `select status from task_worktrees where task_id=$1 for update`, item.TaskID).Scan(&status)
	if err == nil && status == "active" {
		s.record(ErrConflict)
		return ErrConflict
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.record(err)
		return err
	}
	if status == "removed" {
		var existing TaskWorktree
		if err := tx.QueryRow(ctx, `select task_id,agent_id,path,repository_root,base_commit,status,created_at,updated_at from task_worktrees where task_id=$1`, prepared.TaskID).Scan(&existing.TaskID, &existing.AgentID, &existing.Path, &existing.RepositoryRoot, &existing.BaseCommit, &existing.Status, &existing.CreatedAt, &existing.UpdatedAt); err != nil {
			s.record(err)
			return err
		}
		if existing.AgentID != prepared.AgentID || existing.Path != prepared.Path || existing.RepositoryRoot != prepared.RepositoryRoot || existing.BaseCommit != prepared.BaseCommit {
			s.record(ErrConflict)
			return ErrConflict
		}
		_, err = tx.Exec(ctx, `update task_worktrees set status='active',updated_at=now() where task_id=$1`, prepared.TaskID)
	} else {
		_, err = tx.Exec(ctx, `insert into task_worktrees(task_id,agent_id,path,repository_root,base_commit,status,created_at,updated_at) values($1,$2,$3,$4,$5,'active',$6,$6)`, prepared.TaskID, prepared.AgentID, prepared.Path, prepared.RepositoryRoot, prepared.BaseCommit, prepared.CreatedAt)
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			s.record(ErrConflict)
			return ErrConflict
		}
		s.record(err)
		return err
	}
	event.TaskID, event.AgentID = prepared.TaskID, prepared.AgentID
	event.Action, event.Decision, event.Resource, event.Result = "task.worktree_created", "allow", prepared.Path, prepared.BaseCommit
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}

func (s *PostgresStore) GetTaskWorktree(ctx context.Context, taskID string) (TaskWorktree, bool, error) {
	if err := ctx.Err(); err != nil {
		return TaskWorktree{}, false, err
	}
	var item TaskWorktree
	err := s.pool.QueryRow(ctx, `select task_id,agent_id,path,repository_root,base_commit,status,created_at,updated_at from task_worktrees where task_id=$1 and status='active'`, taskID).Scan(&item.TaskID, &item.AgentID, &item.Path, &item.RepositoryRoot, &item.BaseCommit, &item.Status, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		s.record(nil)
		return TaskWorktree{}, false, nil
	}
	if err != nil {
		s.record(err)
		return TaskWorktree{}, false, err
	}
	s.record(nil)
	return item, true, nil
}

func (s *PostgresStore) MarkTaskWorktreeRemovedWithAudit(ctx context.Context, taskID, agentID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	var path string
	err = tx.QueryRow(ctx, `select path from task_worktrees where task_id=$1 and agent_id=$2 and status='active' for update`, taskID, agentID).Scan(&path)
	if errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	}
	if err != nil {
		s.record(err)
		return err
	}
	if _, err := tx.Exec(ctx, `update task_worktrees set status='removed',updated_at=$2 where task_id=$1`, taskID, time.Now().UTC()); err != nil {
		s.record(err)
		return err
	}
	event.TaskID, event.AgentID = taskID, agentID
	event.Action, event.Decision, event.Resource, event.Result = "task.worktree_removed", "allow", path, "removed"
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return err
	}
	s.record(nil)
	return nil
}
