package main

import (
	"reflect"
	"testing"
)

func TestParseWorkerModelAllowlistAlwaysIncludesPrimaryAndDeduplicates(t *testing.T) {
	got, err := parseWorkerModelAllowlist(" gemini-2.5-flash-lite, gemini-3.5-flash-lite ", "gemini-3.5-flash-lite")
	want := []string{"gemini-3.5-flash-lite", "gemini-2.5-flash-lite"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("models=%v err=%v, want %v", got, err, want)
	}
	if _, err := parseWorkerModelAllowlist("", " "); err == nil {
		t.Fatal("empty primary model was accepted")
	}
}
