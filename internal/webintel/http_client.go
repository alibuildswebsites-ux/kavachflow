package webintel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

type outboundIPResolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

type outboundDialFunc func(context.Context, string, string) (net.Conn, error)

// providerHTTPSRoundTripper makes the configured service endpoint an explicit
// HTTPS-only boundary. Its transport dials a validated public address directly
// so environment proxies and a second DNS lookup cannot bypass the policy.
type providerHTTPSRoundTripper struct{ next http.RoundTripper }

func (r providerHTTPSRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if request == nil || request.URL == nil || request.URL.Scheme != "https" || request.URL.User != nil || request.URL.Hostname() == "" {
		return nil, errors.New("provider requests require an HTTPS URL without userinfo")
	}
	if port := request.URL.Port(); port != "" && port != "443" {
		return nil, errors.New("provider requests require HTTPS port 443")
	}
	return r.next.RoundTrip(request)
}

func publicDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{}
	return publicDialContextWith(ctx, network, address, net.DefaultResolver, dialer.DialContext)
}

func publicDialContextWith(ctx context.Context, network, address string, resolver outboundIPResolver, dial outboundDialFunc) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if resolver == nil || dial == nil {
		return nil, errors.New("public outbound resolver and dialer are required")
	}
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, errors.New("provider transport permits TCP only")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port != "443" {
		return nil, errors.New("provider transport permits public HTTPS port 443 only")
	}

	addresses := make([]net.IPAddr, 0, 1)
	if literal := net.ParseIP(strings.TrimSuffix(host, ".")); literal != nil {
		addresses = append(addresses, net.IPAddr{IP: literal})
	} else {
		addresses, err = resolver.LookupIPAddr(ctx, strings.TrimSuffix(host, "."))
		if err != nil {
			return nil, fmt.Errorf("resolve provider host: %w", err)
		}
	}
	if len(addresses) == 0 {
		return nil, errors.New("provider host resolved to no IP addresses")
	}
	for _, address := range addresses {
		if !isPublicAddress(address.IP) {
			return nil, errors.New("provider host resolves to a non-public network address")
		}
	}

	var failures []error
	for _, address := range addresses {
		ip := address.IP
		if network == "tcp4" && ip.To4() == nil || network == "tcp6" && ip.To4() != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Dial the already validated IP. The HTTP transport retains the original
		// URL hostname for Host, SNI, and certificate verification.
		connection, dialErr := dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil && connection != nil {
			return connection, nil
		}
		if dialErr == nil {
			dialErr = errors.New("dialer returned an empty connection")
		}
		failures = append(failures, dialErr)
	}
	if len(failures) == 0 {
		return nil, errors.New("provider host has no address compatible with the requested network")
	}
	return nil, errors.Join(failures...)
}

// providerHTTPClient preserves caller transport and timeout settings but
// prevents redirects from becoming SSRF hops. The standard transport path is
// also pinned to validated public IPs. An explicitly supplied custom transport
// is a trusted injection point (used by tests and controlled integrations).
func providerHTTPClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	clone := *client
	if clone.Transport == nil {
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			base = &http.Transport{}
		}
		base = base.Clone()
		base.Proxy = nil
		base.DialContext = publicDialContext
		base.TLSHandshakeTimeout = 10 * time.Second
		base.ResponseHeaderTimeout = 15 * time.Second
		clone.Transport = providerHTTPSRoundTripper{next: base}
	}
	if clone.Timeout <= 0 {
		clone.Timeout = 30 * time.Second
	}
	clone.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	clone.Jar = nil
	return &clone
}
