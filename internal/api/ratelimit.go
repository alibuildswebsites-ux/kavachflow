package api

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

type rateEntry struct {
	started time.Time
	count   int
}
type RateLimiter struct {
	mu         sync.Mutex
	limit      int
	window     time.Duration
	maxClients int
	clients    map[string]rateEntry
}

func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	if limit <= 0 {
		limit = 60
	}
	if window <= 0 {
		window = time.Minute
	}
	return &RateLimiter{limit: limit, window: window, maxClients: 10000, clients: map[string]rateEntry{}}
}
func (l *RateLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	entry, exists := l.clients[key]
	if !exists && len(l.clients) >= l.maxClients {
		for client, old := range l.clients {
			if now.Sub(old.started) >= l.window {
				delete(l.clients, client)
			}
		}
		if len(l.clients) >= l.maxClients {
			return false, l.window
		}
	}
	if entry.started.IsZero() || now.Sub(entry.started) >= l.window {
		l.clients[key] = rateEntry{started: now, count: 1}
		return true, 0
	}
	if entry.count >= l.limit {
		return false, l.window - now.Sub(entry.started)
	}
	entry.count++
	l.clients[key] = entry
	return true, 0
}
func WithRateLimit(next http.Handler, limiter *RateLimiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if limiter == nil {
			next.ServeHTTP(w, r)
			return
		}
		key := clientIP(r)
		allowed, retry := limiter.Allow(key)
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}
