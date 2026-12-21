package platform

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
)

type evidenceRetentionRepository interface {
	PruneEvidenceSourcesBefore(context.Context, time.Time, int, evidence.AuditEvent) (int, error)
}

func TestStorePrunesEvidenceInBoundedBatchesAndAuditsEveryRecord(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	cutoff := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Microsecond)
	sources := []evidence.Source{
		{ID: "oldest", URL: "https://example.com/oldest", Passage: "oldest", RetrievedAt: cutoff.Add(-48 * time.Hour)},
		{ID: "older", URL: "https://example.com/older", Passage: "older", RetrievedAt: cutoff.Add(-24 * time.Hour)},
		{ID: "at-cutoff", URL: "https://example.com/cutoff", Passage: "boundary", RetrievedAt: cutoff},
		{ID: "newer", URL: "https://example.com/newer", Passage: "newer", RetrievedAt: cutoff.Add(time.Hour)},
	}
	for _, source := range sources {
		if err := store.PutEvidenceSource(ctx, source); err != nil {
			t.Fatal(err)
		}
	}

	retainer, ok := any(store).(evidenceRetentionRepository)
	if !ok {
		t.Fatal("local store does not implement bounded evidence retention")
	}

	event := evidence.AuditEvent{Actor: "system", Action: "evidence.retention.purged", Decision: "allow"}
	deleted, err := retainer.PruneEvidenceSourcesBefore(ctx, cutoff, 1, event)
	if err != nil {
		t.Fatalf("first retention batch: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("first batch deleted %d records, want 1", deleted)
	}

	remaining, err := store.ListEvidenceSources(ctx, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	remainingIDs := make(map[string]bool, len(remaining))
	for _, source := range remaining {
		remainingIDs[source.ID] = true
	}
	if remainingIDs["oldest"] || !remainingIDs["older"] || !remainingIDs["at-cutoff"] || !remainingIDs["newer"] {
		t.Fatalf("retention did not delete only the oldest eligible record: %#v", remainingIDs)
	}

	audited := make(map[string]int)
	for _, audit := range store.AuditEvents() {
		if audit.Action == "evidence.retention.purged" {
			audited[audit.Resource]++
		}
	}
	if audited["oldest"] != 1 || len(audited) != 1 {
		t.Fatalf("retention audit resources = %#v, want one event for oldest", audited)
	}

	deleted, err = retainer.PruneEvidenceSourcesBefore(ctx, cutoff, 10, event)
	if err != nil || deleted != 1 {
		t.Fatalf("second retention batch = %d, %v; want one remaining old record", deleted, err)
	}
	remaining, err = store.ListEvidenceSources(ctx, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 {
		t.Fatalf("remaining records = %d, want boundary and newer records", len(remaining))
	}
	audited = map[string]int{}
	for _, audit := range store.AuditEvents() {
		if audit.Action == "evidence.retention.purged" {
			audited[audit.Resource]++
		}
	}
	if audited["oldest"] != 1 || audited["older"] != 1 || len(audited) != 2 {
		t.Fatalf("retention audit resources after second batch = %#v", audited)
	}
}

func TestStoreEvidenceRetentionRejectsInvalidAndCanceledRequests(t *testing.T) {
	store := NewStore()
	ctx := context.Background()
	if err := store.PutEvidenceSource(ctx, evidence.Source{ID: "old", URL: "https://example.com/old", Passage: "old", RetrievedAt: time.Now().Add(-48 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	retainer, ok := any(store).(evidenceRetentionRepository)
	if !ok {
		t.Fatal("local store does not implement bounded evidence retention")
	}
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	event := evidence.AuditEvent{Actor: "system", Action: "evidence.retention.purged", Decision: "allow"}
	if _, err := retainer.PruneEvidenceSourcesBefore(ctx, cutoff, 0, event); err == nil {
		t.Fatal("zero-sized retention batch was accepted")
	}
	if _, err := retainer.PruneEvidenceSourcesBefore(ctx, cutoff, 5001, event); err == nil {
		t.Fatal("oversized retention batch was accepted")
	}
	if _, err := retainer.PruneEvidenceSourcesBefore(ctx, time.Time{}, 1, event); err == nil {
		t.Fatal("zero cutoff was accepted")
	}
	if _, err := retainer.PruneEvidenceSourcesBefore(ctx, time.Now().UTC().Add(time.Minute), 1, event); err == nil {
		t.Fatal("future cutoff was accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := retainer.PruneEvidenceSourcesBefore(canceled, cutoff, 1, event); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled retention error = %v, want context.Canceled", err)
	}
	remaining, err := store.ListEvidenceSources(ctx, 10, 0)
	if err != nil || len(remaining) != 1 {
		t.Fatalf("invalid/canceled request changed evidence: count=%d err=%v", len(remaining), err)
	}
}
