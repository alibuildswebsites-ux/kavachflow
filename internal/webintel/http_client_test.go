package webintel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
)

type resolverFunc func(context.Context, string) ([]net.IPAddr, error)

func (f resolverFunc) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

func TestPublicDialContextPinsValidatedDNSAnswers(t *testing.T) {
	var dialed string
	resolver := resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host != "provider.example" {
			t.Fatalf("resolver host = %q", host)
		}
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	})
	dial := func(_ context.Context, network, address string) (net.Conn, error) {
		dialed = network + " " + address
		return nil, errors.New("test dial reached")
	}
	_, err := publicDialContextWith(context.Background(), "tcp", "provider.example:443", resolver, dial)
	if err == nil || !strings.Contains(err.Error(), "test dial reached") {
		t.Fatalf("dial error = %v, want the test dial sentinel", err)
	}
	if dialed != "tcp 8.8.8.8:443" {
		t.Fatalf("actual dial target = %q; connection was not pinned to the validated address", dialed)
	}
}

func TestPublicDialContextRejectsMixedOrBlockedDNSAnswersBeforeDial(t *testing.T) {
	for _, tc := range []struct {
		name string
		ips  []net.IPAddr
	}{
		{name: "mixed public and private", ips: []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("127.0.0.1")}}},
		{name: "mapped loopback", ips: []net.IPAddr{{IP: net.ParseIP("::ffff:127.0.0.1")}}},
		{name: "link local metadata", ips: []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialCalled := false
			resolver := resolverFunc(func(context.Context, string) ([]net.IPAddr, error) { return tc.ips, nil })
			dial := func(context.Context, string, string) (net.Conn, error) { dialCalled = true; return nil, nil }
			if _, err := publicDialContextWith(context.Background(), "tcp", "rebind.example:443", resolver, dial); err == nil {
				t.Fatal("non-public DNS answer accepted")
			}
			if dialCalled {
				t.Fatal("dial called despite a non-public DNS answer")
			}
		})
	}
}

func TestPublicDialContextRejectsInvalidPortHostAndCancelledLookup(t *testing.T) {
	dialCalled := false
	resolver := resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	})
	dial := func(context.Context, string, string) (net.Conn, error) { dialCalled = true; return nil, nil }
	for _, address := range []string{"provider.example:22", "provider.example:abc", "127.0.0.1:443", "provider.example"} {
		if _, err := publicDialContextWith(context.Background(), "tcp", address, resolver, dial); err == nil {
			t.Errorf("unsafe dial address %q accepted", address)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := publicDialContextWith(ctx, "tcp", "provider.example:443", resolver, dial); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled lookup error = %v", err)
	}
	if dialCalled {
		t.Fatal("dial called for invalid or cancelled destination")
	}
}

func TestProviderHTTPClientUsesPinnedHTTPSOnlyTransport(t *testing.T) {
	client := providerHTTPClient(nil)
	policy, ok := client.Transport.(providerHTTPSRoundTripper)
	if !ok {
		t.Fatalf("provider transport does not pin public addresses or bypasses policy via proxy: %#v", client.Transport)
	}
	transport, ok := policy.next.(*http.Transport)
	if !ok || transport.DialContext == nil || transport.Proxy != nil {
		t.Fatalf("provider base transport is not direct and IP-pinned: %#v", policy.next)
	}
	request, err := http.NewRequest(http.MethodGet, "http://provider.example/resource", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.RoundTrip(request); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("unencrypted provider request error = %v", err)
	}
}
