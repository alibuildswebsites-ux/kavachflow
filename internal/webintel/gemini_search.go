package webintel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
func (p *GeminiSearchProvider) Name() string { return "gemini-search-grounding" }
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
	var answer strings.Builder
	for _, part := range candidate.Content.Parts {
		answer.WriteString(part.Text)
	}
	results := make([]SearchResult, 0, len(candidate.GroundingMetadata.Chunks))
	for i, chunk := range candidate.GroundingMetadata.Chunks {
		if chunk.Web.URI == "" {
			continue
		}
		digest := sha256.Sum256([]byte(answer.String()))
		results = append(results, SearchResult{Query: request.Query, Provider: p.Name(), Title: chunk.Web.Title, URL: chunk.Web.URI, Snippet: answer.String(), RetrievedAt: time.Now().UTC(), CitationID: fmt.Sprintf("gemini-%d", i+1), ContentHash: hex.EncodeToString(digest[:]), SourceType: "grounded-web"})
	}
	return SearchResponse{Provider: p.Name(), Results: results, RetrievedAt: time.Now().UTC()}, nil
}
