package platform

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
)

const maxEvidenceRetentionBatch = 5000

func validateEvidenceRetentionRequest(ctx context.Context, cutoff time.Time, limit int, event evidence.AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if cutoff.IsZero() || cutoff.After(time.Now().UTC()) {
		return errors.New("evidence retention cutoff must be a non-future timestamp")
	}
	if limit < 1 || limit > maxEvidenceRetentionBatch {
		return errors.New("evidence retention batch must be between 1 and 5000")
	}
	if event.Actor == "" || event.Action == "" || event.Decision == "" {
		return errors.New("evidence retention audit actor, action, and decision are required")
	}
	return nil
}

func evidenceRetentionResult(cutoff time.Time) string {
	return "retention_cutoff=" + cutoff.UTC().Format(time.RFC3339Nano)
}

// PruneEvidenceSourcesBefore removes a deterministic, bounded batch from the
// local development store. Each removed record and its audit event are appended
// under the same lock, so local readers never observe a partial operation.
func (s *Store) PruneEvidenceSourcesBefore(ctx context.Context, cutoff time.Time, limit int, event evidence.AuditEvent) (int, error) {
	if err := validateEvidenceRetentionRequest(ctx, cutoff, limit, event); err != nil {
		return 0, err
	}
	cutoff = cutoff.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	candidates := make([]evidence.Source, 0)
	for _, source := range s.evidence {
		if source.RetrievedAt.Before(cutoff) {
			candidates = append(candidates, source)
		}
	}
	sortEvidenceByAge(candidates)
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	result := evidenceRetentionResult(cutoff)
	for _, source := range candidates {
		delete(s.evidence, source.ID)
		appendAuditLocked(s, AuditEvent{
			Actor: event.Actor, Action: event.Action, Resource: source.ID,
			Decision: event.Decision, Result: result,
		})
	}
	return len(candidates), nil
}

// PruneEvidenceSourcesBefore deletes at most limit expired rows and inserts one
// audit event per deleted source in the same PostgreSQL transaction. Row locks
// with SKIP LOCKED let multiple application instances safely share this job.
func (s *PostgresStore) PruneEvidenceSourcesBefore(ctx context.Context, cutoff time.Time, limit int, event evidence.AuditEvent) (int, error) {
	if err := validateEvidenceRetentionRequest(ctx, cutoff, limit, event); err != nil {
		return 0, err
	}
	cutoff = cutoff.UTC()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return 0, err
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rollbackErr := tx.Rollback(rollbackCtx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			s.record(rollbackErr)
		}
	}()

	rows, err := tx.Query(ctx, `
		delete from evidence_sources
		where id in (
			select id
			from evidence_sources
			where retrieved_at < $1
			order by retrieved_at asc, id asc
			limit $2
			for update skip locked
		)
		returning id`, cutoff, limit)
	if err != nil {
		s.record(err)
		return 0, err
	}
	deletedIDs := make([]string, 0, limit)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			s.record(err)
			return 0, err
		}
		deletedIDs = append(deletedIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		s.record(err)
		return 0, err
	}
	rows.Close()

	result := evidenceRetentionResult(cutoff)
	for _, id := range deletedIDs {
		_, err := tx.Exec(ctx, `
			insert into audit_events(id,actor,action,resource,decision,result,created_at)
			values($1,$2,$3,$4,$5,$6,$7)`,
			newID(), event.Actor, event.Action, id, event.Decision, result, time.Now().UTC())
		if err != nil {
			s.record(err)
			return 0, err
		}
	}
	if err := ctx.Err(); err != nil {
		s.record(err)
		return 0, err
	}
	err = tx.Commit(ctx)
	s.record(err)
	if err != nil {
		return 0, err
	}
	return len(deletedIDs), nil
}

func sortEvidenceByAge(sources []evidence.Source) {
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].RetrievedAt.Equal(sources[j].RetrievedAt) {
			return sources[i].ID < sources[j].ID
		}
		return sources[i].RetrievedAt.Before(sources[j].RetrievedAt)
	})
}

var (
	_ evidence.RetentionSourceRepository = (*Store)(nil)
	_ evidence.RetentionSourceRepository = (*PostgresStore)(nil)
)
