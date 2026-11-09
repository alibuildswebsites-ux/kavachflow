package webintel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type JinaSearchProvider struct {
	endpoint string
	apiKey   string
	client   *http.Client
}

func NewJinaSearchProvider(apiKey string, client *http.Client) *JinaSearchProvider {
	client = providerHTTPClient(client)
	return &JinaSearchProvider{endpoint: "https://s.jina.ai/", apiKey: apiKey, client: client}
}
func (p *JinaSearchProvider) Name() string { return "jina-search" }
func (p *JinaSearchProvider) Health(context.Context) ProviderHealth {
	configured := strings.TrimSpace(p.apiKey) != ""
	message := "free API key required; provider is optional"
	if !configured {
		message = "not configured; no key is required for the base installation"
	}
	return ProviderHealth{Name: p.Name(), Kind: ProviderKindSearch, Available: configured, Configured: configured, Message: message, CheckedAt: time.Now().UTC()}
}
func (p *JinaSearchProvider) Search(ctx context.Context, request SearchRequest) (SearchResponse, error) {
	if strings.TrimSpace(p.apiKey) == "" {
		return SearchResponse{}, errors.New("Jina Search API key is not configured")
	}
	if strings.TrimSpace(request.Query) == "" {
		return SearchResponse{}, errors.New("query is required")
	}
	u, _ := url.Parse(p.endpoint)
	values := u.Query()
	values.Set("q", request.Query)
	u.RawQuery = values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return SearchResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("Jina Search request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return SearchResponse{}, NewHTTPStatusError("Jina Search", resp, string(body))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return SearchResponse{}, err
	}
	var payload struct {
		Data []struct {
			Title         string    `json:"title"`
			URL           string    `json:"url"`
			Description   string    `json:"description"`
			Content       string    `json:"content"`
			PublishedTime time.Time `json:"publishedTime"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return SearchResponse{}, fmt.Errorf("decode Jina Search response: %w", err)
	}
	max := request.MaxResults
	if max <= 0 {
		max = 5
	}
	results := make([]SearchResult, 0, min(max, len(payload.Data)))
	for i, item := range payload.Data {
		if i >= max || item.URL == "" {
			break
		}
		digest := sha256.Sum256([]byte(item.Content))
		results = append(results, SearchResult{Query: request.Query, Provider: p.Name(), Title: item.Title, URL: item.URL, Snippet: item.Description, ExtractedText: item.Content, PublishedAt: item.PublishedTime, RetrievedAt: time.Now().UTC(), CitationID: "jina-" + strconv.Itoa(i+1), ContentHash: hex.EncodeToString(digest[:]), SourceType: "web"})
	}
	return SearchResponse{Provider: p.Name(), Results: results, RetrievedAt: time.Now().UTC()}, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
