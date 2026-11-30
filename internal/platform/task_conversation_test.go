package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestStoreTaskTreeTranscriptIncludesBothSidesOfEveryAgentConversation(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	workerA := store.CreateAgent(Agent{Name: "Worker A", Role: "worker", Model: "test-model"})
	workerB := store.CreateAgent(Agent{Name: "Worker B", Role: "worker", Model: "test-model"})
	for _, worker := range []Agent{workerA, workerB} {
		if err := store.SetAgentStatusWithAudit(ctx, worker.ID, "active", AuditEvent{Actor: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	root := store.CreateTask(Task{Objective: "Root conversation"})
	childA := store.CreateTask(Task{Objective: "Research sources", ParentTaskID: root.ID, AgentID: workerA.ID, Depth: 1})
	childB := store.CreateTask(Task{Objective: "Validate findings", ParentTaskID: root.ID, AgentID: workerB.ID, Depth: 1})
	if !store.ClaimTask(childA.ID, time.Now().Add(-time.Minute)) || !store.ClaimTask(childB.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("child tasks could not be claimed")
	}
	outside := store.CreateTask(Task{Objective: "Unrelated task"})
	makeMessage := func(taskID, sender, recipient, id, content string) AgentMessage {
		digest := sha256.Sum256([]byte(content))
		return AgentMessage{
			ID: id, TaskID: taskID, SenderAgentID: sender, RecipientAgentID: recipient,
			Nonce: id + "0123456789abcdef0123456789abcdef", KeyID: "test-key", Kind: "coordination",
			Content: content, ContentHash: hex.EncodeToString(digest[:]), Signature: make([]byte, 64), CreatedAt: time.Now().UTC(),
		}
	}
	first := makeMessage(childA.ID, workerA.ID, workerB.ID, "conversation-msg-1", "I found three primary sources.")
	second := makeMessage(childB.ID, workerB.ID, workerA.ID, "conversation-msg-2", "I will cross-check their dates.")
	for _, message := range []AgentMessage{first, second} {
		if err := store.CreateAgentMessageWithAudit(ctx, message, AuditEvent{}); err != nil {
			t.Fatalf("store message %s: %v", message.ID, err)
		}
	}

	messages, err := store.ListAgentMessagesForTaskTree(ctx, root.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].ID != first.ID || messages[1].ID != second.ID {
		t.Fatalf("root transcript did not include sent and received messages in order: %+v", messages)
	}
	if _, err := store.ListAgentMessagesForTaskTree(ctx, childA.ID, 10); err == nil {
		t.Fatal("non-root conversation request was accepted")
	}
	if _, err := store.ListAgentMessagesForTaskTree(ctx, outside.ID, 10); err != nil {
		t.Fatalf("unrelated root with no messages should return an empty transcript: %v", err)
	}
	if _, err := store.ListAgentMessagesForTaskTree(ctx, "missing-root", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing root error=%v, want ErrNotFound", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.ListAgentMessagesForTaskTree(canceled, root.ID, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled transcript error=%v, want context canceled", err)
	}
}

func TestStoreConversationSnapshotReturnsBoundedTreeEventsAndLatestOutputs(t *testing.T) {
	ctx := context.Background()
	store := NewStore()
	root := store.CreateTask(Task{Objective: "root"})
	child := store.CreateTask(Task{Objective: "child", ParentTaskID: root.ID, Depth: 1})
	grandchild := store.CreateTask(Task{Objective: "grandchild", ParentTaskID: child.ID, Depth: 2})
	outside := store.CreateTask(Task{Objective: "outside"})
	if _, err := store.TaskTree(ctx, root.ID, 10); err != nil {
		t.Fatal(err)
	}
	tree, err := store.TaskTree(ctx, root.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree) != 3 || tree[0].ID != root.ID || tree[1].ID != child.ID || tree[2].ID != grandchild.ID {
		t.Fatalf("task tree = %+v", tree)
	}
	if _, err := store.TaskTree(ctx, child.ID, 10); err == nil {
		t.Fatal("non-root task tree was accepted")
	}

	now := time.Now().UTC()
	store.AppendAudit(AuditEvent{ID: "event-root", TaskID: root.ID, Actor: "parent", Action: "execution.lease.created", Decision: "allow", CreatedAt: now})
	store.AppendAudit(AuditEvent{ID: "event-child", TaskID: child.ID, Actor: "worker-a", Action: "task.delegated", Decision: "allow", CreatedAt: now.Add(time.Second)})
	store.AppendAudit(AuditEvent{ID: "event-outside", TaskID: outside.ID, Actor: "worker-b", Action: "task.agent_output", Decision: "allow", CreatedAt: now.Add(2 * time.Second)})
	events, err := store.AuditEventsForTaskTree(ctx, root.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].ID != "event-root" || events[1].ID != "event-child" {
		t.Fatalf("tree events = %+v", events)
	}

	for i, content := range []string{"old output", "new output"} {
		store.PutMemory(MemoryRecord{ID: fmt.Sprintf("output-%d", i), Scope: "task-private", Category: "agent-output", Content: content, Creator: "worker", SourceTask: child.ID, Confidence: 1, Version: i + 1, Status: "active", CreatedAt: now.Add(time.Duration(i) * time.Second), UpdatedAt: now.Add(time.Duration(i) * time.Second)})
	}
	store.PutMemory(MemoryRecord{ID: "outside-output", Scope: "task-private", Category: "agent-output", Content: "unrelated", Creator: "worker", SourceTask: outside.ID, Confidence: 1, Version: 1, Status: "active", CreatedAt: now, UpdatedAt: now})
	outputs, err := store.TaskOutputsForTaskTree(ctx, root.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 1 || outputs[0].SourceTask != child.ID || outputs[0].Content != "new output" {
		t.Fatalf("tree outputs = %+v", outputs)
	}
	if _, err := store.AuditEventsForTaskTree(ctx, "missing", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing audit tree error=%v", err)
	}
	if _, err := store.TaskOutputsForTaskTree(ctx, outside.ID, 10); err != nil {
		t.Fatalf("empty valid root outputs: %v", err)
	}
}
