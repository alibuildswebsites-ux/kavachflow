package evidence_test

import (
	"context"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func TestPersistentRegistryUsesRepositoryForBoundedRetention(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	registry, err := evidence.NewPersistentRegistry(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	old, err := registry.AddContext(ctx, evidence.Source{
		URL: "https://example.com/old", Provider: "test", Passage: "old passage",
		RetrievedAt: cutoff.Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	newer, err := registry.AddContext(ctx, evidence.Source{
		URL: "https://example.com/new", Provider: "test", Passage: "new passage",
		RetrievedAt: cutoff.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := registry.PruneBeforeContext(ctx, cutoff, 10)
	if err != nil {
		t.Fatalf("PruneBeforeContext() error = %v", err)
	}
	if deleted != 1 {
		t.Fatalf("PruneBeforeContext() deleted %d, want 1", deleted)
	}
	if registry.VerifyClaim(old.ID, "old passage") {
		t.Fatal("pruned evidence remained verifiable")
	}
	if !registry.VerifyClaim(newer.ID, "new passage") {
		t.Fatal("newer evidence was pruned")
	}
}

func TestRunRetentionPrunesImmediatelyAndStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := platform.NewStore()
	repository := &cancelAfterRetentionRepository{Store: store, cancel: cancel}
	registry, err := evidence.NewPersistentRegistry(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	err = evidence.RunRetention(ctx, registry, 24*time.Hour, time.Hour, 10, func(error) {})
	if err != context.Canceled {
		t.Fatalf("RunRetention() error = %v, want context.Canceled", err)
	}
	if repository.calls != 1 {
		t.Fatalf("retention calls = %d, want one immediate run before cancellation", repository.calls)
	}
}

type cancelAfterRetentionRepository struct {
	*platform.Store
	cancel context.CancelFunc
	calls  int
}

func (r *cancelAfterRetentionRepository) PruneEvidenceSourcesBefore(ctx context.Context, cutoff time.Time, limit int, event evidence.AuditEvent) (int, error) {
	r.calls++
	retainer, ok := any(r.Store).(interface {
		PruneEvidenceSourcesBefore(context.Context, time.Time, int, evidence.AuditEvent) (int, error)
	})
	if !ok {
		r.cancel()
		return 0, context.Canceled
	}
	deleted, err := retainer.PruneEvidenceSourcesBefore(ctx, cutoff, limit, event)
	r.cancel()
	return deleted, err
}

func TestRunRetentionRequiresOperationalErrorReporter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	registry, err := evidence.NewPersistentRegistry(context.Background(), platform.NewStore())
	if err != nil {
		t.Fatal(err)
	}
	err = evidence.RunRetention(ctx, registry, 24*time.Hour, time.Hour, 10, nil)
	if err == nil || err.Error() != "evidence retention error reporter is required" {
		t.Fatalf("RunRetention() error = %v, want required error reporter", err)
	}
}
