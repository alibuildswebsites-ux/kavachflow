package webintel

import "net/http"

// providerHTTPClient preserves caller transport and timeout settings but
// prevents upstream redirects from turning provider requests into SSRF hops.
func providerHTTPClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	clone := *client
	clone.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	clone.Jar = nil
	return &clone
}
