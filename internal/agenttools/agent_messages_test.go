package agenttools

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/orchestration"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

func TestBoundAgentMessagesSignSendAndRecipientScopedRead(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	sender := store.CreateAgent(platform.Agent{Name: "sender", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"send_agent_message"}, MemoryScopes: []string{"task-private"}})
	recipient := store.CreateAgent(platform.Agent{Name: "recipient", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"read_agent_messages"}, MemoryScopes: []string{"task-private"}})
	for _, agent := range []platform.Agent{sender, recipient} {
		if err := store.SetAgentStatusWithAudit(ctx, agent.ID, "active", platform.AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
			t.Fatal(err)
		}
	}
	senderTask := store.CreateTask(platform.Task{Objective: "send message", AgentID: sender.ID, ParentTaskID: parent.ID, Depth: 1})
	recipientTask := store.CreateTask(platform.Task{Objective: "receive message", AgentID: recipient.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(senderTask.ID, time.Now().Add(-time.Minute)) || !store.ClaimTask(recipientTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("worker task claim failed")
	}
	store.SetPermission(platform.ToolPermission{AgentID: sender.ID, Tool: "send_agent_message", Resource: "agent:" + recipient.ID, Operation: "send", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: sender.ID, Tool: "read_agent_messages", Resource: "task:" + senderTask.ID, Operation: "read", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: recipient.ID, Tool: "read_agent_messages", Resource: "task:" + recipientTask.ID, Operation: "read", Effect: "allow"})
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	signer, err := orchestration.NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	bound, err := NewBoundAgentMessages(store, gateway, signer)
	if err != nil {
		t.Fatal(err)
	}
	senderLease, err := gateway.BeginContext(ctx, sender.ID, senderTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	recipientLease, err := gateway.BeginContext(ctx, recipient.ID, recipientTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	const content = "The benchmark finished; the first two providers agree on the key behavior."
	sent, err := bound.sendMessage(ctx, senderLease.ID, senderTask.ID, SendAgentMessageArgs{RecipientAgentID: recipient.ID, Content: content})
	if err != nil {
		t.Fatal(err)
	}
	if sent.SenderAgentID != sender.ID || sent.RecipientAgentID != recipient.ID || sent.TaskID != senderTask.ID || sent.Content != content || sent.KeyID == "" {
		t.Fatalf("unexpected message envelope: %+v", sent)
	}
	received, err := bound.readMessages(ctx, recipientLease.ID, recipientTask.ID, 10)
	if err != nil || len(received.Messages) != 1 || received.Messages[0].ID != sent.ID {
		t.Fatalf("recipient inbox=%+v err=%v", received, err)
	}
	otherInbox, err := bound.readMessages(ctx, senderLease.ID, senderTask.ID, 10)
	if err != nil || len(otherInbox.Messages) != 0 {
		t.Fatalf("sender should not read recipient inbox: %+v err=%v", otherInbox, err)
	}
}

func TestBoundAgentMessagesRejectSpoofingCrossTreeAndMissingPermissions(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("parent claim failed")
	}
	sender := store.CreateAgent(platform.Agent{Name: "sender", Role: "worker", Model: "model", Tools: []string{"send_agent_message"}, MemoryScopes: []string{"task-private"}})
	recipient := store.CreateAgent(platform.Agent{Name: "recipient", Role: "worker", Model: "model", Tools: []string{"read_agent_messages"}, MemoryScopes: []string{"task-private"}})
	outsider := store.CreateAgent(platform.Agent{Name: "outsider", Role: "worker", Model: "model", Tools: []string{"read_agent_messages"}, MemoryScopes: []string{"task-private"}})
	for _, agent := range []platform.Agent{sender, recipient, outsider} {
		if err := store.SetAgentStatusWithAudit(ctx, agent.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	senderTask := store.CreateTask(platform.Task{Objective: "sender", AgentID: sender.ID, ParentTaskID: parent.ID, Depth: 1})
	recipientTask := store.CreateTask(platform.Task{Objective: "recipient", AgentID: recipient.ID, ParentTaskID: parent.ID, Depth: 1})
	outsideTask := store.CreateTask(platform.Task{Objective: "outside", AgentID: outsider.ID})
	for _, task := range []platform.Task{senderTask, recipientTask, outsideTask} {
		if !store.ClaimTask(task.ID, time.Now().Add(-time.Minute)) {
			t.Fatalf("claim task %s failed", task.ID)
		}
	}
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	signer, _ := orchestration.NewManifestSigner(make([]byte, 32))
	bound, err := NewBoundAgentMessages(store, gateway, signer)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := gateway.BeginContext(ctx, sender.ID, senderTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.sendMessage(ctx, lease.ID, senderTask.ID, SendAgentMessageArgs{RecipientAgentID: recipient.ID, Content: "no policy"}); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("send without owner permission error=%v want ErrDenied", err)
	}
	store.SetPermission(platform.ToolPermission{AgentID: sender.ID, Tool: "send_agent_message", Resource: "agent:" + recipient.ID, Operation: "send", Effect: "allow"})
	if _, err := bound.sendMessage(ctx, lease.ID, outsideTask.ID, SendAgentMessageArgs{RecipientAgentID: recipient.ID, Content: "spoof task context"}); !errors.Is(err, controlplane.ErrDenied) {
		t.Fatalf("spoofed task context error=%v want ErrDenied", err)
	}
	if _, err := bound.sendMessage(ctx, lease.ID, senderTask.ID, SendAgentMessageArgs{RecipientAgentID: outsider.ID, Content: "cross tree"}); err == nil {
		t.Fatal("cross-tree message was accepted")
	}
	if err := gateway.SetAgentRevokedContext(ctx, sender.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.sendMessage(ctx, lease.ID, senderTask.ID, SendAgentMessageArgs{RecipientAgentID: recipient.ID, Content: "revoked"}); err == nil {
		t.Fatal("revoked sender lease was accepted")
	}
}

func TestBoundAgentMessagesWaitAgentReplyParksThenAutomaticallyQueuesOnReply(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim parent task")
	}
	requester := store.CreateAgent(platform.Agent{Name: "requester", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"send_agent_message", "read_agent_messages", "wait_agent_reply"}, MemoryScopes: []string{"task-private"}})
	responder := store.CreateAgent(platform.Agent{Name: "responder", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"send_agent_message", "read_agent_messages", "wait_agent_message"}, MemoryScopes: []string{"task-private"}})
	for _, profile := range []platform.Agent{requester, responder} {
		if err := store.SetAgentStatusWithAudit(ctx, profile.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	requesterTask := store.CreateTask(platform.Task{Objective: "ask and wait", AgentID: requester.ID, ParentTaskID: parent.ID, Depth: 1})
	responderTask := store.CreateTask(platform.Task{Objective: "answer request", AgentID: responder.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(requesterTask.ID, time.Now().Add(-time.Minute)) || !store.ClaimTask(responderTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim sibling tasks")
	}
	store.SetPermission(platform.ToolPermission{AgentID: requester.ID, Tool: "send_agent_message", Resource: "agent:" + responder.ID, Operation: "send", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: requester.ID, Tool: "wait_agent_reply", Resource: "agent:*", Operation: "wait", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: requester.ID, Tool: "read_agent_messages", Resource: "task:" + requesterTask.ID, Operation: "read", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: responder.ID, Tool: "send_agent_message", Resource: "agent:" + requester.ID, Operation: "send", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: responder.ID, Tool: "read_agent_messages", Resource: "task:" + responderTask.ID, Operation: "read", Effect: "allow"})
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	signer, err := orchestration.NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	bound, err := NewBoundAgentMessages(store, gateway, signer)
	if err != nil {
		t.Fatal(err)
	}
	requesterLease, err := gateway.BeginContext(ctx, requester.ID, requesterTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	responderLease, err := gateway.BeginContext(ctx, responder.ID, responderTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request, err := bound.sendMessage(ctx, requesterLease.ID, requesterTask.ID, SendAgentMessageArgs{
		RecipientAgentID: responder.ID, Kind: "request", Content: "Please verify whether source A supports the benchmark claim.",
	})
	if err != nil {
		t.Fatalf("send signed request: %v", err)
	}
	waiting, err := bound.waitForReply(ctx, requesterLease.ID, requesterTask.ID, request.ID)
	if err != nil || waiting.Status != "waiting" {
		t.Fatalf("wait response=%+v err=%v", waiting, err)
	}
	parked, _ := store.GetTask(requesterTask.ID)
	if parked.Status != "awaiting_message" || parked.WaitingMessageID != request.ID {
		t.Fatalf("wait tool failed to park task: %+v", parked)
	}
	if _, err := gateway.Check(requesterLease.ID); err == nil {
		t.Fatal("execution lease remained usable after the task entered awaiting_message")
	}
	if _, err := gateway.Check(responderLease.ID); err == nil {
		t.Fatal("recipient's pre-request execution lease remained usable after incoming-message wake")
	}
	queuedRecipient, _ := store.GetTask(responderTask.ID)
	if queuedRecipient.Status != "queued" || queuedRecipient.ResumeMessageID != request.ID {
		t.Fatalf("recipient task did not retain incoming request for resume: %+v", queuedRecipient)
	}
	if !store.ClaimTask(responderTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim responder task after incoming-message wake")
	}
	responderLease, err = gateway.BeginContext(ctx, responder.ID, responderTask.ID, time.Minute)
	if err != nil {
		t.Fatalf("begin recipient's new execution lease: %v", err)
	}
	inbox, err := bound.readMessages(ctx, responderLease.ID, responderTask.ID, 10)
	if err != nil || len(inbox.Messages) != 1 || inbox.Messages[0].ID != request.ID {
		t.Fatalf("responder inbox=%+v err=%v", inbox, err)
	}
	reply, err := bound.sendMessage(ctx, responderLease.ID, responderTask.ID, SendAgentMessageArgs{
		RecipientAgentID: requester.ID, Kind: "reply", InReplyTo: request.ID,
		Content: "Source A supports the claim, but only for the stated dataset and hardware.",
	})
	if err != nil {
		t.Fatalf("send correlated reply: %v", err)
	}
	resumed, _ := store.GetTask(requesterTask.ID)
	if resumed.Status != "queued" || resumed.ResumeMessageID != reply.ID {
		t.Fatalf("reply did not queue requester with the exact reply: %+v", resumed)
	}
}

func TestBoundAgentMessagesWaitForIncomingRequestWithoutPolling(t *testing.T) {
	ctx := context.Background()
	store := platform.NewStore()
	parent := store.CreateTask(platform.Task{Objective: "parent", AgentID: "parent-orchestrator"})
	if !store.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim parent task")
	}
	sender := store.CreateAgent(platform.Agent{Name: "requester", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"send_agent_message"}, MemoryScopes: []string{"task-private"}})
	recipient := store.CreateAgent(platform.Agent{Name: "responder", Role: "worker", Model: "gemini-3.5-flash-lite", Tools: []string{"read_agent_messages", "send_agent_message", "wait_agent_message"}, MemoryScopes: []string{"task-private"}})
	for _, profile := range []platform.Agent{sender, recipient} {
		if err := store.SetAgentStatusWithAudit(ctx, profile.ID, "active", platform.AuditEvent{Actor: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	senderTask := store.CreateTask(platform.Task{Objective: "ask a question", AgentID: sender.ID, ParentTaskID: parent.ID, Depth: 1})
	recipientTask := store.CreateTask(platform.Task{Objective: "wait for a request", AgentID: recipient.ID, ParentTaskID: parent.ID, Depth: 1})
	if !store.ClaimTask(senderTask.ID, time.Now().Add(-time.Minute)) || !store.ClaimTask(recipientTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim sibling tasks")
	}
	store.SetPermission(platform.ToolPermission{AgentID: sender.ID, Tool: "send_agent_message", Resource: "agent:" + recipient.ID, Operation: "send", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: recipient.ID, Tool: "wait_agent_message", Resource: "agent:*", Operation: "wait", Effect: "allow"})
	store.SetPermission(platform.ToolPermission{AgentID: recipient.ID, Tool: "read_agent_messages", Resource: "task:" + recipientTask.ID, Operation: "read", Effect: "allow"})
	policy := controlplane.NewPolicyEngine(store)
	gateway := controlplane.NewExecutionGateway(store, policy, controlplane.NewApprovalBroker(store, policy), controlplane.NewQuotaManager())
	signer, err := orchestration.NewManifestSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	bound, err := NewBoundAgentMessages(store, gateway, signer)
	if err != nil {
		t.Fatal(err)
	}
	if len(bound.Tools()) != 4 {
		t.Fatalf("message tools=%d, want send/read/reply-wait/inbox-wait", len(bound.Tools()))
	}
	senderLease, err := gateway.BeginContext(ctx, sender.ID, senderTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	recipientLease, err := gateway.BeginContext(ctx, recipient.ID, recipientTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := bound.waitForMessage(WithExecutionCapabilities(WithExecutionTask(WithExecutionLease(ctx, recipientLease.ID), recipientTask.ID), recipient.Tools, recipient.MemoryScopes), recipientLease.ID, recipientTask.ID)
	if err != nil || waiting.Status != "waiting" {
		t.Fatalf("wait for incoming request=%+v err=%v", waiting, err)
	}
	parked, _ := store.GetTask(recipientTask.ID)
	if parked.Status != "awaiting_message" || !parked.WaitingForAgentMessage || parked.WaitingMessageID != "" {
		t.Fatalf("recipient wait was not persisted: %+v", parked)
	}
	if _, err := gateway.Check(recipientLease.ID); err == nil {
		t.Fatal("recipient lease remained active after durable inbox wait")
	}
	request, err := bound.sendMessage(WithExecutionCapabilities(WithExecutionTask(WithExecutionLease(ctx, senderLease.ID), senderTask.ID), sender.Tools, sender.MemoryScopes), senderLease.ID, senderTask.ID, SendAgentMessageArgs{
		RecipientAgentID: recipient.ID, Kind: "request", Content: "Please verify the chemical symbol for Gold.",
	})
	if err != nil {
		t.Fatalf("send request to waiting recipient: %v", err)
	}
	queued, _ := store.GetTask(recipientTask.ID)
	if queued.Status != "queued" || queued.WaitingForAgentMessage || queued.ResumeMessageID != request.ID {
		t.Fatalf("request did not resume waiting recipient: %+v", queued)
	}
	if !store.ClaimTask(recipientTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim recipient after request arrival")
	}
	newLease, err := gateway.BeginContext(ctx, recipient.ID, recipientTask.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got, err := bound.waitForMessage(WithExecutionCapabilities(WithExecutionTask(WithExecutionLease(ctx, newLease.ID), recipientTask.ID), recipient.Tools, recipient.MemoryScopes), newLease.ID, recipientTask.ID)
	if err != nil || got.Status != "message" || got.Message == nil || got.Message.ID != request.ID {
		t.Fatalf("wait after request arrival=%+v err=%v", got, err)
	}
}
