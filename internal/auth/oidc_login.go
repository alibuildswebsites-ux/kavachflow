package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type OIDCLogin struct {
	issuer       string
	clientID     string
	clientSecret string
	redirectURI  string
	store        SessionStore
	client       *http.Client
}

type oidcEndpoints struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
}

type loginFlow struct {
	Verifier string `json:"verifier"`
	Nonce    string `json:"nonce"`
}

func (o *OIDCLogin) Issuer() string { return o.issuer }

func NewOIDCLogin(issuer, clientID, clientSecret, redirectURI string, store SessionStore, client *http.Client) (*OIDCLogin, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	clientID = strings.TrimSpace(clientID)
	issuerURL, issuerErr := url.Parse(issuer)
	redirect, redirectErr := url.Parse(strings.TrimSpace(redirectURI))
	if issuerErr != nil || issuerURL.Scheme != "https" || issuerURL.Host == "" || issuerURL.User != nil || issuerURL.RawQuery != "" || issuerURL.Fragment != "" {
		return nil, errors.New("OIDC login issuer must be an HTTPS URL")
	}
	if strings.TrimSpace(clientID) == "" || strings.TrimSpace(clientSecret) == "" {
		return nil, errors.New("OIDC confidential client ID and secret are required")
	}
	if redirectErr != nil || redirect.Scheme != "https" || redirect.Host == "" || redirect.User != nil || redirect.RawQuery != "" || redirect.Fragment != "" || redirect.Path == "" {
		return nil, errors.New("OIDC redirect URI must be an HTTPS callback URL")
	}
	if store == nil {
		return nil, errors.New("OIDC login flow store is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	} else {
		clone := *client
		client = &clone
	}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	return &OIDCLogin{issuer: issuer, clientID: clientID, clientSecret: clientSecret, redirectURI: redirect.String(), store: store, client: client}, nil
}

func (o *OIDCLogin) BeginAuthorization(ctx context.Context) (string, string, error) {
	endpoints, err := o.discover(ctx)
	if err != nil {
		return "", "", err
	}
	state, err := randomToken()
	if err != nil {
		return "", "", err
	}
	verifier, err := randomToken()
	if err != nil {
		return "", "", err
	}
	nonce, err := randomToken()
	if err != nil {
		return "", "", err
	}
	data, err := json.Marshal(loginFlow{Verifier: verifier, Nonce: nonce})
	if err != nil {
		return "", "", fmt.Errorf("encode OIDC login flow: %w", err)
	}
	const flowTTL = 5 * time.Minute
	if err := o.store.Put(ctx, "oidc-flow:"+sessionKey(state), data, flowTTL); err != nil {
		return "", "", fmt.Errorf("persist OIDC login flow: %w", err)
	}
	challengeDigest := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id":             {o.clientID},
		"redirect_uri":          {o.redirectURI},
		"response_type":         {"code"},
		"scope":                 {"openid"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challengeDigest[:])},
		"code_challenge_method": {"S256"},
	}
	endpoint, err := url.Parse(endpoints.AuthorizationEndpoint)
	if err != nil {
		return "", "", errors.New("OIDC authorization endpoint is invalid")
	}
	endpointQuery := endpoint.Query()
	for name, values := range query {
		endpointQuery[name] = values
	}
	endpoint.RawQuery = endpointQuery.Encode()
	return endpoint.String(), state, nil
}

func (o *OIDCLogin) Exchange(ctx context.Context, code, state, stateCookie string) (string, string, error) {
	if code == "" || len(code) > 4096 || state == "" || len(state) > 256 || stateCookie == "" || len(state) != len(stateCookie) || subtle.ConstantTimeCompare([]byte(state), []byte(stateCookie)) != 1 {
		return "", "", errors.New("OIDC callback state validation failed")
	}
	data, found, err := o.store.Take(ctx, "oidc-flow:"+sessionKey(state))
	if err != nil {
		return "", "", fmt.Errorf("consume OIDC login flow: %w", err)
	}
	if !found {
		return "", "", errors.New("OIDC login state is missing or expired")
	}
	var flow loginFlow
	if err := json.Unmarshal(data, &flow); err != nil || flow.Verifier == "" || flow.Nonce == "" {
		return "", "", errors.New("OIDC login flow is invalid")
	}
	endpoints, err := o.discover(ctx)
	if err != nil {
		return "", "", err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {o.redirectURI},
		"code_verifier": {flow.Verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoints.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	clientCredentials := url.QueryEscape(o.clientID) + ":" + url.QueryEscape(o.clientSecret)
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(clientCredentials)))
	resp, err := o.client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("exchange OIDC authorization code: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("OIDC token endpoint returned %d", resp.StatusCode)
	}
	var tokenResponse struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokenResponse); err != nil || tokenResponse.IDToken == "" {
		return "", "", errors.New("OIDC token response has no valid ID token")
	}
	return tokenResponse.IDToken, flow.Nonce, nil
}

func (o *OIDCLogin) discover(ctx context.Context) (oidcEndpoints, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, o.issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return oidcEndpoints{}, err
	}
	response, err := o.client.Do(request)
	if err != nil {
		return oidcEndpoints{}, fmt.Errorf("load OIDC provider metadata: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return oidcEndpoints{}, fmt.Errorf("OIDC discovery returned %d", response.StatusCode)
	}
	var endpoints oidcEndpoints
	if err := json.NewDecoder(io.LimitReader(response.Body, 128<<10)).Decode(&endpoints); err != nil {
		return oidcEndpoints{}, errors.New("OIDC discovery response is invalid")
	}
	if strings.TrimRight(endpoints.Issuer, "/") != o.issuer || !httpsEndpoint(endpoints.AuthorizationEndpoint) || !httpsEndpoint(endpoints.TokenEndpoint) {
		return oidcEndpoints{}, errors.New("OIDC discovery issuer or endpoints are invalid")
	}
	return endpoints, nil
}

func httpsEndpoint(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Fragment == ""
}
