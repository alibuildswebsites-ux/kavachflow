package platform

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (s *PostgresStore) RegisterSandboxArtifactsWithAudit(ctx context.Context, artifacts []SandboxArtifact, event AuditEvent) error {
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
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	var task Task
	if err := tx.QueryRow(ctx, `select id,coalesce(agent_id,''),status from tasks where id=$1 for update`, taskID).Scan(&task.ID, &task.AgentID, &task.Status); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	prepared := make([]SandboxArtifact, len(artifacts))
	seen := make(map[string]struct{}, len(artifacts))
	for i, artifact := range artifacts {
		if artifact.TaskID != taskID || artifact.AgentID != agentID {
			return errors.New("one artifact registration cannot span tasks or agents")
		}
		prepared[i], err = validateSandboxArtifact(artifact, task)
		if err != nil {
			return err
		}
		if _, duplicate := seen[artifact.ID]; duplicate {
			return errors.New("sandbox artifact registration contains duplicate IDs")
		}
		seen[artifact.ID] = struct{}{}
	}
	for _, artifact := range prepared {
		_, err = tx.Exec(ctx, `insert into sandbox_artifacts(id,task_id,agent_id,artifact_id,name,sha256,size,status,created_at) values($1,$2,$3,$4,$5,$6,$7,'active',$8)`, artifact.ID, artifact.TaskID, artifact.AgentID, artifact.ArtifactID, artifact.Name, artifact.SHA256, artifact.Size, artifact.CreatedAt)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				s.record(ErrConflict)
				return ErrConflict
			}
			s.record(err)
			return err
		}
	}
	if event.Actor == "" {
		event.Actor = agentID
	}
	event.TaskID, event.AgentID = taskID, agentID
	event.Action, event.Decision = "sandbox.artifacts_registered", "allow"
	event.Resource = taskID
	event.Result = "count=" + strconv.Itoa(len(prepared))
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

func (s *PostgresStore) ListSandboxArtifacts(ctx context.Context, before time.Time, beforeID string, limit int) ([]SandboxArtifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 101 || before.IsZero() != (beforeID == "") || strings.TrimSpace(beforeID) != beforeID {
		return nil, errors.New("sandbox artifact cursor or page size is invalid")
	}
	rows, err := s.pool.Query(ctx, `select id,task_id,agent_id,artifact_id,name,sha256,size,status,created_at
		from sandbox_artifacts where status in ('active','deleting') and ($1::boolean or (created_at,id)<($2::timestamptz,$3::text))
		order by created_at desc,id desc limit $4`, before.IsZero(), before, beforeID, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	items := make([]SandboxArtifact, 0, limit)
	for rows.Next() {
		var item SandboxArtifact
		if err := rows.Scan(&item.ID, &item.TaskID, &item.AgentID, &item.ArtifactID, &item.Name, &item.SHA256, &item.Size, &item.Status, &item.CreatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	s.record(nil)
	return items, nil
}

func (s *PostgresStore) GetSandboxArtifact(ctx context.Context, id string) (SandboxArtifact, bool, error) {
	if err := ctx.Err(); err != nil {
		return SandboxArtifact{}, false, err
	}
	var item SandboxArtifact
	err := s.pool.QueryRow(ctx, `select id,task_id,agent_id,artifact_id,name,sha256,size,status,created_at
		from sandbox_artifacts where id=$1 and status='active'`, id).Scan(&item.ID, &item.TaskID, &item.AgentID, &item.ArtifactID, &item.Name, &item.SHA256, &item.Size, &item.Status, &item.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		s.record(nil)
		return SandboxArtifact{}, false, nil
	}
	if err != nil {
		s.record(err)
		return SandboxArtifact{}, false, err
	}
	s.record(nil)
	return item, true, nil
}

func (s *PostgresStore) BeginOrphanArtifactDeletionWithAudit(ctx context.Context, artifactID string, size int64, event AuditEvent) (OrphanArtifactDeletion, bool, error) {
	if err := ctx.Err(); err != nil {
		return OrphanArtifactDeletion{}, false, err
	}
	if !strings.HasPrefix(artifactID, "sha256:") || !sha256DigestPattern.MatchString(strings.TrimPrefix(artifactID, "sha256:")) || size < 0 || size > 1<<30 || (event.Actor != "owner" && event.Actor != "system") {
		return OrphanArtifactDeletion{}, false, errors.New("orphan artifact deletion requires a valid digest, size and owner/system actor")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return OrphanArtifactDeletion{}, false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, artifactID); err != nil {
		s.record(err)
		return OrphanArtifactDeletion{}, false, err
	}
	var referenced bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from sandbox_artifacts where artifact_id=$1 and status in ('active','deleting')) or exists(select 1 from merge_proposals where artifact_id=$1)`, artifactID).Scan(&referenced); err != nil {
		s.record(err)
		return OrphanArtifactDeletion{}, false, err
	}
	var item OrphanArtifactDeletion
	err = tx.QueryRow(ctx, `select artifact_id,size,status from sandbox_orphan_artifact_deletions where artifact_id=$1 for update`, artifactID).Scan(&item.ArtifactID, &item.Size, &item.Status)
	if referenced {
		if errors.Is(err, pgx.ErrNoRows) {
			if commitErr := tx.Commit(ctx); commitErr != nil {
				s.record(commitErr)
				return OrphanArtifactDeletion{}, false, commitErr
			}
			s.record(nil)
			return OrphanArtifactDeletion{}, false, nil
		}
		if err != nil {
			s.record(err)
			return OrphanArtifactDeletion{}, false, err
		}
		if item.Status == "deleting" {
			if _, err := tx.Exec(ctx, `update sandbox_orphan_artifact_deletions set status='preserved',updated_at=now() where artifact_id=$1`, artifactID); err != nil {
				s.record(err)
				return OrphanArtifactDeletion{}, false, err
			}
			event.Action, event.Decision, event.Resource, event.Result = "sandbox.orphan_artifact.preserved", "allow", artifactID, "referenced content retained"
			if err := insertAuditTx(ctx, tx, event); err != nil {
				s.record(err)
				return OrphanArtifactDeletion{}, false, err
			}
			item.Status = "preserved"
		}
		if err := tx.Commit(ctx); err != nil {
			s.record(err)
			return OrphanArtifactDeletion{}, false, err
		}
		s.record(nil)
		return item, false, nil
	}
	if err == nil {
		if item.Status == "preserved" {
			if err := tx.Commit(ctx); err != nil {
				s.record(err)
				return OrphanArtifactDeletion{}, false, err
			}
			s.record(nil)
			return item, false, nil
		}
		if item.Size != size || (item.Status != "deleting" && item.Status != "deleted") {
			s.record(ErrConflict)
			return OrphanArtifactDeletion{}, false, ErrConflict
		}
		if item.Status == "deleted" {
			if _, err := tx.Exec(ctx, `update sandbox_orphan_artifact_deletions set status='deleting',updated_at=now() where artifact_id=$1`, artifactID); err != nil {
				s.record(err)
				return OrphanArtifactDeletion{}, false, err
			}
			event.Action, event.Decision, event.Resource, event.Result = "sandbox.orphan_artifact.deletion_started", "allow", artifactID, "size="+strconv.FormatInt(size, 10)
			if err := insertAuditTx(ctx, tx, event); err != nil {
				s.record(err)
				return OrphanArtifactDeletion{}, false, err
			}
			item.Status = "deleting"
		}
		if err := tx.Commit(ctx); err != nil {
			s.record(err)
			return OrphanArtifactDeletion{}, false, err
		}
		s.record(nil)
		return item, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		s.record(err)
		return OrphanArtifactDeletion{}, false, err
	}
	if _, err := tx.Exec(ctx, `insert into sandbox_orphan_artifact_deletions(artifact_id,size,status) values($1,$2,'deleting')`, artifactID, size); err != nil {
		s.record(err)
		return OrphanArtifactDeletion{}, false, err
	}
	event.Action, event.Decision, event.Resource, event.Result = "sandbox.orphan_artifact.deletion_started", "allow", artifactID, "size="+strconv.FormatInt(size, 10)
	if err := insertAuditTx(ctx, tx, event); err != nil {
		s.record(err)
		return OrphanArtifactDeletion{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return OrphanArtifactDeletion{}, false, err
	}
	s.record(nil)
	return OrphanArtifactDeletion{ArtifactID: artifactID, Size: size, Status: "deleting"}, true, nil
}

func (s *PostgresStore) ListPendingOrphanArtifactDeletions(ctx context.Context, limit int) ([]OrphanArtifactDeletion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 5000 {
		return nil, errors.New("orphan artifact deletion batch must be between 1 and 5000")
	}
	rows, err := s.pool.Query(ctx, `select artifact_id,size,status from sandbox_orphan_artifact_deletions where status='deleting' order by artifact_id limit $1`, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	items := make([]OrphanArtifactDeletion, 0, limit)
	for rows.Next() {
		var item OrphanArtifactDeletion
		if err := rows.Scan(&item.ArtifactID, &item.Size, &item.Status); err != nil {
			s.record(err)
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	s.record(nil)
	return items, nil
}

func (s *PostgresStore) CompleteOrphanArtifactDeletionWithAudit(ctx context.Context, artifactID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Actor != "owner" && event.Actor != "system" {
		return errors.New("orphan artifact deletion requires owner or system actor")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	var size int64
	err = tx.QueryRow(ctx, `select size from sandbox_orphan_artifact_deletions where artifact_id=$1 and status='deleting' for update`, artifactID).Scan(&size)
	if errors.Is(err, pgx.ErrNoRows) {
		var deleted bool
		if queryErr := tx.QueryRow(ctx, `select exists(select 1 from sandbox_orphan_artifact_deletions where artifact_id=$1 and status='deleted')`, artifactID).Scan(&deleted); queryErr != nil {
			s.record(queryErr)
			return queryErr
		}
		if deleted {
			return tx.Commit(ctx)
		}
		s.record(ErrNotFound)
		return ErrNotFound
	}
	if err != nil {
		s.record(err)
		return err
	}
	if _, err := tx.Exec(ctx, `update sandbox_orphan_artifact_deletions set status='deleted',updated_at=now() where artifact_id=$1`, artifactID); err != nil {
		s.record(err)
		return err
	}
	event.Action, event.Decision, event.Resource, event.Result = "sandbox.orphan_artifact.deleted", "allow", artifactID, "size="+strconv.FormatInt(size, 10)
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

func (s *PostgresStore) ListExpiredSandboxArtifacts(ctx context.Context, cutoff time.Time, limit int) ([]SandboxArtifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cutoff.IsZero() || cutoff.After(time.Now().UTC()) || limit < 1 || limit > 5000 {
		return nil, errors.New("sandbox artifact retention cutoff or batch is invalid")
	}
	rows, err := s.pool.Query(ctx, `select sa.id,sa.task_id,sa.agent_id,sa.artifact_id,sa.name,sa.sha256,sa.size,sa.status,sa.created_at
		from sandbox_artifacts sa where sa.status in ('active','deleting') and sa.created_at <= $1
		and not exists(select 1 from merge_proposals mp where mp.artifact_id=sa.artifact_id)
		order by created_at,id limit $2`, cutoff, limit)
	if err != nil {
		s.record(err)
		return nil, err
	}
	defer rows.Close()
	items := make([]SandboxArtifact, 0, limit)
	for rows.Next() {
		var item SandboxArtifact
		if err := rows.Scan(&item.ID, &item.TaskID, &item.AgentID, &item.ArtifactID, &item.Name, &item.SHA256, &item.Size, &item.Status, &item.CreatedAt); err != nil {
			s.record(err)
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		s.record(err)
		return nil, err
	}
	s.record(nil)
	return items, nil
}

func (s *PostgresStore) BeginSandboxArtifactDeletionWithAudit(ctx context.Context, id string, event AuditEvent) (SandboxArtifactDeletion, error) {
	if err := ctx.Err(); err != nil {
		return SandboxArtifactDeletion{}, err
	}
	if event.Actor != "owner" && event.Actor != "system" {
		return SandboxArtifactDeletion{}, errors.New("sandbox artifact deletion requires owner or system actor")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return SandboxArtifactDeletion{}, err
	}
	defer tx.Rollback(ctx)
	var artifact SandboxArtifact
	if err := tx.QueryRow(ctx, `select id,task_id,agent_id,artifact_id,name,sha256,size,status,created_at
		from sandbox_artifacts where id=$1 for update`, id).Scan(&artifact.ID, &artifact.TaskID, &artifact.AgentID, &artifact.ArtifactID, &artifact.Name, &artifact.SHA256, &artifact.Size, &artifact.Status, &artifact.CreatedAt); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return SandboxArtifactDeletion{}, ErrNotFound
	} else if err != nil {
		s.record(err)
		return SandboxArtifactDeletion{}, err
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, artifact.ArtifactID); err != nil {
		s.record(err)
		return SandboxArtifactDeletion{}, err
	}
	if artifact.Status != "active" && artifact.Status != "deleting" && artifact.Status != "deleted" {
		s.record(ErrConflict)
		return SandboxArtifactDeletion{}, ErrConflict
	}
	var proposalReference bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from merge_proposals where artifact_id=$1)`, artifact.ArtifactID).Scan(&proposalReference); err != nil {
		s.record(err)
		return SandboxArtifactDeletion{}, err
	}
	if proposalReference {
		s.record(ErrConflict)
		return SandboxArtifactDeletion{}, ErrConflict
	}
	var otherLiveReference bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from sandbox_artifacts where artifact_id=$1 and id<>$2 and status in ('active','deleting'))`, artifact.ArtifactID, artifact.ID).Scan(&otherLiveReference); err != nil {
		s.record(err)
		return SandboxArtifactDeletion{}, err
	}
	result := SandboxArtifactDeletion{Artifact: artifact, RemoveContent: !otherLiveReference}
	if artifact.Status == "deleted" {
		result.AlreadyDeleted = true
		if err := tx.Commit(ctx); err != nil {
			s.record(err)
			return SandboxArtifactDeletion{}, err
		}
		s.record(nil)
		return result, nil
	}
	if artifact.Status == "active" {
		if _, err := tx.Exec(ctx, `update sandbox_artifacts set status='deleting' where id=$1 and status='active'`, artifact.ID); err != nil {
			s.record(err)
			return SandboxArtifactDeletion{}, err
		}
		result.Artifact.Status = "deleting"
		event.TaskID, event.AgentID = artifact.TaskID, artifact.AgentID
		event.Action, event.Decision = "sandbox.artifact.deletion_started", "allow"
		event.Resource, event.Result = artifact.Name, "artifact="+artifact.ID
		if err := insertAuditTx(ctx, tx, event); err != nil {
			s.record(err)
			return SandboxArtifactDeletion{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.record(err)
		return SandboxArtifactDeletion{}, err
	}
	s.record(nil)
	return result, nil
}

func (s *PostgresStore) CompleteSandboxArtifactDeletionWithAudit(ctx context.Context, id string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Actor != "owner" && event.Actor != "system" {
		return errors.New("sandbox artifact deletion completion requires owner or system actor")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.record(err)
		return err
	}
	defer tx.Rollback(ctx)
	var artifact SandboxArtifact
	if err := tx.QueryRow(ctx, `select id,task_id,agent_id,artifact_id,name,sha256,size,status,created_at from sandbox_artifacts where id=$1 for update`, id).Scan(&artifact.ID, &artifact.TaskID, &artifact.AgentID, &artifact.ArtifactID, &artifact.Name, &artifact.SHA256, &artifact.Size, &artifact.Status, &artifact.CreatedAt); errors.Is(err, pgx.ErrNoRows) {
		s.record(ErrNotFound)
		return ErrNotFound
	} else if err != nil {
		s.record(err)
		return err
	}
	if artifact.Status == "deleted" {
		return tx.Commit(ctx)
	}
	if artifact.Status != "deleting" {
		s.record(ErrConflict)
		return ErrConflict
	}
	if _, err := tx.Exec(ctx, `update sandbox_artifacts set status='deleted' where id=$1 and status='deleting'`, id); err != nil {
		s.record(err)
		return err
	}
	event.TaskID, event.AgentID = artifact.TaskID, artifact.AgentID
	event.Action, event.Decision = "sandbox.artifact.deleted", "allow"
	event.Resource, event.Result = artifact.Name, "artifact="+artifact.ID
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
