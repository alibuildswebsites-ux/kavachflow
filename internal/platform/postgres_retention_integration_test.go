//go:build integration

package platform

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
)

type postgresEvidenceRetainer interface {
	PruneEvidenceSourcesBefore(context.Context, time.Time, int, evidence.AuditEvent) (int, error)
}

func testPostgresEvidenceRetention(t *testing.T, ctx context.Context, admin, runtime *PostgresStore, suffix string) {
	t.Helper()
	retainer, ok := any(runtime).(postgresEvidenceRetainer)
	if !ok {
		t.Fatal("PostgreSQL repository does not implement evidence retention")
	}

	cutoff := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Microsecond)
	fixtures := []evidence.Source{
		{ID: "retention-oldest-" + suffix, URL: "https://example.com/retention-oldest", Provider: "test", Passage: "oldest", ContentHash: "hash", RetrievedAt: cutoff.Add(-72 * time.Hour)},
		{ID: "retention-older-" + suffix, URL: "https://example.com/retention-older", Provider: "test", Passage: "older", ContentHash: "hash", RetrievedAt: cutoff.Add(-48 * time.Hour)},
		{ID: "retention-old-" + suffix, URL: "https://example.com/retention-old", Provider: "test", Passage: "old", ContentHash: "hash", RetrievedAt: cutoff.Add(-24 * time.Hour)},
		{ID: "retention-boundary-" + suffix, URL: "https://example.com/retention-boundary", Provider: "test", Passage: "boundary", ContentHash: "hash", RetrievedAt: cutoff},
		{ID: "retention-newer-" + suffix, URL: "https://example.com/retention-newer", Provider: "test", Passage: "newer", ContentHash: "hash", RetrievedAt: cutoff.Add(time.Hour)},
	}
	for _, source := range fixtures {
		if err := runtime.PutEvidenceSource(ctx, source); err != nil {
			t.Fatalf("insert retention fixture %q: %v", source.ID, err)
		}
	}

	event := evidence.AuditEvent{Actor: "system", Action: "evidence.retention.purged", Decision: "allow"}
	deleted, err := retainer.PruneEvidenceSourcesBefore(ctx, cutoff, 2, event)
	if err != nil || deleted != 2 {
		t.Fatalf("first PostgreSQL retention batch = %d, %v; want 2", deleted, err)
	}
	for _, source := range fixtures {
		var exists bool
		if err := admin.pool.QueryRow(ctx, `select exists(select 1 from evidence_sources where id=$1)`, source.ID).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		wantExists := source.ID != fixtures[0].ID && source.ID != fixtures[1].ID
		if exists != wantExists {
			t.Fatalf("source %q exists=%v, want %v after bounded batch", source.ID, exists, wantExists)
		}
	}
	for _, source := range fixtures[:2] {
		var audited bool
		if err := admin.pool.QueryRow(ctx, `select exists(select 1 from audit_events where action='evidence.retention.purged' and resource=$1)`, source.ID).Scan(&audited); err != nil || !audited {
			t.Fatalf("source %q deletion audit exists=%v err=%v", source.ID, audited, err)
		}
	}

	rollbackSource := evidence.Source{
		ID: "retention-rollback-" + suffix, URL: "https://example.com/retention-rollback",
		Provider: "test", Passage: "must survive audit failure", ContentHash: "hash",
		RetrievedAt: cutoff.Add(-time.Hour),
	}
	if err := runtime.PutEvidenceSource(ctx, rollbackSource); err != nil {
		t.Fatalf("insert rollback fixture: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.pool.Exec(context.Background(), `grant insert on audit_events to kavachflow_runtime`)
	})
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("disable audit insert for retention rollback: %v", err)
	}
	if deleted, err := retainer.PruneEvidenceSourcesBefore(ctx, cutoff, 10, event); err == nil || deleted != 0 {
		t.Fatalf("retention without audit permission = %d, %v; want transaction failure", deleted, err)
	}
	var rollbackExists bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from evidence_sources where id=$1)`, rollbackSource.ID).Scan(&rollbackExists); err != nil || !rollbackExists {
		t.Fatalf("evidence deletion survived audit failure: exists=%v err=%v", rollbackExists, err)
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insert after retention rollback: %v", err)
	}

	var total int
	if err := admin.pool.QueryRow(ctx, `select count(*) from audit_events where action='evidence.retention.purged' and resource like $1`, fmt.Sprintf("%%-%s", suffix)).Scan(&total); err != nil {
		t.Fatalf("count retention audit entries: %v", err)
	}
	if total != 2 {
		t.Fatalf("retention audit entries = %d, want 2 after rollback", total)
	}
}
