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
	"strconv"
	"strings"
	"time"
)

type ExaMCPConfig struct {
	Endpoint string
	Client   *http.Client
}

type ExaMCPProvider struct {
	endpoint string
	client   *http.Client
}

func NewExaMCPProvider(config ExaMCPConfig) *ExaMCPProvider {
	client := providerHTTPClient(config.Client)
	return &ExaMCPProvider{endpoint: config.Endpoint, client: client}
}

func (p *ExaMCPProvider) Name() string { return "exa-mcp" }

func (p *ExaMCPProvider) Health(context.Context) ProviderHealth {
	available := strings.TrimSpace(p.endpoint) != ""
	message := "anonymous hosted MCP; live availability is verified on request"
	if !available {
		message = "endpoint is not configured"
	}
	return ProviderHealth{
		Name:       p.Name(),
		Kind:       ProviderKindSearch,
		Available:  available,
		Configured: available,
		Message:    message,
		CheckedAt:  time.Now().UTC(),
	}
}

func (p *ExaMCPProvider) Search(ctx context.Context, request SearchRequest) (SearchResponse, error) {
	if strings.TrimSpace(p.endpoint) == "" {
		return SearchResponse{}, errors.New("exa MCP endpoint is not configured")
	}
	if strings.TrimSpace(request.Query) == "" {
		return SearchResponse{}, errors.New("query is required")
	}
	if request.MaxResults <= 0 {
		request.MaxResults = 5
	}

	client := &mcpHTTPClient{endpoint: p.endpoint, client: p.client}
	if err := client.initialize(ctx); err != nil {
		return SearchResponse{}, err
	}
	arguments := map[string]any{
		"query":      request.Query,
		"numResults": request.MaxResults,
	}
	if len(request.Domains) > 0 {
		arguments["includeDomains"] = request.Domains
	}
	result, err := client.callTool(ctx, "web_search_exa", arguments)
	if err != nil {
		return SearchResponse{}, err
	}
	results, err := parseExaResults(result, request.Query)
	if err != nil {
		return SearchResponse{}, err
	}
	return SearchResponse{Provider: p.Name(), Results: results, RetrievedAt: time.Now().UTC()}, nil
}

func (p *ExaMCPProvider) Fetch(ctx context.Context, request FetchRequest) (ContentResponse, error) {
	if strings.TrimSpace(p.endpoint) == "" {
		return ContentResponse{}, errors.New("exa MCP endpoint is not configured")
	}
	target, err := validatePublicURLContext(ctx, request.URL)
	if err != nil {
		return ContentResponse{}, err
	}
	client := &mcpHTTPClient{endpoint: p.endpoint, client: p.client}
	if err := client.initialize(ctx); err != nil {
		return ContentResponse{}, err
	}
	raw, err := client.callTool(ctx, "web_fetch_exa", map[string]any{"url": target.String()})
	if err != nil {
		return ContentResponse{}, err
	}
	content, err := parseExaFetch(raw)
	if err != nil {
		return ContentResponse{}, err
	}
	digest := sha256.Sum256([]byte(content))
	return ContentResponse{Provider: p.Name(), URL: target.String(), Content: content, ContentType: "text/markdown", ContentHash: hex.EncodeToString(digest[:]), RetrievedAt: time.Now().UTC()}, nil
}

func parseExaFetch(raw json.RawMessage) (string, error) {
	var envelope struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", fmt.Errorf("decode Exa fetch result: %w", err)
	}
	var parts []string
	for _, item := range envelope.Content {
		if item.Type == "text" && strings.TrimSpace(item.Text) != "" {
			parts = append(parts, item.Text)
		}
	}
	if len(parts) == 0 {
		return "", errors.New("Exa returned no page content")
	}
	return strings.Join(parts, "\n\n"), nil
}

type mcpHTTPClient struct {
	endpoint string
	client   *http.Client
	nextID   int
	session  string
}

type mcpRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type mcpResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (c *mcpHTTPClient) initialize(ctx context.Context) error {
	_, err := c.request(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]string{
			"name":    "kavachflow",
			"version": "0.1.0",
		},
	})
	if err != nil {
		return fmt.Errorf("exa MCP initialize: %w", err)
	}
	return nil
}

func (c *mcpHTTPClient) callTool(ctx context.Context, name string, arguments map[string]any) (json.RawMessage, error) {
	return c.request(ctx, "tools/call", map[string]any{"name": name, "arguments": arguments})
}

func (c *mcpHTTPClient) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.nextID++
	payload, err := json.Marshal(mcpRequest{JSONRPC: "2.0", ID: c.nextID, Method: method, Params: params})
	if err != nil {
		return nil, fmt.Errorf("marshal MCP request: %w", err)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create MCP request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json, text/event-stream")
	if c.session != "" {
		httpRequest.Header.Set("Mcp-Session-Id", c.session)
	}
	response, err := c.client.Do(httpRequest)
	if err != nil {
		return nil, fmt.Errorf("MCP request: %w", err)
	}
	defer response.Body.Close()
	if session := response.Header.Get("Mcp-Session-Id"); session != "" {
		c.session = session
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, NewHTTPStatusError("MCP", response, string(body))
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("read MCP response: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("MCP returned an empty response")
	}
	var decoded mcpResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("decode MCP response: %w", err)
	}
	if decoded.Error != nil {
		return nil, fmt.Errorf("MCP error %d: %s", decoded.Error.Code, decoded.Error.Message)
	}
	return decoded.Result, nil
}

func parseExaResults(raw json.RawMessage, query string) ([]SearchResult, error) {
	var envelope struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode Exa tool result: %w", err)
	}
	for _, item := range envelope.Content {
		if item.Type != "text" || strings.TrimSpace(item.Text) == "" {
			continue
		}
		if results := decodeExaText(item.Text, query); len(results) > 0 {
			return results, nil
		}
	}
	return nil, errors.New("Exa returned no structured search results")
}

func decodeExaText(text, query string) []SearchResult {
	var payload struct {
		Results []struct {
			Title         string    `json:"title"`
			URL           string    `json:"url"`
			Text          string    `json:"text"`
			Highlights    []string  `json:"highlights"`
			PublishedDate time.Time `json:"publishedDate"`
		} `json:"results"`
	}
	if json.Unmarshal([]byte(text), &payload) != nil {
		return nil
	}
	results := make([]SearchResult, 0, len(payload.Results))
	for index, item := range payload.Results {
		if item.URL == "" {
			continue
		}
		snippet := item.Text
		if len(item.Highlights) > 0 {
			snippet = strings.Join(item.Highlights, " ")
		}
		results = append(results, SearchResult{
			Query:         query,
			Provider:      "exa-mcp",
			Title:         item.Title,
			URL:           item.URL,
			Snippet:       snippet,
			ExtractedText: item.Text,
			PublishedAt:   item.PublishedDate,
			RetrievedAt:   time.Now().UTC(),
			CitationID:    "exa-" + strconv.Itoa(index+1),
			SourceType:    "web",
		})
	}
	return results
}
