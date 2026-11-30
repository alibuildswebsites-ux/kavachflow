package agenttools

import (
	"regexp"
	"strings"
)

var (
	activitySecretPattern     = regexp.MustCompile(`(?i)(api[_-]?key|access[_-]?token|refresh[_-]?token|token|password|secret|client[_-]?secret)\s*[:=]\s*["']?[^"'\s,;]+`)
	activityBearerPattern     = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/-]+=*`)
	activityAuthHeaderPattern = regexp.MustCompile(`(?i)Authorization\s*[:=]\s*[^\r\n,;]+`)
)

func scrubActivityText(value string, max int) string {
	value = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, value)
	value = activityAuthHeaderPattern.ReplaceAllString(value, "Authorization: [REDACTED]")
	value = activityBearerPattern.ReplaceAllString(value, "Bearer [REDACTED]")
	value = activitySecretPattern.ReplaceAllString(value, "$1=[REDACTED]")
	value = strings.Join(strings.Fields(value), " ")
	if max > 0 && len(value) > max {
		value = value[:max] + "…"
	}
	return value
}
