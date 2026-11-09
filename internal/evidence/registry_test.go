package evidence

import (
	"context"
	"sort"
	"testing"
)

func TestRegistryVerifiesClaimsAgainstPassages(t *testing.T) {
	registry := NewRegistry()
	source, err := registry.Add(Source{URL: "https://example.com/docs", Provider: "test", Passage: "The platform uses project-level quotas."})
	if err != nil {
		t.Fatal(err)
	}
	if !registry.VerifyClaim(source.ID, "project-level quotas") {
		t.Fatal("supported claim was rejected")
	}
	if registry.VerifyClaim(source.ID, "unrelated claim") {
		t.Fatal("unsupported claim was accepted")
	}
}

type memorySourceRepository struct{ sources map[string]Source }

func (m *memorySourceRepository) ListEvidenceSources(_ context.Context, limit, offset int) ([]Source, error) {
	out := make([]Source, 0, len(m.sources))
	for _, source := range m.sources {
		out = append(out, source)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if offset >= len(out) {
		return []Source{}, nil
	}
	out = out[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *memorySourceRepository) PutEvidenceSource(_ context.Context, source Source) error {
	if m.sources == nil {
		m.sources = make(map[string]Source)
	}
	if _, exists := m.sources[source.ID]; !exists {
		m.sources[source.ID] = source
	}
	return nil
}

func (m *memorySourceRepository) GetEvidenceSource(_ context.Context, id string) (Source, bool, error) {
	source, ok := m.sources[id]
	return source, ok, nil
}

func (m *memorySourceRepository) DeleteEvidenceSource(_ context.Context, id string) (bool, error) {
	if _, exists := m.sources[id]; !exists {
		return false, nil
	}
	delete(m.sources, id)
	return true, nil
}

func TestPersistentRegistryReloadsSources(t *testing.T) {
	repository := &memorySourceRepository{}
	registry, err := NewPersistentRegistry(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	source, err := registry.AddContext(context.Background(), Source{Query: "agent memory", URL: "https://example.com/docs", Provider: "test", Passage: "Memory is stored in PostgreSQL."})
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewPersistentRegistry(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.VerifyClaim(source.ID, "stored in PostgreSQL") {
		t.Fatal("source was not restored from durable repository")
	}
	if _, err := registry.AddContext(context.Background(), Source{URL: "https://example.com/other", Passage: "Worker wrote this after API startup."}); err != nil {
		t.Fatal(err)
	}
	if sources, err := reloaded.ListContext(context.Background(), 10, 0); err != nil || len(sources) != 2 {
		t.Fatalf("cross-process ListContext() = %d, %v; want two sources", len(sources), err)
	}
	if sources, err := reloaded.ListContext(context.Background(), 1, 1); err != nil || len(sources) != 1 {
		t.Fatalf("paged ListContext() = %d, %v; want one source", len(sources), err)
	}
	if deleted, err := registry.DeleteContext(context.Background(), source.ID); err != nil || !deleted {
		t.Fatalf("DeleteContext() = %v, %v; want deletion", deleted, err)
	}
	if reloaded.VerifyClaim(source.ID, "stored in PostgreSQL") {
		t.Fatal("deletion was not visible to another registry")
	}
}
