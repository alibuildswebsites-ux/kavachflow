package webintel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeHealthProvider struct{}

func (fakeHealthProvider) Name() string { return "fake" }

func (fakeHealthProvider) Health(context.Context) ProviderHealth {
	return ProviderHealth{Name: "fake", Kind: ProviderKindSearch, Available: true}
}

func TestHTTPHandlerHealthAndSearch(t *testing.T) {
	service := NewService([]SearchProvider{
		fakeSearchProvider{name: "fake", available: true},
	}, nil)
	handler := NewHTTPHandler(service, []HealthProvider{fakeHealthProvider{}})

	healthRequest := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	healthResponse := httptest.NewRecorder()
	handler.ServeHTTP(healthResponse, healthRequest)
	if healthResponse.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want %d", healthResponse.Code, http.StatusOK)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/web/search", strings.NewReader(`{"query":"go agents"}`))
	request.Header.Set("Content-Type", "application/json")
	searchResponse := httptest.NewRecorder()
	handler.ServeHTTP(searchResponse, request)
	if searchResponse.Code != http.StatusOK {
		body, _ := io.ReadAll(searchResponse.Result().Body)
		t.Fatalf("POST /api/web/search status = %d, want %d; body=%s", searchResponse.Code, http.StatusOK, body)
	}
}

func TestHTTPHandlerReturnsRetryAfterFromExhaustedProviders(t *testing.T) {
	service := NewService([]SearchProvider{
		failingSearchProvider{name: "exa", err: &HTTPStatusError{Provider: "Exa", Status: http.StatusTooManyRequests, RetryAt: time.Now().Add(23 * time.Second)}},
	}, nil)
	handler := NewHTTPHandler(service, nil)
	request := httptest.NewRequest(http.MethodPost, "/api/web/search", strings.NewReader(`{"query":"go agents"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
	if got := response.Header().Get("Retry-After"); got == "" {
		t.Fatal("Retry-After header missing")
	}
}
