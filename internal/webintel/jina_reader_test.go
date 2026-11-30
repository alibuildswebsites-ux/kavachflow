package webintel

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestValidatePublicURL(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "https", input: "https://example.com/docs", wantErr: false},
		{name: "http", input: "http://example.com", wantErr: false},
		{name: "javascript", input: "javascript:alert(1)", wantErr: true},
		{name: "missing host", input: "https:///path", wantErr: true},
		{name: "empty", input: "", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := validatePublicURL(test.input)
			if (err != nil) != test.wantErr {
				t.Fatalf("validatePublicURL(%q) error = %v, wantErr %v", test.input, err, test.wantErr)
			}
		})
	}
}

func TestJinaReaderRejectsPrivateURL(t *testing.T) {
	provider := NewJinaReaderProvider(JinaReaderConfig{BaseURL: "https://reader.example/"})
	for _, raw := range []string{"http://127.0.0.1/admin", "http://169.254.169.254/latest/meta-data", "http://localhost/", "http://localhost./", "http://metadata.google.internal./"} {
		if _, err := provider.Fetch(context.Background(), FetchRequest{URL: raw}); err == nil {
			t.Fatalf("private URL %q was accepted", raw)
		}
	}
}

func TestURLDNSValidationRejectsReservedRanges(t *testing.T) {
	for _, raw := range []string{"100.64.0.1", "192.0.2.1", "198.18.0.1", "2001:db8::1", "::ffff:127.0.0.1", "64:ff9b::808:808", "64:ff9b:1::808:808", "100::1", "3fff::1", "4000::1"} {
		t.Run(raw, func(t *testing.T) {
			_, err := validatePublicURLWithLookup(context.Background(), "https://rebind.example/", func(context.Context, string, string) ([]net.IP, error) {
				return []net.IP{net.ParseIP(raw)}, nil
			})
			if err == nil {
				t.Fatalf("DNS result %s was accepted", raw)
			}
		})
	}
	_, err := validatePublicURLWithLookup(context.Background(), "https://public.example/", func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("8.8.8.8")}, nil
	})
	if err != nil {
		t.Fatalf("public DNS result rejected: %v", err)
	}
}

type redirectRoundTripper struct{}

func (redirectRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"http://127.0.0.1/admin"}}, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
}

func TestProviderHTTPClientDoesNotFollowRedirects(t *testing.T) {
	client := providerHTTPClient(&http.Client{Transport: redirectRoundTripper{}})
	request, err := http.NewRequest(http.MethodGet, "https://provider.example/", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want %d", response.StatusCode, http.StatusFound)
	}
}
