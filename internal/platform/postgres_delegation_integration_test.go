//go:build integration

package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
)

func testPostgresDelegationBoundsAndConcurrentResume(t *testing.T, ctx context.Context, admin, runtime *PostgresStore, suffix string) {
	t.Helper()
	worker, err := runtime.CreateAgentWithAudit(ctx, Agent{
		Name: "ci-delegation-limit-" + suffix, Role: "worker", Model: "gemini-3.5-flash-lite",
		Tools: []string{"search_web"}, MemoryScopes: []string{"task-private"},
	}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow"})
	if err != nil {
		t.Fatalf("create delegation limit worker: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, worker.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatalf("activate delegation limit worker: %v", err)
	}

	limitParent, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "enforce a bounded child count", AgentID: "parent-orchestrator"})
	if err != nil || !runtime.ClaimTask(limitParent.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("claim delegation limit parent: task=%+v err=%v", limitParent, err)
	}
	start := make(chan struct{})
	var wait sync.WaitGroup
	var resultMu sync.Mutex
	succeeded := 0
	conflicted := 0
	unexpected := make([]error, 0)
	for i := 0; i < MaxActiveDelegatedChildren+3; i++ {
		i := i
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			childID := NewTaskID()
			manifest := SignedAgentManifest{KeyID: "ci-test-key", Signature: make([]byte, 64), Manifest: AgentManifest{
				Version: 1, TaskID: childID, ParentTaskID: limitParent.ID, AgentID: worker.ID,
				IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"},
				MemoryScopes: []string{"task-private"}, Model: worker.Model, MaxLLMCalls: 3,
				ExpiresAt: time.Now().UTC().Add(time.Hour), Nonce: newID() + newID(),
			}}
			_, createErr := runtime.CreateDelegatedTaskWithOutbox(ctx, Task{
				ID: childID, Objective: fmt.Sprintf("bounded concurrent child %d", i), AgentID: worker.ID,
				ParentTaskID: limitParent.ID, Depth: 1,
			}, manifest, AuditEvent{Actor: "parent-orchestrator", TaskID: childID, Action: "task.delegated"})
			resultMu.Lock()
			defer resultMu.Unlock()
			if createErr == nil {
				succeeded++
			} else if createErr == ErrConflict {
				conflicted++
			} else {
				unexpected = append(unexpected, createErr)
			}
		}()
	}
	close(start)
	wait.Wait()
	if succeeded != MaxActiveDelegatedChildren || conflicted != 3 || len(unexpected) != 0 {
		t.Fatalf("concurrent delegated task limit: succeeded=%d conflicts=%d unexpected=%v; want %d successes and 3 conflicts", succeeded, conflicted, unexpected, MaxActiveDelegatedChildren)
	}
	children, err := runtime.ChildTasks(ctx, limitParent.ID)
	if err != nil || len(children) != MaxActiveDelegatedChildren {
		t.Fatalf("persisted active child count=%d err=%v", len(children), err)
	}
	if !runtime.ClaimTask(children[0].ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim child to test typed result routing")
	}
	childResultContent := `{"summary":"child sends its result only to the parent"}`
	childResultDigest := sha256.Sum256([]byte(childResultContent))
	childResult := AgentMessage{ID: NewTaskID(), TaskID: children[0].ID, SenderAgentID: worker.ID, RecipientAgentID: "parent-orchestrator", Nonce: newID() + newID(), KeyID: "ci-test-key", Kind: "result", Content: childResultContent, ContentHash: hex.EncodeToString(childResultDigest[:]), Signature: make([]byte, 64), CreatedAt: time.Now().UTC()}
	malformedResult := childResult
	malformedResult.ID, malformedResult.Nonce, malformedResult.Content = NewTaskID(), newID()+newID(), `{"summary":"valid","extra":"rejected"}`
	malformedDigest := sha256.Sum256([]byte(malformedResult.Content))
	malformedResult.ContentHash = hex.EncodeToString(malformedDigest[:])
	if err := runtime.CreateAgentMessageWithAudit(ctx, malformedResult, AuditEvent{}); err == nil {
		t.Fatal("PostgreSQL accepted a typed result with an unknown payload field")
	}
	if err := runtime.CreateAgentMessageWithAudit(ctx, childResult, AuditEvent{}); err != nil {
		t.Fatalf("persist typed child result to parent: %v", err)
	}

	messageContent := "The parent assigned five bounded source checks; report only evidence-backed findings."
	messageDigest := sha256.Sum256([]byte(messageContent))
	message := AgentMessage{
		ID: NewTaskID(), TaskID: limitParent.ID, SenderAgentID: "parent-orchestrator", RecipientAgentID: worker.ID,
		Nonce: newID() + newID(), KeyID: "ci-test-key", Kind: "coordination", Content: messageContent,
		ContentHash: hex.EncodeToString(messageDigest[:]), Signature: make([]byte, 64), CreatedAt: time.Now().UTC(),
	}
	if err := runtime.CreateAgentMessageWithAudit(ctx, message, AuditEvent{Actor: "parent-orchestrator", TaskID: limitParent.ID, Action: "agent.message.sent"}); err != nil {
		t.Fatalf("persist signed parent-to-worker message: %v", err)
	}
	transcript, err := runtime.ListAgentMessagesForTaskTree(ctx, limitParent.ID, 20)
	if err != nil || len(transcript) != 2 {
		t.Fatalf("owner transcript=%+v err=%v; want parent-to-worker and child-to-parent messages", transcript, err)
	}
	transcriptIDs := map[string]bool{}
	for _, item := range transcript {
		transcriptIDs[item.ID] = true
	}
	if !transcriptIDs[childResult.ID] || !transcriptIDs[message.ID] {
		t.Fatalf("owner transcript omitted one direction of the agent conversation: %+v", transcript)
	}
	misrouted := message
	misrouted.ID, misrouted.Nonce, misrouted.Kind = NewTaskID(), newID()+newID(), "result"
	if err := runtime.CreateAgentMessageWithAudit(ctx, misrouted, AuditEvent{}); err == nil {
		t.Fatal("parent result message to a child was accepted")
	}
	inbox, err := runtime.ListAgentMessagesForAgent(ctx, worker.ID, children[0].ID, 20)
	if err != nil || len(inbox) != 1 || inbox[0].ID != message.ID || inbox[0].Content != messageContent {
		t.Fatalf("worker inbox=%+v err=%v", inbox, err)
	}
	unrelatedTask, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "unrelated task tree", AgentID: "parent-orchestrator"})
	if err != nil {
		t.Fatalf("create unrelated task tree: %v", err)
	}
	if unrelatedInbox, err := runtime.ListAgentMessagesForAgent(ctx, "parent-orchestrator", unrelatedTask.ID, 20); err != nil || len(unrelatedInbox) != 0 {
		t.Fatalf("unrelated task tree observed an agent message: %+v err=%v", unrelatedInbox, err)
	}
	// Verify message and audit append are atomic. The row must not survive if
	// the restricted runtime role cannot append its matching audit event.
	rollbackMessage := message
	rollbackMessage.ID, rollbackMessage.Nonce = NewTaskID(), newID()+newID()
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("revoke audit insert for agent-message rollback test: %v", err)
	}
	if err := runtime.CreateAgentMessageWithAudit(ctx, rollbackMessage, AuditEvent{Actor: "parent-orchestrator", TaskID: limitParent.ID, Action: "agent.message.sent"}); err == nil {
		t.Fatal("agent message persisted without its required audit record")
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insert after agent-message rollback test: %v", err)
	}
	inbox, err = runtime.ListAgentMessagesForAgent(ctx, worker.ID, children[0].ID, 20)
	if err != nil || len(inbox) != 1 || inbox[0].ID != message.ID {
		t.Fatalf("agent-message row survived audit rollback: inbox=%+v err=%v", inbox, err)
	}
	var mutableMessageRows bool
	if err := admin.pool.QueryRow(ctx, `select has_table_privilege('kavachflow_runtime','agent_messages','UPDATE') or has_table_privilege('kavachflow_runtime','agent_messages','DELETE')`).Scan(&mutableMessageRows); err != nil {
		t.Fatal(err)
	}
	if mutableMessageRows {
		t.Fatal("runtime role can mutate or delete append-only agent messages")
	}

	resumeParent, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "resume once after all reviewed child reports", AgentID: "parent-orchestrator"})
	if err != nil || !runtime.ClaimTask(resumeParent.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("claim resume parent: task=%+v err=%v", resumeParent, err)
	}
	childIDs := make([]string, 2)
	for i := range childIDs {
		childID := NewTaskID()
		manifest := SignedAgentManifest{KeyID: "ci-test-key", Signature: make([]byte, 64), Manifest: AgentManifest{
			Version: 1, TaskID: childID, ParentTaskID: resumeParent.ID, AgentID: worker.ID,
			IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"},
			MemoryScopes: []string{"task-private"}, Model: worker.Model, MaxLLMCalls: 3,
			ExpiresAt: time.Now().UTC().Add(time.Hour), Nonce: newID() + newID(),
		}}
		if _, err := runtime.CreateDelegatedTaskWithOutbox(ctx, Task{
			ID: childID, Objective: fmt.Sprintf("concurrent verification child %d", i), AgentID: worker.ID,
			ParentTaskID: resumeParent.ID, Depth: 1,
		}, manifest, AuditEvent{Actor: "parent-orchestrator", TaskID: childID, Action: "task.delegated"}); err != nil {
			t.Fatalf("create concurrent verification child %d: %v", i, err)
		}
		childIDs[i] = childID
	}
	parentOutput := MemoryRecord{ID: "ci-concurrent-parent-" + suffix, Scope: "task-private", Category: "agent-output", Content: "delegate", Creator: "parent-orchestrator", SourceTask: resumeParent.ID, Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	// Requesting awaiting_verification must not bypass the repository's
	// pending-child gate. The transaction promotes this to awaiting_children.
	if err := runtime.CompleteTaskWithMemoryAndAuditStatus(ctx, resumeParent.ID, parentOutput, AuditEvent{Actor: "parent-orchestrator", TaskID: resumeParent.ID, Action: "task.agent_output"}, "awaiting_verification"); err != nil {
		t.Fatalf("complete parent with pending children: %v", err)
	}
	if current, found := runtime.GetTask(resumeParent.ID); !found || current.Status != "awaiting_children" {
		t.Fatalf("repository allowed parent to bypass pending-child gate: task=%+v found=%v", current, found)
	}
	for i, childID := range childIDs {
		if !runtime.ClaimTask(childID, time.Now().Add(-time.Minute)) {
			t.Fatalf("claim verification child %d", i)
		}
		childOutput := MemoryRecord{ID: fmt.Sprintf("ci-concurrent-child-%s-%d", suffix, i), Scope: "task-private", Category: "agent-output", Content: "verified output", Creator: worker.ID, SourceTask: childID, Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
		if err := runtime.CompleteTaskWithMemoryAndAudit(ctx, childID, childOutput, AuditEvent{Actor: worker.ID, TaskID: childID, Action: "task.agent_output"}); err != nil {
			t.Fatalf("persist verification child %d output: %v", i, err)
		}
	}

	// Hold both verification transactions after they have updated distinct child
	// rows and before they inspect sibling status. Under READ COMMITTED this
	// exposes a missing parent-row serialization lock as a lost parent wakeup.
	functionName := "ci_pause_child_verify_" + strings.ReplaceAll(suffix, "-", "_")
	triggerName := "ci_pause_child_verify_trigger_" + strings.ReplaceAll(suffix, "-", "_")
	createFunction := fmt.Sprintf(`create function %s() returns trigger language plpgsql as $$ begin if new.action='task.verified' then perform pg_sleep(0.35); end if; return new; end $$`, functionName)
	if _, err := admin.pool.Exec(ctx, createFunction); err != nil {
		t.Fatalf("create concurrent verification delay trigger function: %v", err)
	}
	if _, err := admin.pool.Exec(ctx, fmt.Sprintf(`create trigger %s before insert on audit_events for each row execute function %s()`, triggerName, functionName)); err != nil {
		t.Fatalf("create concurrent verification delay trigger: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = admin.pool.Exec(cleanupCtx, fmt.Sprintf(`drop trigger if exists %s on audit_events`, triggerName))
		_, _ = admin.pool.Exec(cleanupCtx, fmt.Sprintf(`drop function if exists %s()`, functionName))
	})

	verifyStart := make(chan struct{})
	verifyResults := make(chan error, len(childIDs))
	for index, childID := range childIDs {
		index, childID := index, childID
		go func() {
			<-verifyStart
			decision, note := "accept", "owner reviewed concurrently"
			if index == 1 {
				decision, note = "reject", "owner rejected unsubstantiated source"
			}
			verifyResults <- runtime.VerifyTaskWithAudit(ctx, childID, decision, note, AuditEvent{Actor: "owner", TaskID: childID, Action: "task.verified"})
		}()
	}
	close(verifyStart)
	for range childIDs {
		if err := <-verifyResults; err != nil {
			t.Fatalf("concurrent child verification: %v", err)
		}
	}
	reports, err := runtime.ChildReports(ctx, resumeParent.ID)
	if err != nil || len(reports) != len(childIDs) {
		t.Fatalf("load durable PostgreSQL child reports: reports=%+v err=%v", reports, err)
	}
	for _, report := range reports {
		if report.Output == nil || report.Output.Content != "verified output" {
			t.Fatalf("PostgreSQL child output missing: %+v", report)
		}
		if report.Task.Status == "rejected" && report.VerificationNote != "owner rejected unsubstantiated source" {
			t.Fatalf("PostgreSQL owner rejection note missing: %+v", report)
		}
	}
	parent, found := runtime.GetTask(resumeParent.ID)
	if !found || parent.Status != "queued" {
		t.Fatalf("parent remained stuck after all child verifications: task=%+v found=%v", parent, found)
	}
	resumeOutbox, err := runtime.PendingOutbox(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	resumeEvents := 0
	for _, event := range resumeOutbox {
		if event.Type == "task.resume" && event.TaskID == resumeParent.ID {
			resumeEvents++
		}
	}
	if resumeEvents != 1 {
		t.Fatalf("parent resume outbox events=%d want exactly 1", resumeEvents)
	}
	// Parent aggregation must propagate repository failures rather than treating
	// a permission/query failure as an empty child-report set.
	if _, err := admin.pool.Exec(ctx, `revoke select on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("revoke audit read for child-report failure test: %v", err)
	}
	if _, err := runtime.ChildReports(ctx, resumeParent.ID); err == nil {
		t.Fatal("child report query hid an audit-read permission failure")
	}
	if _, err := admin.pool.Exec(ctx, `grant select on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit read after child-report failure test: %v", err)
	}

	// A failed child and a reviewed sibling may both finish before the parent
	// commits its first result. The parent must queue one resume instead of
	// entering awaiting_children after the terminal events have already passed.
	raceParent, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "handle children that finish before the parent result", AgentID: "parent-orchestrator"})
	if err != nil || !runtime.ClaimTask(raceParent.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("claim parent for pre-completed children: task=%+v err=%v", raceParent, err)
	}
	raceChildIDs := make([]string, 2)
	for i := range raceChildIDs {
		childID := NewTaskID()
		manifest := SignedAgentManifest{KeyID: "ci-test-key", Signature: make([]byte, 64), Manifest: AgentManifest{
			Version: 1, TaskID: childID, ParentTaskID: raceParent.ID, AgentID: worker.ID,
			IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"},
			MemoryScopes: []string{"task-private"}, Model: worker.Model, MaxLLMCalls: 3,
			ExpiresAt: time.Now().UTC().Add(time.Hour), Nonce: newID() + newID(),
		}}
		if _, err := runtime.CreateDelegatedTaskWithOutbox(ctx, Task{
			ID: childID, Objective: fmt.Sprintf("pre-completed child %d", i), AgentID: worker.ID,
			ParentTaskID: raceParent.ID, Depth: 1,
		}, manifest, AuditEvent{Actor: "parent-orchestrator", TaskID: childID, Action: "task.delegated"}); err != nil {
			t.Fatalf("create pre-completed child %d: %v", i, err)
		}
		raceChildIDs[i] = childID
	}
	const terminalFailure = "child exhausted bounded execution attempts"
	if err := runtime.MarkTaskFailedWithAudit(ctx, raceChildIDs[0], terminalFailure, AuditEvent{Actor: "system", TaskID: raceChildIDs[0], Action: "task.failed"}); err != nil {
		t.Fatalf("mark first child failed: %v", err)
	}
	if !runtime.ClaimTask(raceChildIDs[1], time.Now().Add(-time.Minute)) {
		t.Fatal("claim pre-completed sibling failed")
	}
	siblingOutput := MemoryRecord{ID: "ci-precompleted-sibling-" + suffix, Scope: "task-private", Category: "agent-output", Content: "reviewed sibling output", Creator: worker.ID, SourceTask: raceChildIDs[1], Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := runtime.CompleteTaskWithMemoryAndAudit(ctx, raceChildIDs[1], siblingOutput, AuditEvent{Actor: worker.ID, TaskID: raceChildIDs[1], Action: "task.agent_output"}); err != nil {
		t.Fatalf("persist pre-completed sibling output: %v", err)
	}
	if err := runtime.VerifyTaskWithAudit(ctx, raceChildIDs[1], "accept", "reviewed before parent result", AuditEvent{Actor: "owner", TaskID: raceChildIDs[1], Action: "task.verified"}); err != nil {
		t.Fatalf("verify pre-completed sibling: %v", err)
	}
	parentOutput = MemoryRecord{ID: "ci-parent-after-child-terminals-" + suffix, Scope: "task-private", Category: "agent-output", Content: "parent first pass", Creator: "parent-orchestrator", SourceTask: raceParent.ID, Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := runtime.CompleteTaskWithMemoryAndAuditStatus(ctx, raceParent.ID, parentOutput, AuditEvent{Actor: "parent-orchestrator", TaskID: raceParent.ID, Action: "task.agent_output"}, "awaiting_children"); err != nil {
		t.Fatalf("complete parent after child terminal states: %v", err)
	}
	racedState, found := runtime.GetTask(raceParent.ID)
	if !found || racedState.Status != "queued" {
		t.Fatalf("parent did not queue after all children were already terminal: task=%+v found=%v", racedState, found)
	}
	racedReports, err := runtime.ChildReports(ctx, raceParent.ID)
	if err != nil || len(racedReports) != 2 {
		t.Fatalf("load pre-completed child reports: reports=%+v err=%v", racedReports, err)
	}
	if racedReports[0].Task.Status == "failed" && racedReports[0].FailureReason != terminalFailure {
		t.Fatalf("terminal failure reason missing from PostgreSQL child report: %+v", racedReports[0])
	}
	if racedReports[1].Output == nil || racedReports[1].Output.Content != "reviewed sibling output" {
		t.Fatalf("pre-completed sibling output missing: %+v", racedReports[1])
	}
	resumeOutbox, err = runtime.PendingOutbox(ctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	resumeEvents = 0
	for _, event := range resumeOutbox {
		if event.Type == "task.resume" && event.TaskID == raceParent.ID {
			resumeEvents++
		}
	}
	if resumeEvents != 1 {
		t.Fatalf("pre-completed children parent resume events=%d want exactly 1", resumeEvents)
	}
	dependent, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "blocked by failed child", AgentID: "parent-orchestrator", Dependencies: []string{raceChildIDs[0]}})
	if err != nil {
		t.Fatalf("create task dependent on failed child: %v", err)
	}
	if _, err := runtime.TaskDependenciesSatisfied(ctx, dependent.ID); !errors.Is(err, ErrDependencyFailed) {
		t.Fatalf("failed dependency lookup error=%v want ErrDependencyFailed", err)
	}
	testPostgresParentCompletionDelegationSerialization(t, ctx, runtime, worker, suffix)
	testPostgresFileClaimsAndMergeProposals(t, ctx, admin, runtime, suffix)
}

func testPostgresParentCompletionDelegationSerialization(t *testing.T, ctx context.Context, runtime *PostgresStore, worker Agent, suffix string) {
	t.Helper()
	for iteration := 0; iteration < 8; iteration++ {
		parent, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: fmt.Sprintf("serialize concurrent delegation and completion %s/%d", suffix, iteration), AgentID: "parent-orchestrator"})
		if err != nil || !runtime.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
			t.Fatalf("iteration %d: create/claim parent: task=%+v err=%v", iteration, parent, err)
		}
		childID := NewTaskID()
		manifest := SignedAgentManifest{KeyID: "ci-test-key", Signature: make([]byte, 64), Manifest: AgentManifest{
			Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: worker.ID,
			IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"search_web"},
			MemoryScopes: []string{"task-private"}, Model: worker.Model, MaxLLMCalls: 3,
			ExpiresAt: time.Now().UTC().Add(time.Hour), Nonce: newID() + newID(),
		}}
		start := make(chan struct{})
		var wait sync.WaitGroup
		var delegated Task
		var delegationErr, completionErr error
		parentOutput := MemoryRecord{ID: "ci-parent-race-" + suffix + fmt.Sprintf("-%d", iteration), Scope: "task-private", Category: "agent-output", Content: "first parent pass", Creator: "parent-orchestrator", SourceTask: parent.ID, Confidence: 0.5, Version: 1, Status: "active", CreatedAt: time.Now(), UpdatedAt: time.Now()}
		wait.Add(2)
		go func() {
			defer wait.Done()
			<-start
			delegated, delegationErr = runtime.CreateDelegatedTaskWithOutbox(ctx, Task{
				ID: childID, Objective: "child committed only while parent remains running", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1,
			}, manifest, AuditEvent{Actor: "parent-orchestrator", TaskID: childID, Action: "task.delegated"})
		}()
		go func() {
			defer wait.Done()
			<-start
			completionErr = runtime.CompleteTaskWithMemoryAndAuditStatus(ctx, parent.ID, parentOutput, AuditEvent{Actor: "parent-orchestrator", TaskID: parent.ID, Action: "task.agent_output"}, "awaiting_verification")
		}()
		close(start)
		wait.Wait()
		if completionErr != nil {
			t.Fatalf("iteration %d: parent completion failed: %v", iteration, completionErr)
		}
		current, found := runtime.GetTask(parent.ID)
		if !found {
			t.Fatalf("iteration %d: completed parent disappeared", iteration)
		}
		_, childExists := runtime.GetTask(childID)
		if childExists {
			if delegationErr != nil || delegated.Status != "queued" {
				t.Fatalf("iteration %d: child persistence result task=%+v err=%v", iteration, delegated, delegationErr)
			}
			if current.Status != "awaiting_children" {
				t.Fatalf("iteration %d: pending child exists while parent entered %q", iteration, current.Status)
			}
		} else {
			if !errors.Is(delegationErr, ErrConflict) {
				t.Fatalf("iteration %d: child was not committed but delegation error=%v, want ErrConflict", iteration, delegationErr)
			}
			if current.Status != "awaiting_verification" {
				t.Fatalf("iteration %d: no child committed but parent status=%q", iteration, current.Status)
			}
		}
	}
}

func testPostgresFileClaimsAndMergeProposals(t *testing.T, ctx context.Context, admin, runtime *PostgresStore, suffix string) {
	t.Helper()
	worker, err := runtime.CreateAgentWithAudit(ctx, Agent{
		Name: "ci-file-claims-" + suffix, Role: "worker", Model: "gemini-3.5-flash-lite",
		Tools: []string{"claim_workspace_file", "release_workspace_file", "propose_artifact_merge"}, MemoryScopes: []string{"task-private"},
	}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow"})
	if err != nil {
		t.Fatalf("create workspace claim worker: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, worker.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatalf("activate workspace claim worker: %v", err)
	}
	parent, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "serialize workspace file claims", AgentID: "parent-orchestrator"})
	if err != nil || !runtime.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("claim workspace parent: task=%+v err=%v", parent, err)
	}
	childIDs := make([]string, 2)
	for i := range childIDs {
		childID := NewTaskID()
		manifest := SignedAgentManifest{KeyID: "ci-file-claim-key", Signature: make([]byte, 64), Manifest: AgentManifest{
			Version: 1, TaskID: childID, ParentTaskID: parent.ID, AgentID: worker.ID,
			IssuerAgentID: "parent-orchestrator", AllowedTools: []string{"claim_workspace_file"},
			MemoryScopes: []string{"task-private"}, Model: worker.Model, MaxLLMCalls: 3,
			ExpiresAt: time.Now().UTC().Add(time.Hour), Nonce: newID() + newID(),
		}}
		if _, err := runtime.CreateDelegatedTaskWithOutbox(ctx, Task{
			ID: childID, Objective: fmt.Sprintf("claim source file %d", i), AgentID: worker.ID,
			ParentTaskID: parent.ID, Depth: 1, Acceptance: []string{"tests pass"},
		}, manifest, AuditEvent{Actor: "parent-orchestrator", TaskID: childID, Action: "task.delegated"}); err != nil {
			t.Fatalf("create file claim child %d: %v", i, err)
		}
		if !runtime.ClaimTask(childID, time.Now().Add(-time.Minute)) {
			t.Fatalf("claim file claim child %d", i)
		}
		childIDs[i] = childID
	}

	start := make(chan struct{})
	results := make(chan error, len(childIDs))
	claimIDs := make(chan string, len(childIDs))
	for _, childID := range childIDs {
		childID := childID
		go func() {
			<-start
			claimID := NewTaskID()
			_, createErr := runtime.CreateFileClaimWithAudit(ctx, FileClaim{
				ID: claimID, TaskID: childID, AgentID: worker.ID, Path: "src/main.go", ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
			}, AuditEvent{Actor: worker.ID, TaskID: childID, Action: "workspace.file_claimed"})
			if createErr == nil {
				claimIDs <- claimID
			}
			results <- createErr
		}()
	}
	close(start)
	successes, conflicts := 0, 0
	for range childIDs {
		if err := <-results; err == nil {
			successes++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatalf("concurrent file claim error: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent path claim results successes=%d conflicts=%d want one each", successes, conflicts)
	}
	claimID := <-claimIDs
	claims, err := runtime.FileClaimsForTaskTree(ctx, parent.ID)
	if err != nil || len(claims) != 1 || claims[0].Status != "active" || claims[0].Path != "src/main.go" {
		t.Fatalf("task-tree file claims=%+v err=%v", claims, err)
	}
	if err := runtime.ReleaseFileClaimWithAudit(ctx, claimID, worker.ID, AuditEvent{Actor: worker.ID}); err != nil {
		t.Fatalf("release worker file claim: %v", err)
	}
	if err := runtime.ReleaseFileClaimWithAudit(ctx, claimID, worker.ID, AuditEvent{Actor: worker.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate release error=%v want conflict", err)
	}

	proposalClaim, err := runtime.CreateFileClaimWithAudit(ctx, FileClaim{
		ID: NewTaskID(), TaskID: childIDs[0], AgentID: worker.ID, Path: "src/main.go", ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
	}, AuditEvent{Actor: worker.ID, TaskID: childIDs[0], Action: "workspace.file_claimed"})
	if err != nil {
		t.Fatalf("reacquire released path: %v", err)
	}
	content := "package reviewed\n"
	digest := sha256.Sum256([]byte(content))
	digestHex := hex.EncodeToString(digest[:])
	proposal, err := runtime.CreateMergeProposalWithAudit(ctx, MergeProposal{
		ID: NewTaskID(), TaskID: childIDs[0], AgentID: worker.ID, ClaimID: proposalClaim.ID,
		ArtifactID: "sha256:" + digestHex, ContentSHA256: digestHex,
		BaseSHA256: strings.Repeat("b", 64),
	}, AuditEvent{Actor: worker.ID, TaskID: childIDs[0], Action: "workspace.merge_proposed"})
	if err != nil || proposal.Status != "pending" || proposal.TargetPath != "src/main.go" {
		t.Fatalf("create durable merge proposal=%+v err=%v", proposal, err)
	}
	makeTypedMessage := func(kind, content string) AgentMessage {
		id := NewTaskID()
		digest := sha256.Sum256([]byte(content))
		return AgentMessage{ID: id, TaskID: childIDs[0], SenderAgentID: worker.ID, RecipientAgentID: "parent-orchestrator", Nonce: id + strings.Repeat("n", 8), KeyID: "ci-file-claim-key", Kind: kind, Content: content, ContentHash: hex.EncodeToString(digest[:]), Signature: make([]byte, 64), CreatedAt: time.Now().UTC()}
	}
	badReference := makeTypedMessage("result", `{"summary":"change ready","artifacts":[{"proposal_id":"`+proposal.ID+`","content_sha256":"`+strings.Repeat("0", 64)+`"}]}`)
	if err := runtime.CreateAgentMessageWithAudit(ctx, badReference, AuditEvent{}); err == nil {
		t.Fatal("PostgreSQL accepted a result artifact reference with a mismatched digest")
	}
	validReference := makeTypedMessage("result", `{"summary":"change ready","artifacts":[{"proposal_id":"`+proposal.ID+`","content_sha256":"`+digestHex+`"}]}`)
	if err := runtime.CreateAgentMessageWithAudit(ctx, validReference, AuditEvent{}); err != nil {
		t.Fatalf("PostgreSQL rejected a result reference to its task-tree proposal: %v", err)
	}
	evidencePassage := "PostgreSQL verified evidence passage"
	evidenceDigest := sha256.Sum256([]byte(evidencePassage))
	evidenceHash := hex.EncodeToString(evidenceDigest[:])
	const evidenceID = "0123456789abcdef01234567"
	if err := runtime.PutEvidenceSource(ctx, evidence.Source{ID: evidenceID, Passage: evidencePassage, ContentHash: evidenceHash, RetrievedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("persist evidence reference fixture: %v", err)
	}
	evidenceMessage := makeTypedMessage("result", `{"summary":"source-backed result","evidence":[{"evidence_id":"`+evidenceID+`","content_hash":"`+evidenceHash+`"}]}`)
	if err := runtime.CreateAgentMessageWithAudit(ctx, evidenceMessage, AuditEvent{}); err != nil {
		t.Fatalf("PostgreSQL rejected a valid evidence reference: %v", err)
	}
	badEvidenceMessage := makeTypedMessage("result", `{"summary":"source-backed result","evidence":[{"evidence_id":"`+evidenceID+`","content_hash":"`+strings.Repeat("0", 64)+`"}]}`)
	if err := runtime.CreateAgentMessageWithAudit(ctx, badEvidenceMessage, AuditEvent{}); err == nil {
		t.Fatal("PostgreSQL accepted an evidence reference with a mismatched content hash")
	}
	badCriterion := makeTypedMessage("review_request", `{"summary":"review tests","criteria":[2],"questions":["Did the tests pass?"]}`)
	if err := runtime.CreateAgentMessageWithAudit(ctx, badCriterion, AuditEvent{}); err == nil {
		t.Fatal("PostgreSQL accepted a review request for a nonexistent acceptance criterion")
	}
	validCriterion := makeTypedMessage("review_request", `{"summary":"review tests","criteria":[1],"questions":["Did the tests pass?"]}`)
	if err := runtime.CreateAgentMessageWithAudit(ctx, validCriterion, AuditEvent{}); err != nil {
		t.Fatalf("PostgreSQL rejected a valid acceptance-criterion reference: %v", err)
	}
	if err := runtime.ReviewMergeProposalWithAudit(ctx, proposal.ID, "approve", "owner verified exact artifact hash and base", AuditEvent{Actor: "owner"}); err != nil {
		t.Fatalf("owner approve merge proposal: %v", err)
	}
	if err := runtime.ReviewMergeProposalWithAudit(ctx, proposal.ID, "reject", "duplicate", AuditEvent{Actor: "owner"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate merge review error=%v want conflict", err)
	}
	if err := runtime.MarkMergeProposalAppliedWithAudit(ctx, proposal.ID, AuditEvent{Actor: "owner"}); err != nil {
		t.Fatalf("mark merge proposal applied: %v", err)
	}
	storedProposal, found, err := runtime.GetMergeProposal(ctx, proposal.ID)
	if err != nil || !found || storedProposal.Status != "applied" || storedProposal.ReviewNote != "owner verified exact artifact hash and base" {
		t.Fatalf("reloaded applied proposal=%+v found=%v err=%v", storedProposal, found, err)
	}
	proposals, err := runtime.MergeProposalsForTaskTree(ctx, parent.ID)
	if err != nil || len(proposals) != 1 || proposals[0].ID != proposal.ID {
		t.Fatalf("task-tree merge proposals=%+v err=%v", proposals, err)
	}
	inventory, err := runtime.ListMergeProposals(ctx, time.Time{}, "", 1)
	if err != nil || len(inventory) != 1 || inventory[0].ID != proposal.ID {
		t.Fatalf("bounded owner artifact inventory=%+v err=%v", inventory, err)
	}

	// Claim creation and its audit event are one transaction.
	if _, err := admin.pool.Exec(ctx, `revoke insert on audit_events from kavachflow_runtime`); err != nil {
		t.Fatalf("revoke audit insert for claim rollback test: %v", err)
	}
	rollbackID := NewTaskID()
	if _, err := runtime.CreateFileClaimWithAudit(ctx, FileClaim{
		ID: rollbackID, TaskID: childIDs[1], AgentID: worker.ID, Path: "src/rollback.go", ExpiresAt: time.Now().UTC().Add(time.Minute),
	}, AuditEvent{Actor: worker.ID}); err == nil {
		t.Fatal("file claim persisted without its matching audit event")
	}
	if _, err := admin.pool.Exec(ctx, `grant insert on audit_events to kavachflow_runtime`); err != nil {
		t.Fatalf("restore audit insert after file claim rollback test: %v", err)
	}
	var rollbackExists bool
	if err := admin.pool.QueryRow(ctx, `select exists(select 1 from file_claims where id=$1)`, rollbackID).Scan(&rollbackExists); err != nil || rollbackExists {
		t.Fatalf("file claim survived audit rollback: exists=%v err=%v", rollbackExists, err)
	}
	var canDeleteClaims, canDeleteProposals bool
	if err := admin.pool.QueryRow(ctx, `select has_table_privilege('kavachflow_runtime','file_claims','DELETE'),has_table_privilege('kavachflow_runtime','merge_proposals','DELETE')`).Scan(&canDeleteClaims, &canDeleteProposals); err != nil {
		t.Fatal(err)
	}
	if canDeleteClaims || canDeleteProposals {
		t.Fatalf("runtime role can delete workspace records: file_claims=%v merge_proposals=%v", canDeleteClaims, canDeleteProposals)
	}

	// Corrupt ancestry must terminate promptly, not recurse forever. Although
	// application writes reject this hierarchy, database corruption or a
	// privileged repair should still fail closed at every recursive read path.
	if _, err := admin.pool.Exec(ctx, `update tasks set parent_task_id=id,delegation_depth=1 where id=$1`, childIDs[0]); err != nil {
		t.Fatalf("create disposable self-parent cycle fixture: %v", err)
	}
	cycleCtx, cancelCycle := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancelCycle()
	if _, err := runtime.FileClaimsForTaskTree(cycleCtx, childIDs[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("file-claim ancestry cycle error=%v, want ErrNotFound without recursive timeout", err)
	}
	if _, err := runtime.MergeProposalsForTaskTree(cycleCtx, childIDs[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("merge-proposal ancestry cycle error=%v, want ErrNotFound without recursive timeout", err)
	}
	if _, err := runtime.ListAgentMessagesForAgent(cycleCtx, worker.ID, childIDs[0], 10); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("message inbox ancestry cycle error=%v, want bounded participant denial", err)
	}
	cycleContent := "cycle ancestry must fail closed"
	cycleDigest := sha256.Sum256([]byte(cycleContent))
	cycleMessage := AgentMessage{ID: NewTaskID(), TaskID: childIDs[0], SenderAgentID: worker.ID, RecipientAgentID: "parent-orchestrator", Nonce: newID() + newID(), KeyID: "ci-test-key", Kind: "coordination", Content: cycleContent, ContentHash: hex.EncodeToString(cycleDigest[:]), Signature: make([]byte, 64), CreatedAt: time.Now().UTC()}
	if err := runtime.CreateAgentMessageWithAudit(cycleCtx, cycleMessage, AuditEvent{}); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("message creation ancestry cycle error=%v, want bounded participant denial", err)
	}
	if _, err := runtime.CreateFileClaimWithAudit(cycleCtx, FileClaim{ID: NewTaskID(), TaskID: childIDs[0], AgentID: worker.ID, Path: "cycle.go", ExpiresAt: time.Now().UTC().Add(time.Minute)}, AuditEvent{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("file-claim lock ancestry cycle error=%v, want ErrNotFound", err)
	}
	if _, err := admin.pool.Exec(ctx, `update tasks set parent_task_id=null,delegation_depth=0 where id=$1`, childIDs[0]); err != nil {
		t.Fatalf("restore disposable task-cycle fixture: %v", err)
	}
}

func testPostgresAgentMessageHandoff(t *testing.T, ctx context.Context, runtime *PostgresStore, suffix string) {
	t.Helper()
	worker, err := runtime.CreateAgentWithAudit(ctx, Agent{
		Name: "ci-message-handoff-" + suffix, Role: "worker", Model: "gemini-3.5-flash-lite",
		Tools: []string{"send_agent_message", "read_agent_messages", "wait_agent_reply", "wait_agent_message"}, MemoryScopes: []string{"task-private"},
	}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow"})
	if err != nil {
		t.Fatalf("create message handoff worker: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, worker.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatalf("activate message handoff worker: %v", err)
	}
	parent, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "coordinate source checks", AgentID: "parent-orchestrator"})
	if err != nil || !runtime.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("create and claim message handoff parent: task=%+v err=%v", parent, err)
	}
	child, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "verify source", AgentID: worker.ID, ParentTaskID: parent.ID, Depth: 1})
	if err != nil || !runtime.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("create and claim message handoff child: task=%+v err=%v", child, err)
	}

	// The message-tree advisory lock is transaction-scoped and shared by
	// writers, requester waits, recipient waits, and child terminal transitions.
	lockTx, err := runtime.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := runtime.lockAgentMessageTree(ctx, lockTx, child.ID)
	if err != nil {
		_ = lockTx.Rollback(ctx)
		t.Fatalf("acquire task-tree advisory lock: %v", err)
	}
	probeTx, err := runtime.pool.Begin(ctx)
	if err != nil {
		_ = lockTx.Rollback(ctx)
		t.Fatal(err)
	}
	var acquired bool
	if err := probeTx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended($1,0))`, rootID).Scan(&acquired); err != nil || acquired {
		_ = probeTx.Rollback(ctx)
		_ = lockTx.Rollback(ctx)
		t.Fatalf("task-tree advisory lock was not exclusive across transactions: acquired=%t err=%v", acquired, err)
	}
	if err := lockTx.Commit(ctx); err != nil {
		_ = probeTx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := probeTx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended($1,0))`, rootID).Scan(&acquired); err != nil || !acquired {
		_ = probeTx.Rollback(ctx)
		t.Fatalf("task-tree advisory lock was not released at transaction end: acquired=%t err=%v", acquired, err)
	}
	if err := probeTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if _, waiting, err := runtime.WaitForAgentMessage(ctx, child.ID, worker.ID, AuditEvent{}); err != nil || !waiting {
		t.Fatalf("PostgreSQL recipient inbox wait=%t err=%v", waiting, err)
	}
	waitingRecipient, ok := runtime.GetTask(child.ID)
	if !ok || waitingRecipient.Status != "awaiting_message" || !waitingRecipient.WaitingForAgentMessage || waitingRecipient.WaitingMessageID != "" {
		t.Fatalf("PostgreSQL recipient did not durably wait for inbound request: %+v found=%v", waitingRecipient, ok)
	}
	makeMessage := func(taskID, senderID, recipientID, kind, inReplyTo, content string) AgentMessage {
		digest := sha256.Sum256([]byte(content))
		return AgentMessage{
			ID: NewTaskID(), TaskID: taskID, SenderAgentID: senderID, RecipientAgentID: recipientID,
			Nonce: newID() + newID(), KeyID: "ci-message-handoff-key", Kind: kind, InReplyTo: inReplyTo,
			Content: content, ContentHash: hex.EncodeToString(digest[:]), Signature: make([]byte, 64), CreatedAt: time.Now().UTC(),
		}
	}

	request := makeMessage(parent.ID, "parent-orchestrator", worker.ID, "request", "", "Verify whether source A supports the claim.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, request, AuditEvent{}); err != nil {
		t.Fatalf("persist PostgreSQL request: %v", err)
	}
	recipientQueued, ok := runtime.GetTask(child.ID)
	if !ok || recipientQueued.Status != "queued" || recipientQueued.ResumeMessageID != request.ID {
		t.Fatalf("PostgreSQL incoming request did not queue recipient: %+v found=%v", recipientQueued, ok)
	}
	if !runtime.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim recipient task after incoming request wake")
	}
	claimedRecipient, ok := runtime.GetTask(child.ID)
	if !ok || claimedRecipient.Status != "running" || claimedRecipient.ResumeMessageID != request.ID || claimedRecipient.WaitingForAgentMessage {
		t.Fatalf("PostgreSQL recipient claim consumed incoming request pointer too early: %+v", claimedRecipient)
	}
	returnedRequest, waiting, err := runtime.WaitForAgentMessage(ctx, child.ID, worker.ID, AuditEvent{})
	if err != nil || waiting || returnedRequest.ID != request.ID {
		t.Fatalf("PostgreSQL already-arrived request=%+v waiting=%t err=%v", returnedRequest, waiting, err)
	}
	if messages, err := runtime.ListAgentMessagesForAgent(ctx, worker.ID, child.ID, 20); err != nil || len(messages) != 1 || messages[0].ID != request.ID {
		t.Fatalf("recipient inbox after request=%+v err=%v", messages, err)
	}
	if _, waiting, err := runtime.WaitForAgentReply(ctx, parent.ID, "parent-orchestrator", request.ID, AuditEvent{}); err != nil || !waiting {
		t.Fatalf("PostgreSQL wait did not park parent: waiting=%t err=%v", waiting, err)
	}
	parked, ok := runtime.GetTask(parent.ID)
	if !ok || parked.Status != "awaiting_message" || parked.WaitingMessageID != request.ID {
		t.Fatalf("PostgreSQL parent wait state=%+v found=%v", parked, ok)
	}
	reply := makeMessage(child.ID, worker.ID, "parent-orchestrator", "reply", request.ID, "Source A supports the narrower claim only.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, reply, AuditEvent{}); err != nil {
		t.Fatalf("persist PostgreSQL reply: %v", err)
	}
	resumed, ok := runtime.GetTask(parent.ID)
	if !ok || resumed.Status != "queued" || resumed.WaitingMessageID != "" || resumed.ResumeMessageID != reply.ID || resumed.ClaimGeneration != parked.ClaimGeneration {
		t.Fatalf("PostgreSQL parent wake state=%+v found=%v", resumed, ok)
	}
	outbox, err := runtime.PendingOutbox(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var wakeFound, requestWakeFound bool
	for _, event := range outbox {
		if event.Type == "task.resume" && event.TaskID == parent.ID {
			wakeFound = true
		}
		if event.Type == "task.resume" && event.TaskID == child.ID {
			requestWakeFound = true
		}
	}
	if !wakeFound {
		t.Fatal("PostgreSQL reply transaction did not write task.resume to the requester's outbox")
	}
	if !requestWakeFound {
		t.Fatal("PostgreSQL request transaction did not write task.resume to the recipient's outbox")
	}
	if duplicate := makeMessage(child.ID, worker.ID, "parent-orchestrator", "reply", request.ID, "A second reply must be rejected."); runtime.CreateAgentMessageWithAudit(ctx, duplicate, AuditEvent{}) == nil {
		t.Fatal("PostgreSQL accepted more than one reply for a request")
	}
	storedReply, found, err := runtime.GetAgentMessage(ctx, reply.ID)
	if err != nil || !found || storedReply.InReplyTo != request.ID || storedReply.Content != reply.Content {
		t.Fatalf("stored reply correlation=%+v found=%v err=%v", storedReply, found, err)
	}

	// Prove the other ordering: reply commits first; wait returns the reply
	// directly and leaves the task running instead of losing or duplicating it.
	if !runtime.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("reclaim parent for early-reply case")
	}
	earlyRequest := makeMessage(parent.ID, "parent-orchestrator", worker.ID, "request", "", "Check a second source.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, earlyRequest, AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	if !runtime.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim recipient after second incoming request")
	}
	earlyReply := makeMessage(child.ID, worker.ID, "parent-orchestrator", "reply", earlyRequest.ID, "The second source is current and relevant.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, earlyReply, AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	returned, waiting, err := runtime.WaitForAgentReply(ctx, parent.ID, "parent-orchestrator", earlyRequest.ID, AuditEvent{})
	if err != nil || waiting || returned.ID != earlyReply.ID {
		t.Fatalf("early PostgreSQL reply=%+v waiting=%t err=%v", returned, waiting, err)
	}
	stillRunning, _ := runtime.GetTask(parent.ID)
	if stillRunning.Status != "running" || stillRunning.WaitingMessageID != "" {
		t.Fatalf("early reply changed running task state: %+v", stillRunning)
	}

	// An already-available outbound reply must not take priority over a new
	// unanswered incoming request. The parent remains running after the
	// early-reply check above, so it can send this next request directly.
	priorityRequest := makeMessage(parent.ID, "parent-orchestrator", worker.ID, "request", "", "Respond to this source check.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, priorityRequest, AuditEvent{}); err != nil {
		t.Fatalf("create priority outbound request: %v", err)
	}
	if !runtime.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim child for priority reply")
	}
	priorityReply := makeMessage(child.ID, worker.ID, "parent-orchestrator", "reply", priorityRequest.ID, "The source supports the claim.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, priorityReply, AuditEvent{}); err != nil {
		t.Fatalf("create priority outbound reply: %v", err)
	}
	priorityIncoming := makeMessage(child.ID, worker.ID, "parent-orchestrator", "request", "", "Please check this additional issue first.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, priorityIncoming, AuditEvent{}); err != nil {
		t.Fatalf("create priority incoming request: %v", err)
	}
	if !runtime.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim parent after priority incoming request")
	}
	if got, waiting, err := runtime.WaitForAgentReply(ctx, parent.ID, "parent-orchestrator", priorityRequest.ID, AuditEvent{}); !errors.Is(err, ErrUnansweredIncomingRequest) || waiting || got.ID != "" {
		t.Fatalf("PostgreSQL returned ready outbound reply before servicing inbox: reply=%+v waiting=%t err=%v", got, waiting, err)
	}
	if err := runtime.CreateAgentMessageWithAudit(ctx, makeMessage(parent.ID, "parent-orchestrator", worker.ID, "reply", priorityIncoming.ID, "Additional issue answered."), AuditEvent{}); err != nil {
		t.Fatalf("answer priority incoming request: %v", err)
	}
	if got, waiting, err := runtime.WaitForAgentReply(ctx, parent.ID, "parent-orchestrator", priorityRequest.ID, AuditEvent{}); err != nil || waiting || got.ID != priorityReply.ID {
		t.Fatalf("PostgreSQL outbound reply unavailable after inbox cleared: reply=%+v waiting=%t err=%v", got, waiting, err)
	}

	// Two-sided requests must not allow both agents to park waiting for one
	// another. The incoming-request guard forces each agent to answer its
	// current inbox before it waits for its own outbound request.
	peer, err := runtime.CreateAgentWithAudit(ctx, Agent{
		Name: "ci-mutual-wait-peer-" + suffix, Role: "worker", Model: "gemini-3.5-flash-lite",
		Tools: []string{"send_agent_message", "read_agent_messages", "wait_agent_reply", "wait_agent_message"}, MemoryScopes: []string{"task-private"},
	}, AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow"})
	if err != nil {
		t.Fatalf("create mutual-wait peer: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, peer.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatalf("activate mutual-wait peer: %v", err)
	}
	peerTask, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "answer and ask sibling", AgentID: peer.ID, ParentTaskID: parent.ID, Depth: 1})
	if err != nil || !runtime.ClaimTask(peerTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("create and claim mutual-wait peer task: task=%+v err=%v", peerTask, err)
	}
	parentRequest := makeMessage(parent.ID, "parent-orchestrator", peer.ID, "request", "", "Peer, verify this parent request.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, parentRequest, AuditEvent{}); err != nil {
		t.Fatalf("create first side of mutual request: %v", err)
	}
	if !runtime.ClaimTask(peerTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim peer after first incoming request")
	}
	peerRequest := makeMessage(peerTask.ID, peer.ID, "parent-orchestrator", "request", "", "Parent, verify this peer request too.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, peerRequest, AuditEvent{}); err != nil {
		t.Fatalf("create second side of mutual request: %v", err)
	}
	if !runtime.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim parent after incoming peer request")
	}
	if _, waiting, err := runtime.WaitForAgentReply(ctx, parent.ID, "parent-orchestrator", parentRequest.ID, AuditEvent{}); !errors.Is(err, ErrUnansweredIncomingRequest) || waiting {
		t.Fatalf("PostgreSQL parent mutual wait was not rejected: waiting=%t err=%v", waiting, err)
	}
	if _, waiting, err := runtime.WaitForAgentReply(ctx, peerTask.ID, peer.ID, peerRequest.ID, AuditEvent{}); !errors.Is(err, ErrUnansweredIncomingRequest) || waiting {
		t.Fatalf("PostgreSQL peer mutual wait was not rejected: waiting=%t err=%v", waiting, err)
	}
	parentState, _ := runtime.GetTask(parent.ID)
	peerState, _ := runtime.GetTask(peerTask.ID)
	if parentState.Status != "running" || peerState.Status != "running" {
		t.Fatalf("mutual-wait rejection changed task state: parent=%+v peer=%+v", parentState, peerState)
	}
	parentReply := makeMessage(parent.ID, "parent-orchestrator", peer.ID, "reply", peerRequest.ID, "Parent answered the peer request.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, parentReply, AuditEvent{}); err != nil {
		t.Fatalf("parent answer peer request: %v", err)
	}
	peerReply := makeMessage(peerTask.ID, peer.ID, "parent-orchestrator", "reply", parentRequest.ID, "Peer answered the parent request.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, peerReply, AuditEvent{}); err != nil {
		t.Fatalf("peer answer parent request: %v", err)
	}
	if got, waiting, err := runtime.WaitForAgentReply(ctx, parent.ID, "parent-orchestrator", parentRequest.ID, AuditEvent{}); err != nil || waiting || got.ID != peerReply.ID {
		t.Fatalf("parent did not receive reply after resolving inbox: reply=%+v waiting=%t err=%v", got, waiting, err)
	}
	if got, waiting, err := runtime.WaitForAgentReply(ctx, peerTask.ID, peer.ID, peerRequest.ID, AuditEvent{}); err != nil || waiting || got.ID != parentReply.ID {
		t.Fatalf("peer did not receive reply after resolving inbox: reply=%+v waiting=%t err=%v", got, waiting, err)
	}

	// An agent with an outstanding outbound request must not park waiting for
	// new inbox traffic; it must wait for the specific correlated reply.
	peerOutstanding := makeMessage(peerTask.ID, peer.ID, "parent-orchestrator", "request", "", "Peer has one outstanding request.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, peerOutstanding, AuditEvent{}); err != nil {
		t.Fatalf("create outstanding peer request: %v", err)
	}
	if _, waiting, err := runtime.WaitForAgentMessage(ctx, peerTask.ID, peer.ID, AuditEvent{}); !errors.Is(err, ErrUnansweredOutgoingRequest) || waiting {
		t.Fatalf("PostgreSQL inbox wait with outstanding request was not rejected: waiting=%t err=%v", waiting, err)
	}
	peerState, _ = runtime.GetTask(peerTask.ID)
	if peerState.Status != "running" || peerState.WaitingForAgentMessage {
		t.Fatalf("outgoing-request guard parked peer task: %+v", peerState)
	}
	// The peer's request queued the parent. The parent must reclaim its task,
	// answer the incoming request, and only then continue to unrelated waits.
	if !runtime.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
		t.Fatal("claim parent to answer peer's outstanding request")
	}
	peerOutstandingReply := makeMessage(parent.ID, "parent-orchestrator", peer.ID, "reply", peerOutstanding.ID, "Parent answered the peer's outstanding request.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, peerOutstandingReply, AuditEvent{}); err != nil {
		t.Fatalf("answer peer's outstanding request: %v", err)
	}
	if got, waiting, err := runtime.WaitForAgentReply(ctx, peerTask.ID, peer.ID, peerOutstanding.ID, AuditEvent{}); err != nil || waiting || got.ID != peerOutstandingReply.ID {
		t.Fatalf("peer did not receive the exact outstanding reply: reply=%+v waiting=%t err=%v", got, waiting, err)
	}

	paused, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: "ci-paused-message-recipient-" + suffix, Role: "worker", Model: "gemini-3.5-flash-lite"}, AuditEvent{Actor: "owner", Action: "agent.created"})
	if err != nil {
		t.Fatalf("create paused recipient: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, paused.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatal(err)
	}
	pausedTask, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "paused recipient task", AgentID: paused.ID, ParentTaskID: parent.ID, Depth: 1})
	if err != nil || !runtime.ClaimTask(pausedTask.ID, time.Now().Add(-time.Minute)) {
		t.Fatalf("create and claim paused-recipient fixture: task=%+v err=%v", pausedTask, err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, paused.ID, "paused", AuditEvent{Actor: "owner", Action: "agent.paused"}); err != nil {
		t.Fatal(err)
	}
	pausedRequest := makeMessage(parent.ID, "parent-orchestrator", paused.ID, "request", "", "This must not wake a paused agent.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, pausedRequest, AuditEvent{}); err == nil {
		t.Fatal("PostgreSQL accepted a request addressed to a paused worker")
	}
	if _, found, err := runtime.GetAgentMessage(ctx, pausedRequest.ID); err != nil || found {
		t.Fatalf("request to paused worker was persisted: found=%t err=%v", found, err)
	}

	queuedRecipient, err := runtime.CreateAgentWithAudit(ctx, Agent{Name: "ci-queued-message-recipient-" + suffix, Role: "worker", Model: "gemini-3.5-flash-lite"}, AuditEvent{Actor: "owner", Action: "agent.created"})
	if err != nil {
		t.Fatalf("create queued recipient: %v", err)
	}
	if err := runtime.SetAgentStatusWithAudit(ctx, queuedRecipient.ID, "active", AuditEvent{Actor: "owner", Action: "agent.activated"}); err != nil {
		t.Fatal(err)
	}
	queuedRecipientTask, err := runtime.CreateTaskWithOutbox(ctx, Task{Objective: "receive durable request after create event is published", AgentID: queuedRecipient.ID, ParentTaskID: parent.ID, Depth: 1})
	if err != nil {
		t.Fatalf("create queued recipient task: %v", err)
	}
	if err := runtime.MarkOutboxPublished(ctx, queuedRecipientTask.ID, "test-queue"); err != nil {
		t.Fatalf("publish original task.created outbox event: %v", err)
	}
	queuedRequest := makeMessage(parent.ID, "parent-orchestrator", queuedRecipient.ID, "request", "", "This request must create a fresh wake event.")
	if err := runtime.CreateAgentMessageWithAudit(ctx, queuedRequest, AuditEvent{}); err != nil {
		t.Fatalf("send request to already-queued recipient: %v", err)
	}
	queuedRecipientState, ok := runtime.GetTask(queuedRecipientTask.ID)
	if !ok || queuedRecipientState.Status != "queued" || queuedRecipientState.ResumeMessageID != queuedRequest.ID {
		t.Fatalf("queued recipient resume state=%+v found=%v", queuedRecipientState, ok)
	}
	queuedOutbox, err := runtime.PendingOutbox(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	freshWake := false
	for _, item := range queuedOutbox {
		if item.Type == "task.resume" && item.TaskID == queuedRecipientTask.ID {
			freshWake = true
		}
	}
	if !freshWake {
		t.Fatal("request to already-queued PostgreSQL recipient did not create a fresh task.resume event")
	}

	// Concurrent wait and reply operations share the task-row lock. Across
	// both possible lock orders, the result must be either immediate reply or
	// exactly one queued wake-up with the matching reply ID.
	for iteration := 0; iteration < 12; iteration++ {
		beforeClaim, _ := runtime.GetTask(parent.ID)
		if beforeClaim.Status == "running" && !runtime.RequeueRunningTask(parent.ID) {
			t.Fatalf("iteration %d: requeue running parent", iteration)
		}
		if current, _ := runtime.GetTask(parent.ID); current.Status != "queued" {
			t.Fatalf("iteration %d: parent is not queued for the next request: %+v", iteration, current)
		}
		if !runtime.ClaimTask(parent.ID, time.Now().Add(-time.Minute)) {
			t.Fatalf("iteration %d: claim parent", iteration)
		}
		raceRequest := makeMessage(parent.ID, "parent-orchestrator", worker.ID, "request", "", fmt.Sprintf("Concurrent source check %d.", iteration))
		if err := runtime.CreateAgentMessageWithAudit(ctx, raceRequest, AuditEvent{}); err != nil {
			t.Fatalf("iteration %d: persist request: %v", iteration, err)
		}
		if !runtime.ClaimTask(child.ID, time.Now().Add(-time.Minute)) {
			t.Fatalf("iteration %d: claim recipient after incoming request", iteration)
		}
		raceReply := makeMessage(child.ID, worker.ID, "parent-orchestrator", "reply", raceRequest.ID, fmt.Sprintf("Concurrent source reply %d.", iteration))
		start := make(chan struct{})
		var wg sync.WaitGroup
		var waitResult AgentMessage
		var waitingResult bool
		var waitErr, sendErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			waitResult, waitingResult, waitErr = runtime.WaitForAgentReply(ctx, parent.ID, "parent-orchestrator", raceRequest.ID, AuditEvent{})
		}()
		go func() {
			defer wg.Done()
			<-start
			sendErr = runtime.CreateAgentMessageWithAudit(ctx, raceReply, AuditEvent{})
		}()
		close(start)
		wg.Wait()
		if waitErr != nil || sendErr != nil {
			t.Fatalf("iteration %d: wait=%v send=%v", iteration, waitErr, sendErr)
		}
		current, _ := runtime.GetTask(parent.ID)
		if waitingResult {
			if current.Status != "queued" || current.ResumeMessageID != raceReply.ID || current.WaitingMessageID != "" {
				t.Fatalf("iteration %d: wait-first path lost wake-up: %+v", iteration, current)
			}
		} else if waitResult.ID != raceReply.ID || current.Status != "running" {
			t.Fatalf("iteration %d: reply-first path lost reply: reply=%+v task=%+v", iteration, waitResult, current)
		}
	}
}
