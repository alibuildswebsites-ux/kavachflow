package webintel

import (
	"context"
	"time"
)

type ProviderKind string

const (
	ProviderKindSearch  ProviderKind = "search"
	ProviderKindContent ProviderKind = "content"
	ProviderKindBrowser ProviderKind = "browser"
	ProviderKindRouter  ProviderKind = "router"
)

type ProviderHealth struct {
	Name       string            `json:"name"`
	Kind       ProviderKind      `json:"kind"`
	Available  bool              `json:"available"`
	Configured bool              `json:"configured"`
	Message    string            `json:"message,omitempty"`
	CheckedAt  time.Time         `json:"checked_at"`
	Details    map[string]string `json:"details,omitempty"`
}

type HealthProvider interface {
	Name() string
	Health(context.Context) ProviderHealth
}

type SearchProvider interface {
	HealthProvider
	Search(context.Context, SearchRequest) (SearchResponse, error)
}

type ContentProvider interface {
	HealthProvider
	Fetch(context.Context, FetchRequest) (ContentResponse, error)
}

type SearchRequest struct {
	Query      string    `json:"query"`
	MaxResults int       `json:"max_results,omitempty"`
	Domains    []string  `json:"domains,omitempty"`
	Since      time.Time `json:"since,omitempty"`
}

type SearchResponse struct {
	Provider    string         `json:"provider"`
	Results     []SearchResult `json:"results"`
	RetrievedAt time.Time      `json:"retrieved_at"`
}

type SearchResult struct {
	Query         string    `json:"query"`
	Provider      string    `json:"provider"`
	Title         string    `json:"title"`
	URL           string    `json:"url"`
	Domain        string    `json:"domain,omitempty"`
	Snippet       string    `json:"snippet,omitempty"`
	ExtractedText string    `json:"extracted_text,omitempty"`
	PublishedAt   time.Time `json:"published_at,omitempty"`
	RetrievedAt   time.Time `json:"retrieved_at"`
	CitationID    string    `json:"citation_id"`
	ContentHash   string    `json:"content_hash,omitempty"`
	SourceType    string    `json:"source_type,omitempty"`
}

type FetchRequest struct {
	URL string `json:"url"`
}

type ContentResponse struct {
	Provider    string    `json:"provider"`
	URL         string    `json:"url"`
	Content     string    `json:"content"`
	ContentType string    `json:"content_type,omitempty"`
	ContentHash string    `json:"content_hash"`
	RetrievedAt time.Time `json:"retrieved_at"`
}

// EvidenceRecord is the normalized provenance record emitted after a provider
// response has been validated. Callers persist it before returning the result
// to an agent or dashboard so citations survive process restarts.
type EvidenceRecord struct {
	Query       string
	URL         string
	Provider    string
	Title       string
	Passage     string
	ContentHash string
	RetrievedAt time.Time
}
