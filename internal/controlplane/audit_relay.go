package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/redis/go-redis/v9"
)

const policyAuditMinIdle = 30 * time.Second

var acknowledgePolicyAuditScript = redis.NewScript(`
redis.call('XACK', KEYS[1], ARGV[1], ARGV[2])
return redis.call('XDEL', KEYS[1], ARGV[2])
`)

// EnsurePolicyAuditGroup creates a durable consumer group from the beginning
// so events written before the API process started are also persisted.
func EnsurePolicyAuditGroup(ctx context.Context, client *redis.Client, stream, group string) error {
	if client == nil || stream == "" || group == "" {
		return errors.New("Redis client, audit stream and consumer group are required")
	}
	err := client.XGroupCreateMkStream(ctx, stream, group, "0").Err()
	if err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
		return err
	}
	return nil
}

// RunPolicyAuditRelay moves Redis-atomic policy events into PostgreSQL. The
// stream remains the retry source until AppendAuditOnceContext commits; only
// then does XACK remove the entry from the pending list. Replays are safe
// because the database insert is keyed by the event ID.
func RunPolicyAuditRelay(ctx context.Context, client *redis.Client, store platform.Repository, stream, group, consumer string, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	if err := EnsurePolicyAuditGroup(ctx, client, stream, group); err != nil {
		logger.Error("policy audit consumer group initialization failed", "error", err)
		return
	}
	cursor := "0-0"
	for ctx.Err() == nil {
		claimed, next, err := client.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream: stream, Group: group, Consumer: consumer, MinIdle: policyAuditMinIdle,
			Start: cursor, Count: 100,
		}).Result()
		if err != nil && ctx.Err() == nil {
			logger.Error("policy audit pending recovery failed; will retry", "error", err)
			if !waitContext(ctx, time.Second) {
				return
			}
			continue
		}
		if len(claimed) > 0 {
			cursor = next
			if err := persistPolicyAuditMessages(ctx, client, store, stream, group, claimed); err != nil {
				logger.Error("policy audit recovery persistence failed; event remains pending", "error", err)
				if !waitContext(ctx, time.Second) {
					return
				}
			}
			if cursor != "0-0" {
				continue
			}
		} else {
			cursor = "0-0"
		}
		entries, readErr := client.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group: group, Consumer: consumer, Streams: []string{stream, ">"}, Count: 100, Block: time.Second,
		}).Result()
		if errors.Is(readErr, redis.Nil) {
			continue
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Error("policy audit stream read failed; will retry", "error", readErr)
			if !waitContext(ctx, time.Second) {
				return
			}
			continue
		}
		for _, batch := range entries {
			if err := persistPolicyAuditMessages(ctx, client, store, stream, group, batch.Messages); err != nil {
				logger.Error("policy audit persistence failed; event remains pending", "error", err)
				if !waitContext(ctx, time.Second) {
					return
				}
				break
			}
		}
	}
}

func persistPolicyAuditMessages(ctx context.Context, client *redis.Client, store platform.Repository, stream, group string, messages []redis.XMessage) error {
	for _, message := range messages {
		payload, ok := message.Values["event"].(string)
		if !ok || payload == "" {
			return fmt.Errorf("policy audit entry %s has no serialized event", message.ID)
		}
		var event platform.AuditEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return fmt.Errorf("decode policy audit entry %s: %w", message.ID, err)
		}
		streamEventID, _ := message.Values["event_id"].(string)
		if event.ID == "" || event.ID != streamEventID || event.Actor == "" || event.Action == "" || event.Decision == "" {
			return fmt.Errorf("policy audit entry %s failed identity or required-field validation", message.ID)
		}
		if err := store.AppendAuditOnceContext(ctx, event); err != nil {
			return fmt.Errorf("persist policy audit event %s: %w", event.ID, err)
		}
		if err := acknowledgePolicyAuditScript.Run(ctx, client, []string{stream}, group, message.ID).Err(); err != nil {
			return fmt.Errorf("acknowledge policy audit stream entry %s: %w", message.ID, err)
		}
	}
	return nil
}

func waitContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
