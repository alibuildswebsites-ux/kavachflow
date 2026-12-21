package queue

import (
	"context"
	"log/slog"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

type outboxStore interface {
	PendingOutbox(context.Context, int) ([]platform.OutboxEvent, error)
	MarkOutboxPublished(context.Context, string, string) error
}

type publisher interface {
	Publish(context.Context, Event) (string, error)
}

// DispatchOutboxOnce publishes a batch and marks each event only after Redis
// acknowledges XADD. A crash between those operations can produce duplicates;
// workers must claim tasks conditionally and remain idempotent.
func DispatchOutboxOnce(ctx context.Context, store outboxStore, queue publisher, limit int) (int, error) {
	events, err := store.PendingOutbox(ctx, limit)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, pending := range events {
		id, err := queue.Publish(ctx, Event{ID: pending.ID, Type: pending.Type, TaskID: pending.TaskID, Payload: pending.Payload})
		if err != nil {
			return count, err
		}
		if err := store.MarkOutboxPublished(ctx, pending.ID, id); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

func RunOutboxPublisher(ctx context.Context, store outboxStore, queue publisher, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if _, err := DispatchOutboxOnce(ctx, store, queue, 100); err != nil && ctx.Err() == nil {
			logger.Error("task outbox dispatch failed; will retry", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
