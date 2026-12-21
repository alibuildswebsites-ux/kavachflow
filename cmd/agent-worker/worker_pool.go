package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/alibuildswebsites-ux/kavachflow/internal/orchestration"
	"github.com/alibuildswebsites-ux/kavachflow/internal/queue"
)

const (
	defaultWorkerConcurrency = 4
	maxWorkerConcurrency     = 8
	defaultWorkerMaxAttempts = 5
	maxWorkerMaxAttempts     = 20
	defaultWorkerMaxLLMCalls = 8
	maxWorkerMaxLLMCalls     = orchestration.MaxManifestLLMCalls
)

func parseWorkerConcurrency(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return defaultWorkerConcurrency, nil
	}
	concurrency, err := strconv.Atoi(value)
	if err != nil || concurrency < 1 || concurrency > maxWorkerConcurrency {
		return 0, errors.New("KAVACHFLOW_WORKER_CONCURRENCY must be between 1 and 8")
	}
	return concurrency, nil
}

// processBatch handles a Redis batch with a fixed worker count. It stops
// scheduling new events on cancellation and waits for already-started handlers
// to observe the canceled context and return before the process shuts down.
func processBatch(ctx context.Context, events []queue.Event, concurrency int, handle func(context.Context, queue.Event)) error {
	if concurrency < 1 || concurrency > maxWorkerConcurrency {
		return errors.New("worker concurrency must be between 1 and 8")
	}
	if handle == nil {
		return errors.New("worker event handler is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	jobs := make(chan queue.Event)
	var workers sync.WaitGroup
	workers.Add(concurrency)
	for range concurrency {
		go func() {
			defer workers.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case event, ok := <-jobs:
					if !ok {
						return
					}
					if ctx.Err() != nil {
						return
					}
					handle(ctx, event)
				}
			}
		}()
	}
	for _, event := range events {
		select {
		case <-ctx.Done():
			close(jobs)
			workers.Wait()
			return ctx.Err()
		case jobs <- event:
		}
	}
	close(jobs)
	workers.Wait()
	return ctx.Err()
}

func parseWorkerMaxAttempts(value string) (int, error) {
	return parseWorkerBudget(value, defaultWorkerMaxAttempts, maxWorkerMaxAttempts, "KAVACHFLOW_WORKER_MAX_ATTEMPTS")
}

func parseWorkerMaxLLMCalls(value string) (int, error) {
	return parseWorkerBudget(value, defaultWorkerMaxLLMCalls, maxWorkerMaxLLMCalls, "KAVACHFLOW_MAX_LLM_CALLS")
}

func parseWorkerBudget(value string, defaultValue, maximum int, name string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return defaultValue, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 || parsed > maximum {
		return 0, fmt.Errorf("%s must be between 1 and %d", name, maximum)
	}
	return parsed, nil
}
