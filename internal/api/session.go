package api

import (
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/auth"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

const ownerSessionCookie = "kavachflow_owner_session"
const secureOwnerSessionCookie = "__Host-kavachflow_owner_session"

func ownerSessionCookieFor(secure bool) string {
	if secure {
		return secureOwnerSessionCookie
	}
	return ownerSessionCookie
}

type passwordLoginInput struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) sessionLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if s.Sessions == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("owner session service is unavailable"))
		return
	}
	if s.OwnerUsername == "" || auth.ValidatePasswordHash(s.OwnerPasswordHash) != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("owner password authentication is not configured"))
		return
	}
	if s.PublicOrigin != "" {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && origin != s.PublicOrigin {
			writeErr(w, http.StatusForbidden, errors.New("login origin is not allowed"))
			return
		}
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		writeErr(w, http.StatusForbidden, errors.New("cross-site login requests are not allowed"))
		return
	}
	ip := sessionLoginClientIP(r)
	if s.LoginLimiter != nil {
		allowed, retry := s.LoginLimiter.Allow(ip)
		if !allowed {
			seconds := int(retry.Seconds()) + 1
			if seconds < 1 {
				seconds = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			writeErr(w, http.StatusTooManyRequests, errors.New("too many login attempts; try again later"))
			return
		}
	}
	var input passwordLoginInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("invalid login request"))
		return
	}
	username := strings.TrimSpace(input.Username)
	if len(username) > 128 || len(input.Password) > 1024 {
		writeErr(w, http.StatusBadRequest, errors.New("username or password exceeds the allowed length"))
		return
	}
	userOK := len(username) == len(s.OwnerUsername) && subtle.ConstantTimeCompare([]byte(username), []byte(s.OwnerUsername)) == 1
	passwordOK := auth.VerifyPasswordHash(s.OwnerPasswordHash, input.Password)
	if !userOK || !passwordOK {
		writeErr(w, http.StatusUnauthorized, errors.New("username or password is incorrect"))
		return
	}
	rawSession, session, err := s.Sessions.Issue(r.Context(), "owner:"+s.OwnerUsername, time.Now().UTC().Add(8*time.Hour))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("could not create owner session"))
		return
	}
	if err := s.Store.AppendAuditContext(r.Context(), platform.AuditEvent{Actor: "owner:" + s.OwnerUsername, Action: "owner.session.created", Decision: "allow", Result: "password-authenticated"}); err != nil {
		_ = s.Sessions.Revoke(r.Context(), rawSession)
		writeErr(w, http.StatusServiceUnavailable, errors.New("could not persist owner login audit"))
		return
	}
	setOwnerSessionCookie(w, rawSession, session.ExpiresAt, s.SecureCookies)
	write(w, http.StatusOK, map[string]any{"authenticated": true, "subject": session.Subject, "csrf_token": session.CSRFToken, "expires_at": session.ExpiresAt})
}

func sessionLoginClientIP(r *http.Request) string {
	// The API is loopback-bound behind the configured Nginx proxy. Trust
	// X-Real-IP only when the immediate peer itself is loopback.
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		if parsed := net.ParseIP(peer); parsed != nil && parsed.IsLoopback() {
			forwarded := strings.TrimSpace(r.Header.Get("X-Real-IP"))
			if ip := net.ParseIP(forwarded); ip != nil {
				return ip.String()
			}
		}
	}
	return clientIP(r)
}

func (s *Server) sessionStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	secure := s.SecureCookies
	cookie, err := r.Cookie(ownerSessionCookieFor(secure))
	if err != nil || s.Sessions == nil {
		write(w, http.StatusOK, map[string]any{"authenticated": false})
		return
	}
	session, found, err := s.Sessions.Lookup(r.Context(), cookie.Value)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("owner session service is unavailable"))
		return
	}
	if !found {
		clearOwnerSessionCookie(w, secure)
		write(w, http.StatusOK, map[string]any{"authenticated": false})
		return
	}
	write(w, http.StatusOK, map[string]any{"authenticated": true, "subject": session.Subject, "csrf_token": session.CSRFToken, "expires_at": session.ExpiresAt})
}

func (s *Server) sessionLogout(w http.ResponseWriter, r *http.Request) {
	secure := s.SecureCookies
	if cookie, err := r.Cookie(ownerSessionCookieFor(secure)); err == nil && s.Sessions != nil {
		session, found, lookupErr := s.Sessions.Lookup(r.Context(), cookie.Value)
		if lookupErr != nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("could not read owner session"))
			return
		}
		if err := s.Sessions.Revoke(r.Context(), cookie.Value); err != nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("could not revoke owner session"))
			return
		}
		if found {
			if err := s.Store.AppendAuditContext(r.Context(), platform.AuditEvent{Actor: session.Subject, Action: "owner.session.revoked", Decision: "allow", Result: "logout"}); err != nil {
				clearOwnerSessionCookie(w, secure)
				writeErr(w, http.StatusServiceUnavailable, errors.New("session revoked but logout audit persistence failed"))
				return
			}
		}
	}
	clearOwnerSessionCookie(w, secure)
	w.WriteHeader(http.StatusNoContent)
}

func setOwnerSessionCookie(w http.ResponseWriter, value string, expires time.Time, secure bool) {
	maxAge := int(time.Until(expires).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{Name: ownerSessionCookieFor(secure), Value: value, Path: "/", Expires: expires, MaxAge: maxAge, HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode})
}

func clearOwnerSessionCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: ownerSessionCookieFor(secure), Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode})
}

func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func IsValidHTTPSOrigin(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil || value != strings.TrimSpace(value) || strings.ContainsAny(value, "?#") || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" && parsed.Path != "/" {
		return false
	}
	return true
}
