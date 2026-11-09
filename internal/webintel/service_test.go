package webintel

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeSearchProvider struct {
	name      string
	available bool
	err       error
	response  SearchResponse
}

func (p fakeSearchProvider) Name() string { return p.name }

func (p fakeSearchProvider) Health(context.Context) ProviderHealth {
	return ProviderHealth{Name: p.name, Available: p.available, CheckedAt: time.Now().UTC()}
}

func (p fakeSearchProvider) Search(context.Context, SearchRequest) (SearchResponse, error) {
	if p.err != nil {
		return SearchResponse{}, p.err
	}
	if p.response.Provider == "" {
		p.response.Provider = p.name
	}
	return p.response, nil
}

type fakeContentProvider struct {
	name      string
	available bool
	response  ContentResponse
	err       error
}

func (p fakeContentProvider) Name() string { return p.name }
func (p fakeContentProvider) Health(context.Context) ProviderHealth {
	return ProviderHealth{Name: p.name, Available: p.available, CheckedAt: time.Now().UTC()}
}
func (p fakeContentProvider) Fetch(context.Context, FetchRequest) (ContentResponse, error) {
	return p.response, p.err
}

func TestService_SearchUsesFirstHealthyProvider(t *testing.T) {
	service := NewService([]SearchProvider{
		fakeSearchProvider{name: "offline", available: false},
		fakeSearchProvider{name: "primary", available: true},
	}, nil)

	response, err := service.Search(context.Background(), SearchRequest{Query: "kavachflow"})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if response.Provider != "primary" {
		t.Fatalf("Search() provider = %q, want primary", response.Provider)
	}
}

func TestService_SearchReturnsUnavailableWhenNoProviderWorks(t *testing.T) {
	service := NewService([]SearchProvider{
		fakeSearchProvider{name: "offline", available: false},
		fakeSearchProvider{name: "failed", available: true, err: errors.New("rate limited")},
	}, nil)

	_, err := service.Search(context.Background(), SearchRequest{Query: "kavachflow"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Search() error = %v, want ErrUnavailable", err)
	}
}

func TestService_SearchRequiresQuery(t *testing.T) {
	service := NewService(nil, nil)
	_, err := service.Search(context.Background(), SearchRequest{})
	if err == nil || err.Error() != "query is required" {
		t.Fatalf("Search() error = %v, want query is required", err)
	}
}

func TestService_SearchRunsGuardBeforeProvider(t *testing.T) {
	service := NewService([]SearchProvider{fakeSearchProvider{name: "primary", available: true}}, nil)
	service.SetGuard(func(context.Context, string) error { return errors.New("blocked") })
	_, err := service.Search(context.Background(), SearchRequest{Query: "blocked"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Search() error = %v, want unavailable", err)
	}
}

func TestServicePersistsSearchAndFetchEvidenceBeforeReturning(t *testing.T) {
	search := fakeSearchProvider{name: "primary", available: true, response: SearchResponse{
		Provider: "primary", RetrievedAt: time.Now().UTC(), Results: []SearchResult{{URL: "https://example.com/docs", Title: "Docs", Snippet: "Supported passage", RetrievedAt: time.Now().UTC()}},
	}}
	content := fakeContentProvider{name: "reader", available: true, response: ContentResponse{Provider: "reader", URL: "https://example.com/docs", Content: "Fetched page passage", ContentHash: "hash", RetrievedAt: time.Now().UTC()}}
	service := NewService([]SearchProvider{search}, []ContentProvider{content})
	var records []EvidenceRecord
	service.SetEvidenceRecorder(func(_ context.Context, record EvidenceRecord) error {
		records = append(records, record)
		return nil
	})
	if _, err := service.Search(context.Background(), SearchRequest{Query: "search query"}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Fetch(context.Background(), FetchRequest{URL: "https://example.com/docs"}); err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].Query != "search query" || records[0].Passage != "Supported passage" || records[1].Passage != "Fetched page passage" {
		t.Fatalf("recorded evidence = %#v", records)
	}
}

func TestServiceFailsClosedWhenEvidencePersistenceFails(t *testing.T) {
	service := NewService([]SearchProvider{fakeSearchProvider{name: "primary", available: true, response: SearchResponse{
		Results: []SearchResult{{URL: "https://example.com/docs", Snippet: "Evidence that must be persisted."}},
	}}}, nil)
	service.SetEvidenceRecorder(func(context.Context, EvidenceRecord) error { return errors.New("database unavailable") })
	if _, err := service.Search(context.Background(), SearchRequest{Query: "research"}); err == nil {
		t.Fatal("search result was returned when evidence could not be persisted")
	}
}
