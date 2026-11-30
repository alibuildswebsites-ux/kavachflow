package agenttools

import (
	"strings"
	"testing"
)

func TestScrubActivityTextRedactsCredentialsAndNormalizesWhitespace(t *testing.T) {
	input := "Search API_KEY=abc123 and Authorization: Bearer super-secret\nthen password=hello-world"
	got := scrubActivityText(input, 400)
	for _, secret := range []string{"abc123", "super-secret", "hello-world"} {
		if strings.Contains(got, secret) {
			t.Fatalf("activity summary leaked %q: %s", secret, got)
		}
	}
	if strings.Contains(got, "\n") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("activity summary was not normalized/redacted: %q", got)
	}
	short := scrubActivityText("a long public query", 6)
	if len(short) <= 6 || !strings.HasSuffix(short, "…") {
		t.Fatalf("bounded summary = %q", short)
	}
}
