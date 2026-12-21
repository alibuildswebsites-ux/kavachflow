package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/queue"
)

func TestProcessBatchRunsTasksInParallelWithinConfiguredBound(t *testing.T) {
	const concurrency = 3
	events := make([]queue.Event, 9)
	for i := range events {
		events[i] = queue.Event{ID: "event-" + string(rune('a'+i))}
	}
	var active atomic.Int32
	var maximum atomic.Int32
	var processed atomic.Int32
	err := processBatch(context.Background(), events, concurrency, func(ctx context.Context, _ queue.Event) {
		current := active.Add(1)
		for {
			previous := maximum.Load()
			if current <= previous || maximum.CompareAndSwap(previous, current) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		processed.Add(1)
		active.Add(-1)
	})
	if err != nil {
		t.Fatal(err)
	}
	if processed.Load() != int32(len(events)) {
		t.Fatalf("processed %d events, want %d", processed.Load(), len(events))
	}
	if maximum.Load() != concurrency {
		t.Fatalf("maximum active handlers=%d, want configured parallelism %d", maximum.Load(), concurrency)
	}
}

func TestProcessBatchStopsSchedulingAfterCancellationAndWaitsForActiveWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var processed atomic.Int32
	events := make([]queue.Event, 20)
	for i := range events {
		events[i] = queue.Event{ID: "event"}
	}
	err := processBatch(ctx, events, 2, func(context.Context, queue.Event) {
		processed.Add(1)
		cancel()
		time.Sleep(10 * time.Millisecond)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("processBatch() error = %v, want context.Canceled", err)
	}
	if processed.Load() > 2 {
		t.Fatalf("processBatch scheduled %d events after cancellation, limit is active worker count 2", processed.Load())
	}
}

func TestParseWorkerConcurrencyBoundsConfiguration(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
		bad   bool
	}{
		{value: "", want: defaultWorkerConcurrency},
		{value: "1", want: 1},
		{value: "8", want: 8},
		{value: "0", bad: true},
		{value: "9", bad: true},
		{value: "many", bad: true},
	} {
		got, err := parseWorkerConcurrency(test.value)
		if (err != nil) != test.bad || (!test.bad && got != test.want) {
			t.Errorf("parseWorkerConcurrency(%q) = %d, %v; want %d error=%v", test.value, got, err, test.want, test.bad)
		}
	}
}

func TestParseWorkerMaxAttemptsEnforcesBoundedRetryBudget(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
		bad   bool
	}{
		{value: "", want: defaultWorkerMaxAttempts},
		{value: "1", want: 1},
		{value: "20", want: maxWorkerMaxAttempts},
		{value: "0", bad: true},
		{value: "21", bad: true},
		{value: "many", bad: true},
	} {
		got, err := parseWorkerMaxAttempts(test.value)
		if (err != nil) != test.bad || (!test.bad && got != test.want) {
			t.Errorf("parseWorkerMaxAttempts(%q) = %d, %v; want %d error=%v", test.value, got, err, test.want, test.bad)
		}
	}
}

func TestParseWorkerMaxLLMCallsEnforcesBoundedModelBudget(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
		bad   bool
	}{
		{value: "", want: defaultWorkerMaxLLMCalls},
		{value: "1", want: 1},
		{value: "20", want: maxWorkerMaxLLMCalls},
		{value: "0", bad: true},
		{value: "21", bad: true},
		{value: "many", bad: true},
	} {
		got, err := parseWorkerMaxLLMCalls(test.value)
		if (err != nil) != test.bad || (!test.bad && got != test.want) {
			t.Errorf("parseWorkerMaxLLMCalls(%q) = %d, %v; want %d error=%v", test.value, got, err, test.want, test.bad)
		}
	}
}
