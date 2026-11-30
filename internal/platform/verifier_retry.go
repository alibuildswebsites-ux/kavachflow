package platform

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	MaxVerifierRetryRequests = 3
	VerifierRetryStaleAfter  = 3 * time.Minute
)

func (s *Store) GetTaskOutput(ctx context.Context, taskID string) (MemoryRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return MemoryRecord{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.tasks[taskID]; !ok {
		return MemoryRecord{}, false, ErrNotFound
	}
	var latest MemoryRecord
	found := false
	for _, record := range s.memory {
		if record.SourceTask != taskID || record.Scope != "task-private" || record.Category != "agent-output" || record.Status != "active" {
			continue
		}
		if !found || record.UpdatedAt.After(latest.UpdatedAt) || record.UpdatedAt.Equal(latest.UpdatedAt) && record.ID > latest.ID {
			latest, found = record, true
		}
	}
	return latest, found, nil
}

func (s *Store) QueueVerifierRetry(ctx context.Context, taskID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Actor != "owner" {
		return errors.New("verifier retry requires owner authorization")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[taskID]
	if !ok {
		return ErrNotFound
	}
	if task.Status != "awaiting_verification" && !(task.Status == "verifier_running" && task.UpdatedAt.Before(time.Now().UTC().Add(-VerifierRetryStaleAfter))) {
		return ErrConflict
	}
	if _, found := latestTaskOutputLocked(s.memory, taskID); !found {
		return errors.New("task has no persisted output to verify")
	}
	count := 0
	for _, prior := range s.audit {
		if prior.TaskID == taskID && prior.Action == "task.verifier_retry_queued" {
			count++
		}
	}
	if count >= MaxVerifierRetryRequests {
		return errors.New("verifier retry request limit reached")
	}
	task.Status, task.UpdatedAt = "verifier_queued", time.Now().UTC()
	s.tasks[taskID] = task
	now, id := time.Now().UTC(), newID()
	s.outbox[id] = OutboxEvent{ID: id, Type: "task.verify", TaskID: taskID, Payload: map[string]any{"task_id": taskID}, CreatedAt: now}
	event.TaskID, event.Action, event.Decision, event.Resource, event.Result = taskID, "task.verifier_retry_queued", "allow", taskID, id
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) ClaimVerifierRetry(ctx context.Context, taskID string, staleBefore time.Time) bool {
	if ctx.Err() != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[taskID]
	if !ok || task.Status != "verifier_queued" && !(task.Status == "verifier_running" && task.UpdatedAt.Before(staleBefore)) {
		return false
	}
	task.Status, task.UpdatedAt = "verifier_running", time.Now().UTC()
	s.tasks[taskID] = task
	return true
}

func (s *Store) CompleteVerifierRetry(ctx context.Context, taskID string, record MemoryRecord, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if record.ID == "" || record.SourceTask != taskID || record.Scope != "task-private" || record.Category != "agent-output" {
		return errors.New("invalid verifier retry output")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[taskID]
	if !ok {
		return ErrNotFound
	}
	if task.Status != "verifier_running" {
		return ErrConflict
	}
	if _, exists := s.memory[record.ID]; exists {
		return ErrConflict
	}
	now := time.Now().UTC()
	record.CreatedAt, record.UpdatedAt = now, now
	s.memory[record.ID] = record
	task.Status, task.UpdatedAt = "awaiting_verification", now
	s.tasks[taskID] = task
	event.TaskID, event.Action, event.Decision, event.Resource = taskID, "task.verifier_retry_completed", "allow", record.ID
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) AbortVerifierRetry(ctx context.Context, taskID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[taskID]
	if !ok {
		return ErrNotFound
	}
	if task.Status != "verifier_running" {
		return ErrConflict
	}
	task.Status, task.UpdatedAt = "awaiting_verification", time.Now().UTC()
	s.tasks[taskID] = task
	event.TaskID, event.Action, event.Decision = taskID, "task.verifier_retry_failed", "deny"
	appendAuditLocked(s, event)
	return nil
}

func latestTaskOutputLocked(memory map[string]MemoryRecord, taskID string) (MemoryRecord, bool) {
	var latest MemoryRecord
	found := false
	for _, record := range memory {
		if record.SourceTask != taskID || record.Scope != "task-private" || record.Category != "agent-output" || record.Status != "active" {
			continue
		}
		if !found || record.UpdatedAt.After(latest.UpdatedAt) || record.UpdatedAt.Equal(latest.UpdatedAt) && record.ID > latest.ID {
			latest, found = record, true
		}
	}
	return latest, found
}

func (s *PostgresStore) GetTaskOutput(ctx context.Context, taskID string) (MemoryRecord, bool, error) {
	var record MemoryRecord
	err := s.pool.QueryRow(ctx, `select id,scope,category,content,creator,coalesce(source_task,''),confidence,version,coalesce(provenance,''),status,created_at,updated_at from memory_records where source_task=$1 and scope='task-private' and category='agent-output' and status='active' order by updated_at desc,id desc limit 1`, taskID).Scan(&record.ID, &record.Scope, &record.Category, &record.Content, &record.Creator, &record.SourceTask, &record.Confidence, &record.Version, &record.Provenance, &record.Status, &record.CreatedAt, &record.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if lookupErr := s.pool.QueryRow(ctx, `select exists(select 1 from tasks where id=$1)`, taskID).Scan(&exists); lookupErr != nil {
			s.record(lookupErr)
			return MemoryRecord{}, false, lookupErr
		}
		if !exists {
			return MemoryRecord{}, false, ErrNotFound
		}
		return MemoryRecord{}, false, nil
	}
	if err != nil {
		s.record(err)
		return MemoryRecord{}, false, err
	}
	s.record(nil)
	return record, true, nil
}

func (s *PostgresStore) QueueVerifierRetry(ctx context.Context, taskID string, event AuditEvent) error {
	if event.Actor != "owner" {
		return errors.New("verifier retry requires owner authorization")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	var status string
	var updatedAt time.Time
	if err := tx.QueryRow(ctx, `select status,updated_at from tasks where id=$1 for update`, taskID).Scan(&status, &updatedAt); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	if status != "awaiting_verification" && !(status == "verifier_running" && updatedAt.Before(time.Now().UTC().Add(-VerifierRetryStaleAfter))) {
		return ErrConflict
	}
	var hasOutput bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from memory_records where source_task=$1 and scope='task-private' and category='agent-output' and status='active')`, taskID).Scan(&hasOutput); err != nil {
		s.record(err)
		return err
	}
	if !hasOutput {
		return errors.New("task has no persisted output to verify")
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from audit_events where task_id=$1 and action='task.verifier_retry_queued'`, taskID).Scan(&count); err != nil {
		s.record(err)
		return err
	}
	if count >= MaxVerifierRetryRequests {
		return errors.New("verifier retry request limit reached")
	}
	if _, err := tx.Exec(ctx, `update tasks set status='verifier_queued',updated_at=now() where id=$1`, taskID); err != nil {
		s.record(err)
		return err
	}
	id, now := newID(), time.Now().UTC()
	payload, _ := json.Marshal(map[string]string{"task_id": taskID})
	if _, err := tx.Exec(ctx, `insert into task_outbox(id,event_type,task_id,payload,created_at) values($1,'task.verify',$2,$3,$4)`, id, taskID, payload, now); err != nil {
		s.record(err)
		return err
	}
	event.TaskID, event.Action, event.Decision, event.Resource, event.Result = taskID, "task.verifier_retry_queued", "allow", taskID, id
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

func (s *PostgresStore) ClaimVerifierRetry(ctx context.Context, taskID string, staleBefore time.Time) bool {
	result, err := s.pool.Exec(ctx, `update tasks set status='verifier_running',updated_at=now() where id=$1 and (status='verifier_queued' or (status='verifier_running' and updated_at<$2))`, taskID, staleBefore)
	s.record(err)
	return err == nil && result.RowsAffected() == 1
}

func (s *PostgresStore) CompleteVerifierRetry(ctx context.Context, taskID string, record MemoryRecord, event AuditEvent) error {
	if record.ID == "" || record.SourceTask != taskID || record.Scope != "task-private" || record.Category != "agent-output" {
		return errors.New("invalid verifier retry output")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	result, err := tx.Exec(ctx, `update tasks set status='awaiting_verification',updated_at=now() where id=$1 and status='verifier_running'`, taskID)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrConflict
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now().UTC()
	}
	record.UpdatedAt = time.Now().UTC()
	if _, err := tx.Exec(ctx, `insert into memory_records(id,scope,category,content,creator,source_task,confidence,version,provenance,status,created_at,updated_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, record.ID, record.Scope, record.Category, record.Content, record.Creator, record.SourceTask, record.Confidence, record.Version, record.Provenance, record.Status, record.CreatedAt, record.UpdatedAt); err != nil {
		s.record(err)
		return err
	}
	event.TaskID, event.Action, event.Decision, event.Resource = taskID, "task.verifier_retry_completed", "allow", record.ID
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

func (s *PostgresStore) AbortVerifierRetry(ctx context.Context, taskID string, event AuditEvent) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	result, err := tx.Exec(ctx, `update tasks set status='awaiting_verification',updated_at=now() where id=$1 and status='verifier_running'`, taskID)
	if err != nil {
		s.record(err)
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrConflict
	}
	event.TaskID, event.Action, event.Decision = taskID, "task.verifier_retry_failed", "deny"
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
