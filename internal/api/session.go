package api

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kavachflow/kavachflow/internal/auth"
	"github.com/kavachflow/kavachflow/internal/platform"
)

const ownerSessionCookie = "kavachflow_owner_session"
const oidcStateCookie = "kavachflow_oidc_state"
const secureOwnerSessionCookie = "__Host-kavachflow_owner_session"
const secureOIDCStateCookie = "__Host-kavachflow_oidc_state"

func ownerSessionCookieFor(secure bool) string {
	if secure {
		return secureOwnerSessionCookie
	}
	return ownerSessionCookie
}

func oidcStateCookieFor(secure bool) string {
	if secure {
		return secureOIDCStateCookie
	}
	return oidcStateCookie
}

func (s *Server) sessionLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	if s.Sessions == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("owner session service is unavailable"))
		return
	}
	if s.Environment == "development" && s.AllowDevelopmentSessions && s.OIDCLogin == nil {
		s.issueSessionAndRedirect(w, r, "owner", time.Now().UTC().Add(8*time.Hour), "", "")
		return
	}
	if s.OIDCLogin == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("OIDC authorization-code login is not configured"))
		return
	}
	authorizationURL, state, err := s.OIDCLogin.BeginAuthorization(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("could not start owner identity-provider login"))
		return
	}
	setOIDCStateCookie(w, state, s.Environment == "production")
	http.Redirect(w, r, authorizationURL, http.StatusFound)
}

func (s *Server) sessionCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	secure := s.Environment == "production"
	stateCookie, err := r.Cookie(oidcStateCookieFor(secure))
	if err != nil || s.OIDCLogin == nil || s.OIDC == nil || s.Sessions == nil {
		clearOIDCStateCookie(w, secure)
		writeErr(w, http.StatusUnauthorized, errors.New("identity-provider login could not be completed"))
		return
	}
	query := r.URL.Query()
	states := query["state"]
	if len(states) != 1 || len(states[0]) != len(stateCookie.Value) || subtle.ConstantTimeCompare([]byte(states[0]), []byte(stateCookie.Value)) != 1 {
		clearOIDCStateCookie(w, secure)
		writeErr(w, http.StatusUnauthorized, errors.New("identity-provider login state did not match"))
		return
	}
	if len(query["error"]) > 1 {
		clearOIDCStateCookie(w, secure)
		writeErr(w, http.StatusUnauthorized, errors.New("identity-provider callback was invalid"))
		return
	}
	if query.Get("error") != "" {
		clearOIDCStateCookie(w, secure)
		writeErr(w, http.StatusUnauthorized, errors.New("identity-provider login was denied"))
		return
	}
	codes := query["code"]
	if len(codes) != 1 || codes[0] == "" || len(query["iss"]) > 1 {
		clearOIDCStateCookie(w, secure)
		writeErr(w, http.StatusUnauthorized, errors.New("identity-provider callback was invalid"))
		return
	}
	idToken, nonce, err := s.OIDCLogin.Exchange(r.Context(), codes[0], states[0], stateCookie.Value)
	clearOIDCStateCookie(w, secure)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, errors.New("identity-provider login could not be validated"))
		return
	}
	if responseIssuer := query.Get("iss"); responseIssuer != "" && responseIssuer != s.OIDCLogin.Issuer() {
		writeErr(w, http.StatusUnauthorized, errors.New("identity-provider issuer did not match the configured provider"))
		return
	}
	claims, err := s.OIDC.VerifyWithNonce(r.Context(), idToken, nonce)
	if err != nil || s.RequiredMFAClaim != "" && !auth.HasClaimValue(claims, s.RequiredMFAClaim, s.RequiredMFAValue) {
		writeErr(w, http.StatusUnauthorized, errors.New("owner identity or required multi-factor assurance is invalid"))
		return
	}
	s.issueSessionAndRedirect(w, r, claims.Subject, claims.ExpiresAt, s.RequiredMFAClaim, s.RequiredMFAValue)
}

func (s *Server) issueSessionAndRedirect(w http.ResponseWriter, r *http.Request, subject string, expires time.Time, mfaClaim, mfaValue string) {
	rawSession, session, err := s.Sessions.IssueWithAssurance(r.Context(), subject, expires, mfaClaim, mfaValue)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("could not create owner session"))
		return
	}
	if err := s.Store.AppendAuditContext(r.Context(), platform.AuditEvent{Actor: subject, Action: "owner.session.created", Decision: "allow", Result: "identity-validated"}); err != nil {
		_ = s.Sessions.Revoke(r.Context(), rawSession)
		writeErr(w, http.StatusServiceUnavailable, errors.New("could not persist owner login audit"))
		return
	}
	setOwnerSessionCookie(w, rawSession, session.ExpiresAt, s.Environment == "production")
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) sessionStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	secure := s.Environment == "production"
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
	secure := s.Environment == "production"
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

func setOIDCStateCookie(w http.ResponseWriter, state string, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: oidcStateCookieFor(secure), Value: state, Path: "/", MaxAge: 300, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
}

func clearOIDCStateCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: oidcStateCookieFor(secure), Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0), HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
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

var _ auth.SessionStore = (*auth.MemorySessionStore)(nil)
