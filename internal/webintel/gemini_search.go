package webintel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type GeminiSearchProvider struct {
	apiKey, model string
	client        *http.Client
	enabled       bool
}

func NewGeminiSearchProvider(apiKey, model string, enabled bool, client *http.Client) *GeminiSearchProvider {
	client = providerHTTPClient(client)
	if model == "" {
		model = "gemini-2.5-flash-lite"
	}
	return &GeminiSearchProvider{apiKey: apiKey, model: model, enabled: enabled, client: client}
}
func (p *GeminiSearchProvider) Name() string { return "gemini-search-grounding/" + p.model }
func (p *GeminiSearchProvider) Health(context.Context) ProviderHealth {
	configured := p.enabled && strings.TrimSpace(p.apiKey) != ""
	message := "disabled unless explicitly enabled and verified free for the configured model"
	if configured {
		message = "optional model-mediated grounding; quota must be monitored"
	}
	return ProviderHealth{Name: p.Name(), Kind: ProviderKindSearch, Available: configured, Configured: configured, Message: message, CheckedAt: time.Now().UTC(), Details: map[string]string{"model": p.model}}
}
func (p *GeminiSearchProvider) Search(ctx context.Context, request SearchRequest) (SearchResponse, error) {
	if !p.enabled || p.apiKey == "" {
		return SearchResponse{}, errors.New("Gemini grounding is disabled")
	}
	if strings.TrimSpace(request.Query) == "" {
		return SearchResponse{}, errors.New("query is required")
	}
	endpoint := "https://generativelanguage.googleapis.com/v1beta/models/" + url.PathEscape(p.model) + ":generateContent?key=" + url.QueryEscape(p.apiKey)
	payload := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]string{"text": request.Query}}}}, "tools": []any{map[string]any{"google_search": map[string]any{}}}}
	body, err := json.Marshal(payload)
	if err != nil {
		return SearchResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return SearchResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return SearchResponse{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return SearchResponse{}, NewHTTPStatusError("Gemini Search", resp, string(raw))
	}
	var decoded struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
			GroundingMetadata struct {
				Chunks []struct {
					Web struct {
						URI   string `json:"uri"`
						Title string `json:"title"`
					} `json:"web"`
				} `json:"groundingChunks"`
			} `json:"groundingMetadata"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return SearchResponse{}, fmt.Errorf("decode Gemini response: %w", err)
	}
	if len(decoded.Candidates) == 0 {
		return SearchResponse{}, errors.New("Gemini returned no grounded candidate")
	}
	candidate := decoded.Candidates[0]
	results := make([]SearchResult, 0, len(candidate.GroundingMetadata.Chunks))
	for i, chunk := range candidate.GroundingMetadata.Chunks {
		if chunk.Web.URI == "" {
			continue
		}
		// A grounded model answer is not a quote from each individual result.
		// Preserve only the actual URL/title citations here; page content and
		// hashes are recorded later by the content-fetch provider.
		results = append(results, SearchResult{Query: request.Query, Provider: p.Name(), Title: chunk.Web.Title, URL: chunk.Web.URI, RetrievedAt: time.Now().UTC(), CitationID: fmt.Sprintf("gemini-%d", i+1), SourceType: "grounded-web"})
	}
	return SearchResponse{Provider: p.Name(), Results: results, RetrievedAt: time.Now().UTC()}, nil
}

// ResolveGeminiFreeTierSearchModels restricts Google Search grounding to the
// two Gemini 2.5 models whose Standard free tier currently includes it. The
// caller must explicitly confirm that this AI Studio project has access to
// legacy 2.5 models and that no billing route may be used. The preferred order
// is Flash-Lite then Flash; the latter is a fallback if a project has access to
// Flash but not Flash-Lite. Gemini 3.5 Flash-Lite supports search grounding,
// but Google's pricing table marks grounding unavailable on its free tier.
func ResolveGeminiFreeTierSearchModels(getenv func(string) string) (models []string, enabled bool) {
	if getenv == nil {
		return []string{"gemini-2.5-flash-lite"}, false
	}
	configured := strings.TrimSpace(getenv("KAVACHFLOW_GEMINI_SEARCH_MODELS"))
	if single := strings.TrimSpace(getenv("KAVACHFLOW_GEMINI_SEARCH_MODEL")); single != "" {
		if single != "gemini-2.5-flash-lite" && single != "gemini-2.5-flash" {
			// An explicit unsupported/paid model override must never be silently
			// replaced by another provider model under a free-only policy.
			return []string{single}, false
		}
		configured = single
	}
	if configured == "" {
		configured = "gemini-2.5-flash-lite,gemini-2.5-flash"
	}
	seen := make(map[string]struct{})
	for _, model := range strings.Split(configured, ",") {
		model = strings.TrimSpace(model)
		if model != "gemini-2.5-flash-lite" && model != "gemini-2.5-flash" {
			continue
		}
		if _, exists := seen[model]; exists {
			continue
		}
		seen[model] = struct{}{}
		models = append(models, model)
	}
	if len(models) == 0 {
		models = []string{"gemini-2.5-flash-lite"}
	}
	enabled = strings.EqualFold(strings.TrimSpace(getenv("KAVACHFLOW_GEMINI_SEARCH_ENABLED")), "true") && strings.EqualFold(strings.TrimSpace(getenv("KAVACHFLOW_GEMINI_SEARCH_FREE_TIER_CONFIRMED")), "true")
	return models, enabled
}

// FreeTierGeminiSearchLimits caps local provider attempts for the Google Search
// grounding route. One Gemini request can fan out into multiple underlying
// Google Search queries, so the local value is deliberately conservative. It
// is not Google's query meter or a hard guarantee of remaining under 500 RPD.
func FreeTierGeminiSearchLimits(requestsPerMinute, requestsPerDay int) (int, int) {
	if requestsPerMinute <= 0 {
		requestsPerMinute = 10
	}
	if requestsPerMinute > 10 {
		requestsPerMinute = 10
	}
	if requestsPerDay <= 0 {
		requestsPerDay = 50
	}
	if requestsPerDay > 100 {
		requestsPerDay = 100
	}
	return requestsPerMinute, requestsPerDay
}
