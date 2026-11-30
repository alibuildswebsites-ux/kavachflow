package webintel

import (
	"bufio"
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
	if err := client.requireTool(ctx, "web_search_exa"); err != nil {
		return SearchResponse{}, err
	}
	query := strings.TrimSpace(request.Query)
	objective := "Find authoritative, current sources relevant to this query. Prioritize primary sources, standards bodies, official documentation and peer-reviewed research. Return the publication date, canonical URL and concise evidence; do not invent findings or metrics."
	if len(request.Domains) > 0 {
		query += " " + strings.Join(domainSearchTerms(request.Domains), " ")
		objective += " Restrict results to these domains: " + strings.Join(request.Domains, ", ") + "."
	}
	arguments := map[string]any{
		"query":      query,
		"objective":  objective,
		"numResults": request.MaxResults,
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
	if err := client.requireTool(ctx, "web_fetch_exa"); err != nil {
		return ContentResponse{}, err
	}
	raw, err := client.callTool(ctx, "web_fetch_exa", map[string]any{"urls": []string{target.String()}})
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
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", fmt.Errorf("decode Exa fetch result: %w", err)
	}
	if envelope.IsError {
		return "", fmt.Errorf("Exa fetch tool failed: %s", exaContentText(envelope.Content))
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
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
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
	if err := c.notify(ctx, "notifications/initialized", nil); err != nil {
		return fmt.Errorf("exa MCP initialized notification: %w", err)
	}
	return nil
}

func (c *mcpHTTPClient) requireTool(ctx context.Context, name string) error {
	raw, err := c.request(ctx, "tools/list", map[string]any{})
	if err != nil {
		return fmt.Errorf("list Exa MCP tools: %w", err)
	}
	var response struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return fmt.Errorf("decode Exa MCP tool list: %w", err)
	}
	for _, item := range response.Tools {
		if item.Name == name {
			return nil
		}
	}
	return fmt.Errorf("Exa MCP server does not advertise required tool %q", name)
}

func (c *mcpHTTPClient) callTool(ctx context.Context, name string, arguments map[string]any) (json.RawMessage, error) {
	return c.request(ctx, "tools/call", map[string]any{"name": name, "arguments": arguments})
}

func (c *mcpHTTPClient) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.nextID++
	id := c.nextID
	decoded, err := c.send(ctx, mcpRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}, &id)
	if err != nil {
		return nil, err
	}
	if decoded.Error != nil {
		return nil, fmt.Errorf("MCP error %d: %s", decoded.Error.Code, decoded.Error.Message)
	}
	if len(decoded.Result) == 0 {
		return nil, errors.New("MCP response has no result")
	}
	return decoded.Result, nil
}

func (c *mcpHTTPClient) notify(ctx context.Context, method string, params any) error {
	_, err := c.send(ctx, mcpRequest{JSONRPC: "2.0", Method: method, Params: params}, nil)
	return err
}

func (c *mcpHTTPClient) send(ctx context.Context, message mcpRequest, expectedID *int) (mcpResponse, error) {
	payload, err := json.Marshal(message)
	if err != nil {
		return mcpResponse{}, fmt.Errorf("marshal MCP request: %w", err)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return mcpResponse{}, fmt.Errorf("create MCP request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json, text/event-stream")
	if c.session != "" {
		httpRequest.Header.Set("Mcp-Session-Id", c.session)
	}
	response, err := c.client.Do(httpRequest)
	if err != nil {
		return mcpResponse{}, fmt.Errorf("MCP request: %w", err)
	}
	defer response.Body.Close()
	if session := response.Header.Get("Mcp-Session-Id"); session != "" {
		c.session = session
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return mcpResponse{}, NewHTTPStatusError("MCP", response, string(body))
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return mcpResponse{}, fmt.Errorf("read MCP response: %w", err)
	}
	if expectedID == nil {
		// MCP notifications have no JSON-RPC response; HTTP 202 is the normal
		// acknowledgement for Streamable HTTP.
		return mcpResponse{}, nil
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return mcpResponse{}, errors.New("MCP returned an empty response")
	}
	decoded, err := decodeMCPResponse(body, response.Header.Get("Content-Type"), *expectedID)
	if err != nil {
		return mcpResponse{}, err
	}
	return decoded, nil
}

func decodeMCPResponse(body []byte, contentType string, expectedID int) (mcpResponse, error) {
	var messages [][]byte
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") || bytes.HasPrefix(bytes.TrimSpace(body), []byte("event:")) || bytes.HasPrefix(bytes.TrimSpace(body), []byte("data:")) {
		var err error
		messages, err = parseMCPSSE(body)
		if err != nil {
			return mcpResponse{}, err
		}
	} else {
		messages = [][]byte{body}
	}
	for _, message := range messages {
		var decoded mcpResponse
		if err := json.Unmarshal(message, &decoded); err != nil {
			return mcpResponse{}, fmt.Errorf("decode MCP JSON-RPC message: %w", err)
		}
		if len(decoded.ID) == 0 || bytes.Equal(bytes.TrimSpace(decoded.ID), []byte("null")) {
			continue
		}
		var actualID int
		if err := json.Unmarshal(decoded.ID, &actualID); err != nil || actualID != expectedID {
			continue
		}
		if decoded.Error == nil && len(decoded.Result) == 0 {
			return mcpResponse{}, errors.New("MCP JSON-RPC response contains neither result nor error")
		}
		return decoded, nil
	}
	return mcpResponse{}, fmt.Errorf("MCP response did not contain JSON-RPC id %d", expectedID)
}

func parseMCPSSE(body []byte) ([][]byte, error) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 1024), 8<<20)
	var messages [][]byte
	var data []string
	flush := func() {
		if len(data) > 0 {
			messages = append(messages, []byte(strings.Join(data, "\n")))
			data = nil
		}
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			data = append(data, strings.TrimPrefix(value, " "))
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read MCP SSE stream: %w", err)
	}
	flush()
	if len(messages) == 0 {
		return nil, errors.New("MCP SSE response contained no data event")
	}
	return messages, nil
}

func domainSearchTerms(domains []string) []string {
	terms := make([]string, 0, len(domains))
	for _, domain := range domains {
		domain = strings.TrimSpace(domain)
		domain = strings.TrimPrefix(domain, "https://")
		domain = strings.TrimPrefix(domain, "http://")
		domain = strings.Trim(domain, "/")
		if domain != "" && !strings.ContainsAny(domain, " /\\") {
			terms = append(terms, "site:"+domain)
		}
	}
	return terms
}

func exaContentText(content []struct {
	Type string `json:"type"`
	Text string `json:"text"`
}) string {
	var parts []string
	for _, item := range content {
		if item.Type == "text" && strings.TrimSpace(item.Text) != "" {
			parts = append(parts, strings.TrimSpace(item.Text))
		}
	}
	return strings.Join(parts, "; ")
}

func parseExaResults(raw json.RawMessage, query string) ([]SearchResult, error) {
	var envelope struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode Exa tool result: %w", err)
	}
	if envelope.IsError {
		return nil, fmt.Errorf("Exa search tool failed: %s", exaContentText(envelope.Content))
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
	if err := json.Unmarshal([]byte(text), &payload); err == nil && len(payload.Results) > 0 {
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
				Query: query, Provider: "exa-mcp", Title: item.Title, URL: item.URL,
				Snippet: snippet, ExtractedText: item.Text, PublishedAt: item.PublishedDate,
				RetrievedAt: time.Now().UTC(), CitationID: "exa-" + strconv.Itoa(index+1), SourceType: "web",
			})
		}
		return results
	}
	return decodeExaFormattedText(text, query)
}

// Exa's hosted MCP tool currently renders search results as a human-readable
// text block rather than the JSON result object returned by some Exa clients.
// Parse the stable Title/URL/Published/Highlights labels without assuming that
// a publication date is always available.
func decodeExaFormattedText(text, query string) []SearchResult {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "Title:") {
		return nil
	}
	blocks := strings.Split(text, "\n\nTitle: ")
	results := make([]SearchResult, 0, len(blocks))
	for index, block := range blocks {
		if index > 0 {
			block = "Title: " + block
		}
		title := exaFieldLine(block, "Title:")
		pageURL := exaFieldLine(block, "URL:")
		if title == "" || pageURL == "" {
			continue
		}
		passage := ""
		if marker := strings.Index(block, "\nHighlights:"); marker >= 0 {
			passage = strings.TrimSpace(block[marker+len("\nHighlights:"):])
		}
		published := parseExaPublishedDate(exaFieldLine(block, "Published:"))
		results = append(results, SearchResult{
			Query: query, Provider: "exa-mcp", Title: title, URL: pageURL,
			Snippet: passage, ExtractedText: passage, PublishedAt: published,
			RetrievedAt: time.Now().UTC(), CitationID: "exa-" + strconv.Itoa(len(results)+1), SourceType: "web",
		})
	}
	return results
}

func exaFieldLine(block, label string) string {
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, label) {
			return strings.TrimSpace(strings.TrimPrefix(line, label))
		}
	}
	return ""
}

func parseExaPublishedDate(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "N/A") || strings.EqualFold(value, "unknown") {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "January 2, 2006", "Jan 2, 2006", "2006-01-02"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed
		}
	}
	return time.Time{}
}
