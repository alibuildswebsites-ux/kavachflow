//go:build integration

package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/redis/go-redis/v9"
)

func TestRedisPolicyStateAuditOutboxAndRelay(t *testing.T) {
	address := os.Getenv("KAVACHFLOW_REDIS_ADDR")
	if address == "" {
		address = "127.0.0.1:6379"
	}
	client := redis.NewClient(&redis.Options{Addr: address})
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		if os.Getenv("KAVACHFLOW_REQUIRE_INTEGRATION") == "1" {
			t.Fatalf("Redis is required for integration tests: %v", err)
		}
		t.Skipf("Redis unavailable: %v", err)
	}
	prefix := fmt.Sprintf("kavachflow:policy:audit-test:%d", os.Getpid())
	state, err := NewRedisPolicyState(client, prefix)
	if err != nil {
		t.Fatal(err)
	}
	stream := state.AuditStream()
	group := "policy-audit-test"
	if err := EnsurePolicyAuditGroup(ctx, client, stream, group); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Del(context.Background(), prefix+":kill", prefix+":version", prefix+":agent-revoked:worker-1", stream).Err()
	})
	store := platform.NewStore()
	killEvent := platform.AuditEvent{ID: "audit-kill-test", Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "true", CreatedAt: time.Now().UTC()}
	version, err := state.SetGlobalKillWithAudit(ctx, true, killEvent)
	if err != nil || version != 1 {
		t.Fatalf("global kill update version=%d err=%v", version, err)
	}
	if enabled, err := state.GlobalKill(); err != nil || !enabled {
		t.Fatalf("global kill state enabled=%v err=%v", enabled, err)
	}
	revokeEvent := platform.AuditEvent{ID: "audit-revoke-test", Actor: "owner", AgentID: "worker-1", Action: "execution.agent.revoked", Decision: "allow", Result: "stopped", CreatedAt: time.Now().UTC()}
	if err := state.SetAgentRevokedWithAudit(ctx, "worker-1", true, revokeEvent); err != nil {
		t.Fatal(err)
	}
	if revoked, err := state.AgentRevoked("worker-1"); err != nil || !revoked {
		t.Fatalf("agent revoked state revoked=%v err=%v", revoked, err)
	}
	relayCtx, stopRelay := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		RunPolicyAuditRelay(relayCtx, client, store, stream, group, "integration-consumer", nil)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if hasAudits(store.AuditEvents(), killEvent.ID, revokeEvent.ID) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stopRelay()
	<-finished
	if !hasAudits(store.AuditEvents(), killEvent.ID, revokeEvent.ID) {
		t.Fatalf("policy audit relay did not persist both events: %+v", store.AuditEvents())
	}
	pending, err := client.XPending(ctx, stream, group).Result()
	if err != nil || pending.Count != 0 {
		t.Fatalf("pending policy audit entries=%d err=%v; want zero", pending.Count, err)
	}
	streamLength, err := client.XLen(ctx, stream).Result()
	if err != nil || streamLength != 0 {
		t.Fatalf("persisted policy audit stream length=%d err=%v; want zero after durable DB handoff", streamLength, err)
	}
	retryEvent := platform.AuditEvent{ID: "audit-retry-test", Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "false", CreatedAt: time.Now().UTC()}
	retryPayload, _ := json.Marshal(retryEvent)
	if err := client.XAdd(ctx, &redis.XAddArgs{Stream: stream, Values: map[string]any{"event_id": retryEvent.ID, "event": string(retryPayload)}}).Err(); err != nil {
		t.Fatal(err)
	}
	failedDelivery, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: group, Consumer: "failing-consumer", Streams: []string{stream, ">"}, Count: 1, Block: time.Second}).Result()
	if err != nil || len(failedDelivery) == 0 || len(failedDelivery[0].Messages) != 1 {
		t.Fatalf("read retry fixture: batches=%d err=%v", len(failedDelivery), err)
	}
	if err := persistPolicyAuditMessages(ctx, client, auditWriteFailureStore{Repository: store}, stream, group, failedDelivery[0].Messages); err == nil {
		t.Fatal("audit persistence failure was not propagated")
	}
	pending, err = client.XPending(ctx, stream, group).Result()
	if err != nil || pending.Count != 1 {
		t.Fatalf("failed audit persistence was acknowledged: pending=%d err=%v", pending.Count, err)
	}
	if err := persistPolicyAuditMessages(ctx, client, store, stream, group, failedDelivery[0].Messages); err != nil {
		t.Fatalf("retry policy audit persistence: %v", err)
	}
	if !hasAudits(store.AuditEvents(), retryEvent.ID) {
		t.Fatal("retried policy audit event did not reach the repository")
	}
	streamLength, err = client.XLen(ctx, stream).Result()
	if err != nil || streamLength != 0 {
		t.Fatalf("retried policy audit stream length=%d err=%v; want zero after persistence", streamLength, err)
	}

	badPrefix := prefix + ":bad"
	badState, _ := NewRedisPolicyState(client, badPrefix)
	if err := client.Set(ctx, badState.AuditStream(), "wrong-type", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := badState.SetGlobalKillWithAudit(ctx, true, platform.AuditEvent{ID: "bad-key-type", Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: "true"}); err == nil {
		t.Fatal("policy state update succeeded with an invalid audit stream key")
	}
	if enabled, err := badState.GlobalKill(); err != nil || enabled {
		t.Fatalf("state changed despite audit append failure: enabled=%v err=%v", enabled, err)
	}
	if err := badState.SetAgentRevokedWithAudit(ctx, "worker-bad", true, platform.AuditEvent{ID: "bad-revoke-key-type", Actor: "owner", AgentID: "worker-bad", Action: "execution.agent.revoked", Decision: "allow", Result: "stopped"}); err == nil {
		t.Fatal("agent revocation succeeded with an invalid audit stream key")
	}
	if revoked, err := badState.AgentRevoked("worker-bad"); err != nil || revoked {
		t.Fatalf("agent revocation changed despite audit append failure: revoked=%v err=%v", revoked, err)
	}
	_ = client.Del(context.Background(), badPrefix+":kill", badPrefix+":version", badPrefix+":agent-revoked:worker-bad", badState.AuditStream()).Err()
}

type auditWriteFailureStore struct{ platform.Repository }

func (auditWriteFailureStore) AppendAuditOnceContext(context.Context, platform.AuditEvent) error {
	return errors.New("test database outage")
}

func hasAudits(events []platform.AuditEvent, ids ...string) bool {
	found := make(map[string]bool, len(ids))
	for _, event := range events {
		found[event.ID] = true
	}
	for _, id := range ids {
		if !found[id] {
			return false
		}
	}
	return true
}
