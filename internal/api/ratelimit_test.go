package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimitMiddleware(t *testing.T) {
	limiter := NewRateLimiter(1, time.Minute)
	handler := WithRateLimit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), limiter)
	first := httptest.NewRequest(http.MethodGet, "/", nil)
	first.RemoteAddr = "192.0.2.1:1"
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, first)
	if out.Code != http.StatusNoContent {
		t.Fatal(out.Code)
	}
	second := httptest.NewRequest(http.MethodGet, "/", nil)
	second.RemoteAddr = "192.0.2.1:1"
	out = httptest.NewRecorder()
	handler.ServeHTTP(out, second)
	if out.Code != http.StatusTooManyRequests {
		t.Fatal(out.Code)
	}
}
