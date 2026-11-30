package webintel

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type geminiRoundTripper func(*http.Request) (*http.Response, error)

func (f geminiRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestGeminiSearchUsesConfiguredLowerCostModelAndDoesNotMisattributeAnswer(t *testing.T) {
	client := &http.Client{Transport: geminiRoundTripper(func(req *http.Request) (*http.Response, error) {
		if !strings.Contains(req.URL.Path, "/models/gemini-2.5-flash-lite:generateContent") {
			t.Fatalf("search model path=%s", req.URL.Path)
		}
		if req.URL.Query().Get("key") != "test-key" {
			t.Fatal("API key was not sent through the query parameter")
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), `"google_search"`) {
			t.Fatalf("Google Search grounding missing from request: %s", body)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"Grounded generated answer, not a source quotation."}]},"groundingMetadata":{"groundingChunks":[{"web":{"uri":"https://example.com/official-docs","title":"Official documentation"}},{"web":{"uri":"https://example.org/spec","title":"Technical specification"}}]}}]}`))}, nil
	})}
	provider := NewGeminiSearchProvider("test-key", "gemini-2.5-flash-lite", true, client)
	response, err := provider.Search(context.Background(), SearchRequest{Query: "official technical documentation", MaxResults: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 2 {
		t.Fatalf("result count=%d", len(response.Results))
	}
	for _, result := range response.Results {
		if result.Snippet != "" || result.ExtractedText != "" || result.ContentHash != "" {
			t.Fatalf("generated answer was misattributed as page evidence: %+v", result)
		}
		if result.Provider != "gemini-search-grounding/gemini-2.5-flash-lite" || result.SourceType != "grounded-web" {
			t.Fatalf("grounding provenance missing: %+v", result)
		}
	}
}

func TestGeminiSearchGroundingRemainsDisabledByDefault(t *testing.T) {
	provider := NewGeminiSearchProvider("test-key", "", false, nil)
	if provider.Health(context.Background()).Available {
		t.Fatal("Google Search grounding must remain disabled unless explicitly enabled")
	}
	if _, err := provider.Search(context.Background(), SearchRequest{Query: "test"}); err == nil {
		t.Fatal("disabled grounding provider performed a request")
	}
}
