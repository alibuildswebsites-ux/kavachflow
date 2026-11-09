package webintel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrUnavailable = errors.New("web intelligence capability unavailable")

type Service struct {
	search  []SearchProvider
	content []ContentProvider
	now     func() time.Time
	before  func(context.Context, string) error
	record  func(context.Context, EvidenceRecord) error
}

type providerFailures struct {
	failures []string
	retry    time.Duration
}

func (e *providerFailures) Error() string {
	return fmt.Sprintf("%s: %s", ErrUnavailable, strings.Join(e.failures, "; "))
}

func (e *providerFailures) Unwrap() error { return ErrUnavailable }

func (e *providerFailures) RetryAfter() time.Duration { return e.retry }

func NewService(search []SearchProvider, content []ContentProvider) *Service {
	return &Service{search: search, content: content, now: time.Now}
}

func (s *Service) SetGuard(guard func(context.Context, string) error) { s.before = guard }

func (s *Service) SetEvidenceRecorder(record func(context.Context, EvidenceRecord) error) {
	s.record = record
}

func (s *Service) Search(ctx context.Context, request SearchRequest) (SearchResponse, error) {
	if strings.TrimSpace(request.Query) == "" {
		return SearchResponse{}, errors.New("query is required")
	}
	if request.MaxResults <= 0 {
		request.MaxResults = 5
	}

	var failures []string
	var retryDelay time.Duration
	for _, provider := range s.search {
		if !provider.Health(ctx).Available {
			failures = append(failures, provider.Name()+": unavailable")
			continue
		}
		if s.before != nil {
			if err := s.before(ctx, provider.Name()); err != nil {
				failures = append(failures, provider.Name()+": "+err.Error())
				continue
			}
		}
		response, err := provider.Search(ctx, request)
		if err == nil {
			if err := s.recordSearch(ctx, request.Query, response); err != nil {
				return SearchResponse{}, fmt.Errorf("persist search evidence: %w", err)
			}
			return response, nil
		}
		if delay := RetryDelay(err); delay > retryDelay {
			retryDelay = delay
		}
		failures = append(failures, provider.Name()+": "+err.Error())
	}
	if len(failures) == 0 {
		return SearchResponse{}, fmt.Errorf("%w: no search providers configured", ErrUnavailable)
	}
	return SearchResponse{}, &providerFailures{failures: failures, retry: retryDelay}
}

func (s *Service) Fetch(ctx context.Context, request FetchRequest) (ContentResponse, error) {
	if strings.TrimSpace(request.URL) == "" {
		return ContentResponse{}, errors.New("url is required")
	}

	var failures []string
	var retryDelay time.Duration
	for _, provider := range s.content {
		if !provider.Health(ctx).Available {
			failures = append(failures, provider.Name()+": unavailable")
			continue
		}
		if s.before != nil {
			if err := s.before(ctx, provider.Name()); err != nil {
				failures = append(failures, provider.Name()+": "+err.Error())
				continue
			}
		}
		response, err := provider.Fetch(ctx, request)
		if err == nil {
			if s.record != nil {
				retrievedAt := response.RetrievedAt
				if retrievedAt.IsZero() {
					retrievedAt = s.now().UTC()
				}
				if err := s.record(ctx, EvidenceRecord{URL: response.URL, Provider: response.Provider, Title: response.URL, Passage: response.Content, ContentHash: response.ContentHash, RetrievedAt: retrievedAt}); err != nil {
					return ContentResponse{}, fmt.Errorf("persist fetched-page evidence: %w", err)
				}
			}
			return response, nil
		}
		if delay := RetryDelay(err); delay > retryDelay {
			retryDelay = delay
		}
		failures = append(failures, provider.Name()+": "+err.Error())
	}
	if len(failures) == 0 {
		return ContentResponse{}, fmt.Errorf("%w: no content providers configured", ErrUnavailable)
	}
	return ContentResponse{}, &providerFailures{failures: failures, retry: retryDelay}
}

func (s *Service) recordSearch(ctx context.Context, query string, response SearchResponse) error {
	if s.record == nil {
		return nil
	}
	for _, result := range response.Results {
		passage := strings.TrimSpace(result.ExtractedText)
		if passage == "" {
			passage = strings.TrimSpace(result.Snippet)
		}
		if passage == "" {
			continue
		}
		provider := result.Provider
		if provider == "" {
			provider = response.Provider
		}
		retrievedAt := result.RetrievedAt
		if retrievedAt.IsZero() {
			retrievedAt = response.RetrievedAt
		}
		if retrievedAt.IsZero() {
			retrievedAt = s.now().UTC()
		}
		if err := s.record(ctx, EvidenceRecord{Query: query, URL: result.URL, Provider: provider, Title: result.Title, Passage: passage, ContentHash: result.ContentHash, RetrievedAt: retrievedAt}); err != nil {
			return err
		}
	}
	return nil
}
