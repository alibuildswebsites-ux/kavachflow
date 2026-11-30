package webintel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExaMCPProviderSearchUsesStreamableHTTPAndCurrentToolSchema(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			t.Errorf("request method/Accept = %s / %q", r.Method, r.Header.Get("Accept"))
		}
		var message struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if got := r.Header.Get("Mcp-Session-Id"); requests.Load() > 0 && got != "test-session" {
			t.Errorf("session header = %q, want test-session", got)
		}
		step := requests.Add(1)
		switch message.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "test-session")
			writeMCPSSEResult(w, message.ID, map[string]any{"protocolVersion": "2024-11-05"})
		case "notifications/initialized":
			if len(message.ID) != 0 {
				t.Errorf("notification unexpectedly has id %s", message.ID)
			}
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			writeMCPSSEResult(w, message.ID, map[string]any{"tools": []any{map[string]any{"name": "web_search_exa"}, map[string]any{"name": "web_fetch_exa"}}})
		case "tools/call":
			var params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(message.Params, &params); err != nil {
				t.Errorf("decode tool params: %v", err)
			}
			if params.Name != "web_search_exa" {
				t.Errorf("tool name = %q", params.Name)
			}
			if _, ok := params.Arguments["objective"].(string); !ok {
				t.Errorf("objective missing from Exa search arguments: %#v", params.Arguments)
			}
			if _, ok := params.Arguments["includeDomains"]; ok {
				t.Errorf("unsupported includeDomains argument was sent: %#v", params.Arguments)
			}
			if params.Arguments["query"] != "RAG prompt injection site:owasp.org" {
				t.Errorf("query = %#v", params.Arguments["query"])
			}
			if params.Arguments["numResults"] != float64(2) {
				t.Errorf("numResults = %#v", params.Arguments["numResults"])
			}
			text, _ := json.Marshal(map[string]any{"results": []any{map[string]any{"title": "OWASP prompt injection", "url": "https://owasp.org/example", "text": "Primary source excerpt", "publishedDate": "2025-01-02T00:00:00Z"}}})
			writeMCPSSEResult(w, message.ID, map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}})
		default:
			t.Errorf("unexpected MCP method %q at request %d", message.Method, step)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	provider := NewExaMCPProvider(ExaMCPConfig{Endpoint: server.URL, Client: server.Client()})
	response, err := provider.Search(context.Background(), SearchRequest{Query: "RAG prompt injection", MaxResults: 2, Domains: []string{"https://owasp.org/"}})
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 4 {
		t.Fatalf("request sequence length = %d, want initialize, initialized, tools/list and tools/call", requests.Load())
	}
	if response.Provider != "exa-mcp" || len(response.Results) != 1 {
		t.Fatalf("response = %+v", response)
	}
	result := response.Results[0]
	if result.Title != "OWASP prompt injection" || result.URL != "https://owasp.org/example" || result.ExtractedText != "Primary source excerpt" || result.PublishedAt.IsZero() {
		t.Fatalf("search result = %+v", result)
	}
}

func TestDecodeMCPResponseSupportsJSONAndRejectsWrongIDs(t *testing.T) {
	for _, tc := range []struct {
		name        string
		body        string
		contentType string
		wantErr     bool
	}{
		{name: "json", body: `{"jsonrpc":"2.0","id":7,"result":{"ok":true}}`, contentType: "application/json"},
		{name: "sse", body: "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"ok\":true}}\n\n", contentType: "text/event-stream"},
		{name: "wrong id", body: `{"jsonrpc":"2.0","id":8,"result":{"ok":true}}`, contentType: "application/json", wantErr: true},
		{name: "broken sse", body: "event: message\ndata: not-json\n\n", contentType: "text/event-stream", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeMCPResponse([]byte(tc.body), tc.contentType, 7)
			if (err != nil) != tc.wantErr {
				t.Fatalf("response=%+v err=%v", got, err)
			}
		})
	}
}

func TestParseExaFetchHandlesToolErrorsAndContent(t *testing.T) {
	got, err := parseExaFetch(json.RawMessage(`{"content":[{"type":"text","text":"Fetched page body"}]}`))
	if err != nil || got != "Fetched page body" {
		t.Fatalf("content=%q err=%v", got, err)
	}
	if _, err := parseExaFetch(json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"upstream denied"}]}`)); err == nil || !strings.Contains(err.Error(), "upstream denied") {
		t.Fatalf("tool error was not surfaced: %v", err)
	}
}

func TestExaMCPRemoteLive(t *testing.T) {
	if os.Getenv("KAVACHFLOW_EXA_LIVE_TEST") != "1" {
		t.Skip("set KAVACHFLOW_EXA_LIVE_TEST=1 to exercise the hosted Exa endpoint")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	provider := NewExaMCPProvider(ExaMCPConfig{Endpoint: "https://mcp.exa.ai/mcp", Client: &http.Client{Timeout: 40 * time.Second}})
	response, err := provider.Search(ctx, SearchRequest{Query: "OWASP LLM prompt injection official guidance", MaxResults: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) == 0 {
		t.Fatal("live Exa search returned no results")
	}
	for _, result := range response.Results {
		if result.URL == "" || result.Title == "" {
			t.Errorf("live Exa result lacks a title or URL: %+v", result)
		}
	}
	fetched, err := provider.Fetch(ctx, FetchRequest{URL: "https://genai.owasp.org/llmrisk/llm01-prompt-injection/"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(fetched.Content), "prompt injection") || fetched.ContentHash == "" {
		t.Fatalf("live Exa fetch returned unexpected content or no hash: bytes=%d", len(fetched.Content))
	}
}

func writeMCPSSEResult(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "text/event-stream")
	encoded, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", encoded)
}

func TestDecodeExaFormattedTextSearchResults(t *testing.T) {
	formatted := "Title: OWASP LLM01 Prompt Injection\nURL: https://genai.owasp.org/llmrisk/llm01-prompt-injection/\nPublished: N/A\nAuthor: OWASP\nHighlights:\nPrompt injection can affect tool use and retrieved content.\n\nTitle: Second source\nURL: https://owasp.org/second\nPublished: 2025-02-03\nHighlights:\nSecond source excerpt."
	got := decodeExaText(formatted, "prompt injection")
	if len(got) != 2 {
		t.Fatalf("parsed %d results: %+v", len(got), got)
	}
	if got[0].Title != "OWASP LLM01 Prompt Injection" || !strings.Contains(got[0].ExtractedText, "retrieved content") || !got[0].PublishedAt.IsZero() {
		t.Fatalf("first result = %+v", got[0])
	}
	if got[1].Title != "Second source" || got[1].PublishedAt.Format("2006-01-02") != "2025-02-03" {
		t.Fatalf("second result = %+v", got[1])
	}
}
