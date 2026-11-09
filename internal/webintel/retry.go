package webintel

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxRetryAfter = 7 * 24 * time.Hour

// HTTPStatusError preserves an upstream status and its bounded Retry-After
// guidance so queue consumers can avoid retry storms.
type HTTPStatusError struct {
	Provider string
	Status   int
	RetryAt  time.Time
	Message  string
}

func (e *HTTPStatusError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("%s returned HTTP %d", e.Provider, e.Status)
	}
	return fmt.Sprintf("%s returned HTTP %d: %s", e.Provider, e.Status, e.Message)
}

func (e *HTTPStatusError) RetryAfter() time.Duration {
	if e == nil || e.RetryAt.IsZero() {
		return 0
	}
	delay := time.Until(e.RetryAt)
	if delay <= 0 {
		return 0
	}
	if delay > maxRetryAfter {
		return maxRetryAfter
	}
	return delay
}

// NewHTTPStatusError turns an upstream response into a bounded, typed error.
func NewHTTPStatusError(provider string, response *http.Response, message string) error {
	if response == nil {
		return fmt.Errorf("%s returned an empty HTTP response", provider)
	}
	return &HTTPStatusError{
		Provider: provider,
		Status:   response.StatusCode,
		RetryAt:  retryAt(response.Header.Get("Retry-After"), time.Now()),
		Message:  strings.TrimSpace(message),
	}
}

func retryAt(value string, now time.Time) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return time.Time{}
		}
		if seconds > int64(maxRetryAfter/time.Second) {
			seconds = int64(maxRetryAfter / time.Second)
		}
		return now.Add(time.Duration(seconds) * time.Second)
	}
	when, err := http.ParseTime(value)
	if err != nil || !when.After(now) {
		return time.Time{}
	}
	if when.After(now.Add(maxRetryAfter)) {
		return now.Add(maxRetryAfter)
	}
	return when
}

type retryDelay interface {
	RetryAfter() time.Duration
}

// RetryDelay extracts retry guidance from wrapped provider or aggregate errors.
func RetryDelay(err error) time.Duration {
	var retryable retryDelay
	if !errors.As(err, &retryable) || retryable == nil {
		return 0
	}
	return retryable.RetryAfter()
}
