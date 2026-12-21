package sandbox

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

type ArtifactLifecycleRepository interface {
	ListExpiredSandboxArtifacts(context.Context, time.Time, int) ([]platform.SandboxArtifact, error)
	BeginSandboxArtifactDeletionWithAudit(context.Context, string, platform.AuditEvent) (platform.SandboxArtifactDeletion, error)
	CompleteSandboxArtifactDeletionWithAudit(context.Context, string, platform.AuditEvent) error
	BeginOrphanArtifactDeletionWithAudit(context.Context, string, int64, platform.AuditEvent) (platform.OrphanArtifactDeletion, bool, error)
	ListPendingOrphanArtifactDeletions(context.Context, int) ([]platform.OrphanArtifactDeletion, error)
	CompleteOrphanArtifactDeletionWithAudit(context.Context, string, platform.AuditEvent) error
}

type ArtifactLifecycle struct {
	Repository ArtifactLifecycleRepository
	Merger     *ProjectMerger
	mu         sync.Mutex
	cursor     string
}

func (l *ArtifactLifecycle) Delete(ctx context.Context, id, actor string) error {
	if l == nil || l.Repository == nil || l.Merger == nil {
		return errors.New("sandbox artifact lifecycle is not configured")
	}
	if actor != "owner" && actor != "system" {
		return errors.New("sandbox artifact deletion requires owner or system actor")
	}
	release, err := l.Merger.AcquireArtifactStoreLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	event := platform.AuditEvent{Actor: actor, TaskID: "", Action: "sandbox.artifact.deletion_started", Decision: "allow"}
	deletion, err := l.Repository.BeginSandboxArtifactDeletionWithAudit(ctx, id, event)
	if err != nil {
		return err
	}
	if deletion.RemoveContent {
		if err := l.Merger.removeArtifactLocked(ctx, deletion.Artifact.ArtifactID); err != nil {
			return err
		}
	}
	if deletion.AlreadyDeleted {
		return nil
	}
	return l.Repository.CompleteSandboxArtifactDeletionWithAudit(ctx, id, platform.AuditEvent{Actor: actor})
}

func (l *ArtifactLifecycle) PruneBefore(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if l == nil || l.Repository == nil || l.Merger == nil {
		return 0, errors.New("sandbox artifact lifecycle is not configured")
	}
	items, err := l.Repository.ListExpiredSandboxArtifacts(ctx, cutoff, limit)
	if err != nil {
		return 0, err
	}
	deleted := 0
	var firstErr error
	for _, item := range items {
		if err := l.Delete(ctx, item.ID, "system"); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		deleted++
	}
	return deleted, firstErr
}

// ReconcileOrphanArtifacts removes old, valid content-addressed files that
// have no active inventory or merge-proposal reference. A durable DB tombstone
// precedes unlink; pending tombstones are retried before scanning new objects.
func (l *ArtifactLifecycle) ReconcileOrphanArtifacts(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if l == nil || l.Repository == nil || l.Merger == nil {
		return 0, errors.New("sandbox artifact reconciliation is not configured")
	}
	if cutoff.IsZero() || cutoff.After(time.Now().UTC()) || limit < 1 || limit > 5000 {
		return 0, errors.New("orphan artifact reconciliation cutoff or batch is invalid")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	release, err := l.Merger.AcquireArtifactStoreLock(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	removed := 0
	finish := func(item platform.OrphanArtifactDeletion) error {
		deletion, remove, err := l.Repository.BeginOrphanArtifactDeletionWithAudit(ctx, item.ArtifactID, item.Size, platform.AuditEvent{Actor: "system"})
		if err != nil || !remove {
			return err
		}
		if err := l.Merger.removeArtifactLocked(ctx, deletion.ArtifactID); err != nil {
			return err
		}
		if err := l.Repository.CompleteOrphanArtifactDeletionWithAudit(ctx, deletion.ArtifactID, platform.AuditEvent{Actor: "system"}); err != nil {
			return err
		}
		removed++
		return nil
	}
	pending, err := l.Repository.ListPendingOrphanArtifactDeletions(ctx, limit)
	if err != nil {
		return 0, err
	}
	for _, item := range pending {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if err := finish(item); err != nil {
			return removed, err
		}
		if removed >= limit {
			return removed, nil
		}
	}
	scanLimit := limit * 20
	if scanLimit < 1000 {
		scanLimit = 1000
	}
	if scanLimit > 100000 {
		scanLimit = 100000
	}
	candidates, cursor, exhausted, err := l.Merger.ScanOldArtifactObjects(ctx, cutoff, l.cursor, scanLimit)
	if err != nil {
		return removed, err
	}
	if exhausted {
		l.cursor = ""
	} else {
		l.cursor = cursor
	}
	for _, item := range candidates {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if err := finish(platform.OrphanArtifactDeletion{ArtifactID: item.ID, Size: item.Size}); err != nil {
			return removed, err
		}
		if removed >= limit {
			break
		}
	}
	return removed, nil
}

func RunArtifactRetention(ctx context.Context, lifecycle *ArtifactLifecycle, maxAge, interval time.Duration, batch int, reportError func(error)) error {
	if lifecycle == nil || lifecycle.Repository == nil || lifecycle.Merger == nil {
		return errors.New("sandbox artifact retention requires configured lifecycle")
	}
	if reportError == nil {
		return errors.New("sandbox artifact retention error reporter is required")
	}
	if maxAge <= 0 || maxAge > 10*365*24*time.Hour {
		return errors.New("sandbox artifact retention age must be between 1ns and 10 years")
	}
	if interval <= 0 || interval > 30*24*time.Hour {
		return errors.New("sandbox artifact retention interval must be positive and no greater than 30 days")
	}
	if batch < 1 || batch > 5000 {
		return errors.New("sandbox artifact retention batch must be between 1 and 5000")
	}
	run := func() {
		cutoff := time.Now().UTC().Add(-maxAge)
		if _, err := lifecycle.PruneBefore(ctx, cutoff, batch); err != nil && ctx.Err() == nil {
			reportError(err)
		}
		if _, err := lifecycle.ReconcileOrphanArtifacts(ctx, cutoff, batch); err != nil && ctx.Err() == nil {
			reportError(err)
		}
	}
	run()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			run()
		}
	}
}
