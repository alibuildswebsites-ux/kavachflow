package main

import "testing"

func TestValidateTLSMode(t *testing.T) {
	tests := []struct {
		name, environment, bind, cert, key, proxy string
		wantErr                                   bool
	}{
		{name: "development HTTP", environment: "development", bind: "127.0.0.1"},
		{name: "production local TLS", environment: "production", bind: "0.0.0.0", cert: "/etc/ssl/cert.pem", key: "/etc/ssl/key.pem"},
		{name: "production reverse proxy loopback", environment: "production", bind: "127.0.0.1", proxy: "true"},
		{name: "production proxy localhost alias", environment: "production", bind: "localhost", proxy: "true"},
		{name: "production without TLS", environment: "production", bind: "127.0.0.1", wantErr: true},
		{name: "proxy flag on public bind", environment: "production", bind: "0.0.0.0", proxy: "true", wantErr: true},
		{name: "proxy declaration outside production", environment: "development", bind: "127.0.0.1", proxy: "true", wantErr: true},
		{name: "partial local TLS pair", environment: "production", bind: "127.0.0.1", cert: "/etc/ssl/cert.pem", wantErr: true},
		{name: "conflicting proxy and local TLS", environment: "production", bind: "127.0.0.1", cert: "/etc/ssl/cert.pem", key: "/etc/ssl/key.pem", proxy: "true", wantErr: true},
		{name: "invalid proxy flag", environment: "production", bind: "127.0.0.1", proxy: "yes", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateTLSMode(test.environment, test.bind, test.cert, test.key, test.proxy)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateTLSMode() error=%v wantErr=%v", err, test.wantErr)
			}
		})
	}
}
