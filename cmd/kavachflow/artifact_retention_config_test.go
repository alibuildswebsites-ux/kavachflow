package main

import "testing"

func TestParseArtifactRetentionConfig(t *testing.T) {
	tests := []struct {
		name, age, interval, batch                     string
		production, storeEnabled, wantEnabled, wantErr bool
	}{
		{name: "disabled", storeEnabled: true},
		{name: "configured", age: "720h", interval: "15m", batch: "50", storeEnabled: true, wantEnabled: true},
		{name: "production requires policy", production: true, storeEnabled: true, wantErr: true},
		{name: "interval without age", interval: "1h", storeEnabled: true, wantErr: true},
		{name: "configured without storage", age: "24h", wantErr: true},
		{name: "invalid age", age: "0s", storeEnabled: true, wantErr: true},
		{name: "invalid batch", age: "24h", batch: "5001", storeEnabled: true, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseArtifactRetentionConfig(test.age, test.interval, test.batch, test.production, test.storeEnabled)
			if (err != nil) != test.wantErr {
				t.Fatalf("parseArtifactRetentionConfig() error=%v wantErr=%v", err, test.wantErr)
			}
			if err == nil && got.Enabled != test.wantEnabled {
				t.Fatalf("enabled=%v want %v", got.Enabled, test.wantEnabled)
			}
		})
	}
}
