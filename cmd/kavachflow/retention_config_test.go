package main

import (
	"testing"
	"time"
)

func TestParseEvidenceRetentionConfig(t *testing.T) {
	tests := []struct {
		name        string
		maxAge      string
		interval    string
		batch       string
		production  bool
		wantEnabled bool
		wantAge     time.Duration
		wantEvery   time.Duration
		wantBatch   int
		wantErr     bool
	}{
		{name: "development disabled by default"},
		{name: "production requires an explicit retention policy", production: true, wantErr: true},
		{name: "interval cannot implicitly enable retention", interval: "1h", wantErr: true},
		{name: "batch cannot implicitly enable retention", batch: "10", wantErr: true},
		{name: "invalid maximum age", maxAge: "not-a-duration", wantErr: true},
		{name: "zero maximum age", maxAge: "0s", wantErr: true},
		{name: "maximum age is bounded", maxAge: "87600h1m", wantErr: true},
		{name: "invalid interval", maxAge: "720h", interval: "fast", wantErr: true},
		{name: "interval is bounded", maxAge: "720h", interval: "721h", wantErr: true},
		{name: "invalid batch", maxAge: "720h", batch: "many", wantErr: true},
		{name: "batch is bounded", maxAge: "720h", batch: "5001", wantErr: true},
		{name: "explicit age uses safe operational defaults", maxAge: "720h", wantEnabled: true, wantAge: 720 * time.Hour, wantEvery: time.Hour, wantBatch: 250},
		{name: "all owner values are applied", maxAge: "168h", interval: "15m", batch: "50", production: true, wantEnabled: true, wantAge: 168 * time.Hour, wantEvery: 15 * time.Minute, wantBatch: 50},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseEvidenceRetentionConfig(test.maxAge, test.interval, test.batch, test.production)
			if (err != nil) != test.wantErr {
				t.Fatalf("parseEvidenceRetentionConfig() error = %v, wantErr %v", err, test.wantErr)
			}
			if test.wantErr {
				return
			}
			if got.Enabled != test.wantEnabled || got.MaxAge != test.wantAge || got.Interval != test.wantEvery || got.Batch != test.wantBatch {
				t.Fatalf("parseEvidenceRetentionConfig() = %+v", got)
			}
		})
	}
}
