package webintel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultMaxContentBytes int64 = 4 << 20

type JinaReaderConfig struct {
	BaseURL        string
	APIKey         string
	Client         *http.Client
	MaxContentSize int64
}

type JinaReaderProvider struct {
	baseURL        string
	apiKey         string
	client         *http.Client
	maxContentSize int64
}

func NewJinaReaderProvider(config JinaReaderConfig) *JinaReaderProvider {
	client := providerHTTPClient(config.Client)
	baseURL := config.BaseURL
	if baseURL == "" {
		baseURL = "https://r.jina.ai/"
	}
	if !strings.HasSuffix(baseURL, "/") {
		baseURL += "/"
	}
	maxSize := config.MaxContentSize
	if maxSize <= 0 {
		maxSize = defaultMaxContentBytes
	}
	return &JinaReaderProvider{baseURL: baseURL, apiKey: config.APIKey, client: client, maxContentSize: maxSize}
}

func (p *JinaReaderProvider) Name() string { return "jina-reader" }

func (p *JinaReaderProvider) Health(context.Context) ProviderHealth {
	return ProviderHealth{
		Name:       p.Name(),
		Kind:       ProviderKindContent,
		Available:  p.baseURL != "",
		Configured: true,
		Message:    "known-URL extraction; no API key required at lower limits",
		CheckedAt:  time.Now().UTC(),
	}
}

func (p *JinaReaderProvider) Fetch(ctx context.Context, request FetchRequest) (ContentResponse, error) {
	target, err := validatePublicURLContext(ctx, request.URL)
	if err != nil {
		return ContentResponse{}, err
	}

	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+target.String(), nil)
	if err != nil {
		return ContentResponse{}, fmt.Errorf("create jina request: %w", err)
	}
	httpRequest.Header.Set("Accept", "text/markdown")
	if p.apiKey != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	response, err := p.client.Do(httpRequest)
	if err != nil {
		return ContentResponse{}, fmt.Errorf("jina reader request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return ContentResponse{}, NewHTTPStatusError("Jina Reader", response, "")
	}

	content, err := io.ReadAll(io.LimitReader(response.Body, p.maxContentSize+1))
	if err != nil {
		return ContentResponse{}, fmt.Errorf("read jina response: %w", err)
	}
	if int64(len(content)) > p.maxContentSize {
		return ContentResponse{}, fmt.Errorf("jina response exceeds %d bytes", p.maxContentSize)
	}

	digest := sha256.Sum256(content)
	return ContentResponse{
		Provider:    p.Name(),
		URL:         target.String(),
		Content:     string(content),
		ContentType: response.Header.Get("Content-Type"),
		ContentHash: hex.EncodeToString(digest[:]),
		RetrievedAt: time.Now().UTC(),
	}, nil
}

func validatePublicURL(raw string) (*url.URL, error) {
	return parsePublicURL(raw)
}

func validatePublicURLContext(ctx context.Context, raw string) (*url.URL, error) {
	return validatePublicURLWithLookup(ctx, raw, net.DefaultResolver.LookupIP)
}

type ipLookupFunc func(context.Context, string, string) ([]net.IP, error)

func validatePublicURLWithLookup(ctx context.Context, raw string, lookup ipLookupFunc) (*url.URL, error) {
	parsed, err := parsePublicURL(raw)
	if err != nil {
		return nil, err
	}
	addresses, err := lookup(ctx, "ip", parsed.Hostname())
	if err != nil {
		return nil, fmt.Errorf("resolve URL host: %w", err)
	}
	if len(addresses) == 0 {
		return nil, errors.New("URL host resolved to no addresses")
	}
	for _, address := range addresses {
		if !isPublicAddress(address) {
			return nil, errors.New("URL resolves to a non-public network address")
		}
	}
	return parsed, nil
}

func isPublicAddress(address net.IP) bool {
	if address == nil || !address.IsGlobalUnicast() || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsUnspecified() || address.IsMulticast() {
		return false
	}
	if address.To4() == nil {
		// Global IPv6 unicast allocations are within 2000::/3. In addition to
		// Go's address predicates, reject translation, discard, transition, and
		// documentation ranges listed by IANA; translation prefixes can route
		// an embedded private IPv4 address despite appearing globally scoped.
		_, globalIPv6, _ := net.ParseCIDR("2000::/3")
		if !globalIPv6.Contains(address) {
			return false
		}
	}
	blocked := []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32",
		"2002::/16", "3fff::/20", "fec0::/10",
	}
	for _, rawPrefix := range blocked {
		_, prefix, err := net.ParseCIDR(rawPrefix)
		if err == nil && prefix.Contains(address) {
			return false
		}
	}
	return true
}

func parsePublicURL(raw string) (*url.URL, error) {
	parsed, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("only http and https URLs are allowed")
	}
	if parsed.Hostname() == "" {
		return nil, errors.New("URL host is required")
	}
	if parsed.User != nil {
		return nil, errors.New("URL userinfo is not allowed")
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "localhost" || host == "metadata.google.internal" || strings.HasSuffix(host, ".local") {
		return nil, errors.New("local and metadata hosts are blocked")
	}
	if ip := net.ParseIP(host); ip != nil && !isPublicAddress(ip) {
		return nil, errors.New("non-public network addresses are blocked")
	}
	return parsed, nil
}
