//go:build integration

package auth

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestRedisOwnerSessionStoreTTLAndAtomicTake(t *testing.T) {
	address := os.Getenv("KAVACHFLOW_REDIS_ADDR")
	if address == "" {
		address = "127.0.0.1:6379"
	}
	client := redis.NewClient(&redis.Options{Addr: address})
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		if os.Getenv("KAVACHFLOW_REQUIRE_INTEGRATION") == "1" {
			t.Fatalf("Redis is required for integration tests: %v", err)
		}
		t.Skipf("Redis unavailable: %v", err)
	}
	prefix := fmt.Sprintf("kavachflow:sessions:test:%d", os.Getpid())
	store, err := NewRedisSessionStore(client, prefix)
	if err != nil {
		t.Fatal(err)
	}
	key := "test-flow"
	t.Cleanup(func() { _ = client.Del(context.Background(), prefix+":"+key).Err() })
	if err := store.Put(ctx, key, []byte("one-time-state"), time.Minute); err != nil {
		t.Fatal(err)
	}
	value, found, err := store.Take(ctx, key)
	if err != nil || !found || string(value) != "one-time-state" {
		t.Fatalf("first Take = %q, found=%v, err=%v", value, found, err)
	}
	if _, found, err := store.Take(ctx, key); err != nil || found {
		t.Fatalf("replay Take found=%v, err=%v", found, err)
	}
	if err := store.Put(ctx, key, []byte("expires"), 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if _, found, err := store.Get(ctx, key); err != nil || found {
		t.Fatalf("expired Get found=%v, err=%v", found, err)
	}
}
