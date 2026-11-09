//go:build integration

package queue

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestRedisQueueRoundTrip(t *testing.T) {
	address := os.Getenv("KAVACHFLOW_REDIS_ADDR")
	if address == "" {
		address = "127.0.0.1:6379"
	}
	client := redis.NewClient(&redis.Options{Addr: address})
	t.Cleanup(func() { _ = client.Close() })
	stream := fmt.Sprintf("kavachflow:test:%d", os.Getpid())
	queue, err := NewRedisQueue(client, stream, "test-workers")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := queue.EnsureGroup(ctx); err != nil {
		if os.Getenv("KAVACHFLOW_REQUIRE_INTEGRATION") == "1" {
			t.Fatalf("Redis is required for integration tests: %v", err)
		}
		t.Skipf("redis unavailable: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Del(context.Background(), stream, stream+":retry-delays", stream+":dead-letter", stream+":dead-lettered", stream+":outbox-published").Err()
	})
	id, err := queue.Publish(ctx, Event{ID: "outbox-event-1", Type: "test", TaskID: "task-1", Payload: map[string]any{"ok": true}})
	if err != nil {
		t.Fatal(err)
	}
	duplicateID, err := queue.Publish(ctx, Event{ID: "outbox-event-1", Type: "test", TaskID: "task-1", Payload: map[string]any{"ok": true}})
	if err != nil || duplicateID != id {
		t.Fatalf("idempotent publish returned %q (err %v), want original %q", duplicateID, err, id)
	}
	events, err := queue.Consume(ctx, "consumer-1", 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || events[0].ID == "" {
		t.Fatal("no event consumed")
	}
	if err := queue.SetRetryDelay(ctx, id, time.Second); err != nil {
		t.Fatal(err)
	}
	tooEarly, _, err := queue.AutoClaim(ctx, "consumer-2", time.Millisecond, "0-0", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(tooEarly) != 0 {
		t.Fatal("provider retry delay was not enforced")
	}
	time.Sleep(1100 * time.Millisecond)
	recovered, _, err := queue.AutoClaim(ctx, "consumer-2", time.Millisecond, "0-0", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 1 || recovered[0].ID != id {
		t.Fatalf("recovered event = %+v, want event %s", recovered, id)
	}
	attempts, err := queue.PendingAttempts(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if attempts < 2 {
		t.Fatalf("delivery attempts = %d, want at least 2 after recovery", attempts)
	}
	if err := queue.DeadLetter(ctx, recovered[0], "integration-test terminal failure"); err != nil {
		t.Fatal(err)
	}
	deadCount, err := client.XLen(ctx, stream+":dead-letter").Result()
	if err != nil {
		t.Fatal(err)
	}
	if deadCount != 1 {
		t.Fatalf("dead-letter count = %d, want 1", deadCount)
	}
	pending, err := client.XPending(ctx, stream, "test-workers").Result()
	if err != nil {
		t.Fatal(err)
	}
	if pending.Count != 0 {
		t.Fatalf("source pending count = %d after dead-letter acknowledgement, want 0", pending.Count)
	}
}
