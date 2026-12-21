package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
)

var ErrNotFound = errors.New("record not found")
var ErrConflict = errors.New("record state conflict")
var ErrDependencyFailed = errors.New("task dependency reached a failed or rejected state")
var ErrUnansweredIncomingRequest = errors.New("agent has an unanswered incoming request; reply to it before waiting for an outbound reply")
var ErrUnansweredOutgoingRequest = errors.New("agent has an unanswered outgoing request; wait for its correlated reply instead of waiting for new inbox traffic")

// Store is a safe local development store. Production deployments should use
// the SQL schema in infrastructure/database and keep this interface intact.
type Store struct {
	mu                      sync.RWMutex
	agents                  map[string]Agent
	tasks                   map[string]Task
	manifests               map[string]SignedAgentManifest
	agentMessages           map[string]AgentMessage
	fileClaims              map[string]FileClaim
	mergeProposals          map[string]MergeProposal
	sandboxArtifacts        map[string]SandboxArtifact
	orphanArtifactDeletions map[string]OrphanArtifactDeletion
	taskWorktrees           map[string]TaskWorktree
	messageNonces           map[string]string
	approvals               map[string]ApprovalRequest
	memory                  map[string]MemoryRecord
	skills                  map[string]Skill
	audit                   []AuditEvent
	permissions             []ToolPermission
	outbox                  map[string]OutboxEvent
	evidence                map[string]evidence.Source
	globalKill              bool
	policyVersion           uint64
	agentRevoked            map[string]bool
}

func NewStore() *Store {
	now := time.Now().UTC()
	s := &Store{
		agents: make(map[string]Agent), tasks: make(map[string]Task), manifests: make(map[string]SignedAgentManifest),
		agentMessages: make(map[string]AgentMessage), messageNonces: make(map[string]string),
		fileClaims: make(map[string]FileClaim), mergeProposals: make(map[string]MergeProposal), sandboxArtifacts: make(map[string]SandboxArtifact),
		orphanArtifactDeletions: make(map[string]OrphanArtifactDeletion),
		taskWorktrees:           make(map[string]TaskWorktree),
		approvals:               make(map[string]ApprovalRequest), memory: make(map[string]MemoryRecord),
		skills: make(map[string]Skill), permissions: make([]ToolPermission, 0), outbox: make(map[string]OutboxEvent), evidence: make(map[string]evidence.Source),
		policyVersion: 1, agentRevoked: make(map[string]bool),
	}
	owner := Agent{ID: "owner", Name: "Owner", Role: "owner", Status: "active", Model: "human", CreatedAt: now, UpdatedAt: now}
	parent := Agent{ID: "parent-orchestrator", Name: "Parent Orchestrator", Role: "orchestrator", Status: "paused", Model: "gemini-3.5-flash-lite", Tools: []string{"search_web", "open_url", "extract_page", "discover_skills", "install_skill", "delegate_task", "send_agent_message", "read_agent_messages", "wait_agent_reply", "wait_agent_message", "claim_workspace_file", "release_workspace_file", "propose_artifact_merge"}, MemoryScopes: []string{"owner-global", "workspace"}, PolicyVersion: 1, CreatedAt: now, UpdatedAt: now}
	s.agents[owner.ID] = owner
	s.agents[parent.ID] = parent
	s.agentRevoked[owner.ID] = false
	s.agentRevoked[parent.ID] = false
	s.permissions = append(s.permissions,
		ToolPermission{AgentID: parent.ID, Tool: "search_web", Resource: "public-web", Operation: "read", Effect: "allow"},
		ToolPermission{AgentID: parent.ID, Tool: "open_url", Resource: "public-web", Operation: "read", Effect: "allow"},
		ToolPermission{AgentID: parent.ID, Tool: "discover_skills", Resource: "github-skills", Operation: "discover", Effect: "allow"},
		ToolPermission{AgentID: parent.ID, Tool: "install_skill", Resource: "github-skills", Operation: "install", Effect: "allow"},
		ToolPermission{AgentID: parent.ID, Tool: "send_agent_message", Resource: "agent:*", Operation: "send", Effect: "allow"},
		ToolPermission{AgentID: parent.ID, Tool: "read_agent_messages", Resource: "task:*", Operation: "read", Effect: "allow"},
		ToolPermission{AgentID: parent.ID, Tool: "wait_agent_reply", Resource: "agent:*", Operation: "wait", Effect: "allow"},
		ToolPermission{AgentID: parent.ID, Tool: "wait_agent_message", Resource: "agent:*", Operation: "wait", Effect: "allow"},
	)
	s.audit = append(s.audit, AuditEvent{ID: newID(), Actor: "system", Action: "store.initialized", Decision: "allow", Result: "local-development-store", CreatedAt: now})
	return s
}

func (s *Store) ListEvidenceSources(ctx context.Context, limit, offset int) ([]evidence.Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]evidence.Source, 0, len(s.evidence))
	for _, source := range s.evidence {
		source.Claims = append([]string(nil), source.Claims...)
		out = append(out, source)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RetrievedAt.Equal(out[j].RetrievedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].RetrievedAt.After(out[j].RetrievedAt)
	})
	if offset >= len(out) {
		return []evidence.Source{}, nil
	}
	out = out[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) PutEvidenceSource(ctx context.Context, source evidence.Source) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.evidence[source.ID]; !exists {
		source.Claims = append([]string(nil), source.Claims...)
		s.evidence[source.ID] = source
	}
	return nil
}

func (s *Store) PutEvidenceSourceWithAudit(ctx context.Context, source evidence.Source, event evidence.AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.evidence[source.ID]; !exists {
		source.Claims = append([]string(nil), source.Claims...)
		s.evidence[source.ID] = source
	}
	s.audit = append(s.audit, AuditEvent{
		ID: newID(), Actor: event.Actor, Action: event.Action, Decision: event.Decision,
		Resource: event.Resource, Result: event.Result, CreatedAt: time.Now().UTC(),
	})
	return nil
}

func (s *Store) GetEvidenceSource(ctx context.Context, id string) (evidence.Source, bool, error) {
	if err := ctx.Err(); err != nil {
		return evidence.Source{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	source, ok := s.evidence[id]
	source.Claims = append([]string(nil), source.Claims...)
	return source, ok, nil
}

func (s *Store) DeleteEvidenceSource(ctx context.Context, id string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.evidence[id]; !exists {
		return false, nil
	}
	delete(s.evidence, id)
	return true, nil
}

func (s *Store) DeleteEvidenceSourceWithAudit(ctx context.Context, id string, event AuditEvent) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.evidence[id]; !exists {
		return false, nil
	}
	delete(s.evidence, id)
	if event.ID == "" {
		event.ID = newID()
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	s.audit = append(s.audit, event)
	return true, nil
}

func NewTaskID() string { return newID() }

func newID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))
	}
	return hex.EncodeToString(b)
}

func (s *Store) Agents() []Agent { s.mu.RLock(); defer s.mu.RUnlock(); return sortedAgents(s.agents) }
func sortedAgents(m map[string]Agent) []Agent {
	out := make([]Agent, 0, len(m))
	for _, v := range m {
		out = append(out, cloneAgentProfile(v))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}
func (s *Store) CreateAgent(a Agent) Agent {
	s.mu.Lock()
	defer s.mu.Unlock()
	a = normalizeAgentProfile(a)
	now := time.Now().UTC()
	// IDs and lifecycle state are server-owned. Callers may not overwrite
	// reserved identities or manufacture an already-active agent.
	a.ID = newID()
	a.CreatedAt = now
	a.UpdatedAt = now
	a.Status = "paused"
	s.agents[a.ID] = cloneAgentProfile(a)
	s.agentRevoked[a.ID] = false
	return cloneAgentProfile(a)
}

func (s *Store) CreateAgentWithAudit(ctx context.Context, a Agent, event AuditEvent) (Agent, error) {
	if err := ctx.Err(); err != nil {
		return Agent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a = normalizeAgentProfile(a)
	now := time.Now().UTC()
	a.ID, a.CreatedAt, a.UpdatedAt, a.Status = newID(), now, now, "paused"
	s.agents[a.ID] = cloneAgentProfile(a)
	s.agentRevoked[a.ID] = false
	if event.AgentID == "" {
		event.AgentID = a.ID
	}
	appendAuditLocked(s, event)
	return cloneAgentProfile(a), nil
}

func (s *Store) Tasks() []Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Task, 0, len(s.tasks))
	for _, v := range s.tasks {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// TaskTree returns a bounded, chronological snapshot of one root task and all
// descendants. It is used by the owner conversation API and never exposes
// unrelated task trees.
func (s *Store) TaskTree(ctx context.Context, rootTaskID string, limit int) ([]Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rootTaskID) == "" {
		return nil, errors.New("root task identifier is required")
	}
	if limit <= 0 || limit > 2000 {
		limit = 1001
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	root, exists := s.tasks[rootTaskID]
	if !exists {
		return nil, ErrNotFound
	}
	if root.ParentTaskID != "" {
		return nil, errors.New("conversation must be requested for a root task")
	}
	included := map[string]struct{}{rootTaskID: {}}
	for changed := true; changed; {
		changed = false
		for _, task := range s.tasks {
			if _, parentInTree := included[task.ParentTaskID]; !parentInTree {
				continue
			}
			if _, already := included[task.ID]; already {
				continue
			}
			included[task.ID] = struct{}{}
			changed = true
		}
	}
	tasks := make([]Task, 0, min(len(included), limit))
	for id := range included {
		task := s.tasks[id]
		task.Acceptance = append([]string(nil), task.Acceptance...)
		task.Dependencies = append([]string(nil), task.Dependencies...)
		tasks = append(tasks, task)
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].CreatedAt.Equal(tasks[j].CreatedAt) {
			return tasks[i].ID < tasks[j].ID
		}
		return tasks[i].CreatedAt.Before(tasks[j].CreatedAt)
	})
	if len(tasks) > limit {
		tasks = tasks[:limit]
	}
	return tasks, nil
}

func (s *Store) CreateTask(t Task) Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	t.ID = newID()
	t.CreatedAt = now
	t.UpdatedAt = now
	t.Status = "queued"
	s.tasks[t.ID] = t
	return t
}

func (s *Store) CreateTaskWithOutbox(ctx context.Context, t Task) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Task{}, err
	}
	if t.AgentID != "" {
		agent, exists := s.agents[t.AgentID]
		if !exists {
			return Task{}, ErrNotFound
		}
		if agent.Role == "worker" && agent.Status != "active" {
			return Task{}, ErrConflict
		}
	}
	now := time.Now().UTC()
	t.ID, t.CreatedAt, t.UpdatedAt, t.Status = newID(), now, now, "queued"
	s.tasks[t.ID] = t
	s.outbox[t.ID] = OutboxEvent{ID: t.ID, Type: "task.created", TaskID: t.ID, Payload: map[string]any{"objective": t.Objective, "agent_id": t.AgentID}, CreatedAt: now}
	s.audit = append(s.audit, AuditEvent{ID: newID(), Actor: "owner", TaskID: t.ID, Action: "task.created", Decision: "allow", Result: "queued", CreatedAt: now})
	return t, nil
}

func (s *Store) CreateDelegatedTaskWithOutbox(ctx context.Context, task Task, signed SignedAgentManifest, event AuditEvent) (Task, error) {
	if err := ctx.Err(); err != nil {
		return Task{}, err
	}
	manifest := signed.Manifest
	if manifest.ProfileVersion == 0 {
		manifest.ProfileVersion = 1
	}
	if signed.KeyID == "" || len(signed.Signature) != 64 || task.ID == "" || manifest.TaskID != task.ID || manifest.ParentTaskID == "" || manifest.AgentID == "" || manifest.IssuerAgentID == "" {
		return Task{}, errors.New("a complete signed agent manifest bound to the task ID is required")
	}
	if task.ParentTaskID == "" || task.AgentID != manifest.AgentID || task.ParentTaskID != manifest.ParentTaskID || task.Depth < 1 || task.Depth > 2 {
		return Task{}, errors.New("delegated task does not match its signed manifest")
	}
	if strings.TrimSpace(task.Objective) == "" || len(task.Objective) > 10000 {
		return Task{}, errors.New("delegated task objective is required and must be at most 10000 bytes")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Task{}, err
	}
	parent, exists := s.tasks[task.ParentTaskID]
	if !exists {
		return Task{}, ErrNotFound
	}
	expectedIssuer := parent.AgentID
	if expectedIssuer == "" {
		expectedIssuer = "parent-orchestrator"
	}
	if parent.Depth+1 != task.Depth || task.Depth > 2 || expectedIssuer != manifest.IssuerAgentID || parent.Status != "running" {
		return Task{}, ErrConflict
	}
	activeChildren := 0
	for _, child := range s.tasks {
		if child.ParentTaskID == task.ParentTaskID && child.Status != "completed" && child.Status != "rejected" && child.Status != "failed" {
			activeChildren++
		}
	}
	if activeChildren >= MaxActiveDelegatedChildren {
		return Task{}, ErrConflict
	}
	agent, exists := s.agents[task.AgentID]
	if !exists {
		return Task{}, ErrNotFound
	}
	if agent.Role != "worker" || agent.Status != "active" {
		return Task{}, ErrConflict
	}
	for _, requestedTool := range manifest.AllowedTools {
		if !contains(agent.Tools, requestedTool) {
			return Task{}, fmt.Errorf("delegated tool %q is outside the owner's worker allowlist", requestedTool)
		}
	}
	for _, requestedScope := range manifest.MemoryScopes {
		if !contains(agent.MemoryScopes, requestedScope) {
			return Task{}, fmt.Errorf("delegated memory scope %q is outside the owner's worker allowlist", requestedScope)
		}
	}
	if agent.Model != manifest.Model {
		return Task{}, errors.New("delegated manifest model does not match the owner-configured worker model")
	}
	if agent.ProfileVersion != manifest.ProfileVersion {
		return Task{}, ErrConflict
	}
	if manifest.MaxLLMCalls > agent.MaxLLMCalls {
		return Task{}, errors.New("delegated manifest exceeds the owner-configured worker model-call budget")
	}
	if !manifest.ExpiresAt.After(time.Now().UTC()) {
		return Task{}, errors.New("delegated agent manifest is expired")
	}
	for _, stored := range s.manifests {
		if stored.Manifest.Nonce == manifest.Nonce {
			return Task{}, ErrConflict
		}
	}
	if _, exists := s.tasks[task.ID]; exists {
		return Task{}, ErrConflict
	}
	if task.Acceptance == nil {
		task.Acceptance = []string{}
	}
	if task.Dependencies == nil {
		task.Dependencies = []string{}
	}
	seenDependencies := make(map[string]struct{}, len(task.Dependencies))
	for _, dependencyID := range task.Dependencies {
		if dependencyID == task.ID || dependencyID == task.ParentTaskID {
			return Task{}, errors.New("delegated task cannot depend on itself or its parent")
		}
		if _, duplicate := seenDependencies[dependencyID]; duplicate {
			return Task{}, errors.New("delegated task contains a duplicate dependency")
		}
		seenDependencies[dependencyID] = struct{}{}
		if _, ok := s.tasks[dependencyID]; !ok {
			return Task{}, fmt.Errorf("delegated task dependency %q: %w", dependencyID, ErrNotFound)
		}
	}
	now := time.Now().UTC()
	task.Status, task.CreatedAt, task.UpdatedAt = "queued", now, now
	s.tasks[task.ID] = task
	s.manifests[task.ID] = cloneSignedManifest(signed)
	s.outbox[task.ID] = OutboxEvent{ID: task.ID, Type: "task.created", TaskID: task.ID, Payload: map[string]any{"objective": task.Objective, "agent_id": task.AgentID, "parent_task_id": task.ParentTaskID}, CreatedAt: now}
	if event.Actor == "" {
		event.Actor = manifest.IssuerAgentID
	}
	if event.TaskID == "" {
		event.TaskID = task.ID
	}
	if event.AgentID == "" {
		event.AgentID = manifest.IssuerAgentID
	}
	if event.Action == "" {
		event.Action = "task.delegated"
	}
	event.Decision, event.Resource, event.Result = "allow", task.ID, "queued"
	appendAuditLocked(s, event)
	return task, nil
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func cloneSignedManifest(value SignedAgentManifest) SignedAgentManifest {
	value.Signature = append([]byte(nil), value.Signature...)
	value.Manifest.AllowedTools = append([]string(nil), value.Manifest.AllowedTools...)
	value.Manifest.MemoryScopes = append([]string(nil), value.Manifest.MemoryScopes...)
	return value
}

func validateStoredAgentMessage(message AgentMessage) error {
	if strings.TrimSpace(message.ID) == "" || strings.TrimSpace(message.TaskID) == "" ||
		strings.TrimSpace(message.SenderAgentID) == "" || strings.TrimSpace(message.RecipientAgentID) == "" ||
		message.SenderAgentID == message.RecipientAgentID {
		return errors.New("agent message ID, task, distinct sender and recipient are required")
	}
	if len(message.Nonce) < 32 || len(message.Nonce) > 128 || strings.TrimSpace(message.KeyID) == "" {
		return errors.New("agent message nonce and signing key ID are required")
	}
	switch message.Kind {
	case "coordination", "result", "blocker", "review_request", "request":
		if message.InReplyTo != "" {
			return errors.New("only reply messages may reference another message")
		}
	case "reply":
		if strings.TrimSpace(message.InReplyTo) == "" {
			return errors.New("reply messages must reference the request they answer")
		}
	default:
		return errors.New("agent message kind is invalid")
	}
	if err := ValidateAgentMessageContent(message.Kind, message.Content); err != nil {
		return err
	}
	if len(message.Signature) != 64 {
		return errors.New("agent message content and 64-byte signature are required")
	}
	if message.CreatedAt.IsZero() || message.CreatedAt.After(time.Now().UTC().Add(5*time.Minute)) {
		return errors.New("agent message creation time is invalid")
	}
	digest := sha256.Sum256([]byte(message.Content))
	if !strings.EqualFold(message.ContentHash, hex.EncodeToString(digest[:])) {
		return errors.New("agent message content hash does not match its content")
	}
	return nil
}

func rootTaskIDLocked(tasks map[string]Task, taskID string) (string, error) {
	seen := make(map[string]struct{})
	currentID := taskID
	for {
		if _, duplicate := seen[currentID]; duplicate {
			return "", errors.New("task hierarchy contains a cycle")
		}
		seen[currentID] = struct{}{}
		task, exists := tasks[currentID]
		if !exists {
			return "", ErrNotFound
		}
		if task.ParentTaskID == "" {
			return task.ID, nil
		}
		currentID = task.ParentTaskID
	}
}

func taskTreeContainsAgentLocked(tasks map[string]Task, rootID, agentID string, allowTerminal bool) bool {
	for _, task := range tasks {
		taskAgentID := task.AgentID
		if taskAgentID == "" {
			taskAgentID = "parent-orchestrator"
		}
		if taskAgentID != agentID {
			continue
		}
		candidateRoot, err := rootTaskIDLocked(tasks, task.ID)
		if err != nil || candidateRoot != rootID {
			continue
		}
		if !allowTerminal && (task.Status == "completed" || task.Status == "rejected" || task.Status == "failed") {
			continue
		}
		return true
	}
	return false
}

func messageRecipientTaskForAgentLocked(tasks map[string]Task, agents map[string]Agent, rootID, agentID string) (Task, bool) {
	profile, profileExists := agents[agentID]
	// Root orchestrator tasks are already admitted through the root-task path;
	// an orchestrator profile's paused UI state must not strand a running root
	// task. Specialist workers, however, must have an existing active profile.
	if agentID != "parent-orchestrator" && (!profileExists || profile.Status != "active") {
		return Task{}, false
	}
	var match Task
	for _, task := range tasks {
		taskAgentID := task.AgentID
		if taskAgentID == "" {
			taskAgentID = "parent-orchestrator"
		}
		eligible := task.Status == "queued" || task.Status == "running" || (task.Status == "awaiting_message" && task.WaitingForAgentMessage)
		if taskAgentID != agentID || !eligible {
			continue
		}
		candidateRoot, err := rootTaskIDLocked(tasks, task.ID)
		if err != nil || candidateRoot != rootID {
			continue
		}
		if match.ID != "" {
			// A request must have one unambiguous active recipient task.
			return Task{}, false
		}
		match = task
	}
	return match, match.ID != ""
}

func taskAncestorContainsAgentLocked(tasks map[string]Task, taskID, agentID string) bool {
	current, exists := tasks[taskID]
	if !exists {
		return false
	}
	seen := make(map[string]struct{})
	for parentID := current.ParentTaskID; parentID != ""; {
		if _, duplicate := seen[parentID]; duplicate {
			return false
		}
		seen[parentID] = struct{}{}
		parent, found := tasks[parentID]
		if !found {
			return false
		}
		parentAgentID := parent.AgentID
		if parentAgentID == "" {
			parentAgentID = "parent-orchestrator"
		}
		if parentAgentID == agentID {
			return true
		}
		parentID = parent.ParentTaskID
	}
	return false
}

// CreateAgentMessageWithAudit appends one signed message only when the sender
// owns the current running task and the recipient participates in that same
// parent/child task tree. Message IDs and nonces are one-time values.
func (s *Store) CreateAgentMessageWithAudit(ctx context.Context, message AgentMessage, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateStoredAgentMessage(message); err != nil {
		return err
	}
	payload, err := ParseAgentMessagePayload(message.Kind, message.Content)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, exists := s.agentMessages[message.ID]; exists {
		return ErrConflict
	}
	if _, exists := s.messageNonces[message.Nonce]; exists {
		return ErrConflict
	}
	senderTask, exists := s.tasks[message.TaskID]
	if !exists {
		return ErrNotFound
	}
	assignedSender := senderTask.AgentID
	if assignedSender == "" {
		assignedSender = "parent-orchestrator"
	}
	if assignedSender != message.SenderAgentID || senderTask.Status != "running" {
		return ErrConflict
	}
	if _, exists := s.agents[message.SenderAgentID]; !exists {
		return ErrNotFound
	}
	if _, exists := s.agents[message.RecipientAgentID]; !exists {
		return ErrNotFound
	}
	rootID, err := rootTaskIDLocked(s.tasks, message.TaskID)
	if err != nil {
		return err
	}
	for _, criterion := range payload.Criteria {
		if criterion > len(senderTask.Acceptance) {
			return errors.New("review request references an acceptance criterion outside the sender task")
		}
	}
	var requestRecipientTaskID string
	for _, artifact := range payload.Artifacts {
		proposal, exists := s.mergeProposals[artifact.ProposalID]
		if !exists || proposal.RootTaskID != rootID || proposal.ContentSHA256 != artifact.ContentSHA256 {
			return errors.New("result artifact reference does not match a merge proposal in this task tree")
		}
	}
	for _, reference := range payload.Evidence {
		source, exists := s.evidence[reference.EvidenceID]
		if !exists || source.ContentHash != reference.ContentHash {
			return errors.New("result evidence reference does not match a stored source")
		}
	}
	if !taskTreeContainsAgentLocked(s.tasks, rootID, message.RecipientAgentID, false) {
		return errors.New("message recipient is not an active participant in the task tree")
	}
	switch message.Kind {
	case "result", "blocker", "review_request":
		if !taskAncestorContainsAgentLocked(s.tasks, message.TaskID, message.RecipientAgentID) {
			return errors.New("result, blocker and review-request messages must be addressed to an ancestor agent")
		}
	case "request":
		if message.InReplyTo != "" {
			return errors.New("request messages cannot reference another message")
		}
		recipientTask, running := messageRecipientTaskForAgentLocked(s.tasks, s.agents, rootID, message.RecipientAgentID)
		if !running {
			return errors.New("request recipient must have exactly one queued, running or inbox-waiting task in the same task tree")
		}
		requestRecipientTaskID = recipientTask.ID
	case "reply":
		request, exists := s.agentMessages[message.InReplyTo]
		if !exists || request.Kind != "request" || request.SenderAgentID != message.RecipientAgentID || request.RecipientAgentID != message.SenderAgentID {
			return errors.New("reply must target the sender of a request from this recipient")
		}
		requestRoot, rootErr := rootTaskIDLocked(s.tasks, request.TaskID)
		if rootErr != nil || requestRoot != rootID {
			return errors.New("reply request belongs to a different task tree")
		}
		for _, existing := range s.agentMessages {
			if existing.Kind == "reply" && existing.InReplyTo == message.InReplyTo {
				return ErrConflict
			}
		}
	default:
		if message.InReplyTo != "" {
			return errors.New("only replies may reference another message")
		}
	}
	message = cloneAgentMessage(message)
	message.CreatedAt = message.CreatedAt.UTC()
	s.agentMessages[message.ID] = message
	s.messageNonces[message.Nonce] = message.ID
	if message.Kind == "request" {
		recipientTask := s.tasks[requestRecipientTaskID]
		wasQueued := recipientTask.Status == "queued"
		wasWaiting := recipientTask.Status == "running" || (recipientTask.Status == "awaiting_message" && recipientTask.WaitingForAgentMessage)
		if recipientTask.ResumeMessageID == "" {
			recipientTask.ResumeMessageID = message.ID
		}
		recipientTask.WaitingMessageID = ""
		recipientTask.WaitingForAgentMessage = false
		if wasWaiting {
			recipientTask.Status = "queued"
		}
		recipientTask.UpdatedAt = time.Now().UTC()
		s.tasks[recipientTask.ID] = recipientTask
		// A queued task may have had its original task.created outbox event
		// published before a consumer crashed or lost its delivery. Always
		// append a fresh durable wake event for a newly arrived request.
		if wasQueued || wasWaiting {
			resumeID := newID()
			s.outbox[resumeID] = OutboxEvent{ID: resumeID, Type: "task.resume", TaskID: recipientTask.ID, Payload: map[string]any{"parent_task_id": recipientTask.ID, "incoming_message_id": message.ID}, CreatedAt: recipientTask.UpdatedAt}
			appendAuditLocked(s, AuditEvent{Actor: "system", TaskID: recipientTask.ID, AgentID: message.RecipientAgentID, Action: "agent.message.request_wake_queued", Decision: "allow", Resource: message.ID, Result: resumeID, CreatedAt: recipientTask.UpdatedAt})
		}
	}
	if message.Kind == "reply" {
		request := s.agentMessages[message.InReplyTo]
		waitingTask, exists := s.tasks[request.TaskID]
		waitingAgentID := waitingTask.AgentID
		if waitingAgentID == "" {
			waitingAgentID = "parent-orchestrator"
		}
		if exists && waitingAgentID == request.SenderAgentID && waitingTask.Status == "awaiting_message" && waitingTask.WaitingMessageID == request.ID {
			waitingTask.Status = "queued"
			waitingTask.WaitingMessageID = ""
			waitingTask.ResumeMessageID = message.ID
			waitingTask.UpdatedAt = time.Now().UTC()
			s.tasks[waitingTask.ID] = waitingTask
			resumeID := newID()
			s.outbox[resumeID] = OutboxEvent{ID: resumeID, Type: "task.resume", TaskID: waitingTask.ID, Payload: map[string]any{"parent_task_id": waitingTask.ID, "reply_message_id": message.ID}, CreatedAt: waitingTask.UpdatedAt}
			appendAuditLocked(s, AuditEvent{Actor: "system", TaskID: waitingTask.ID, AgentID: request.SenderAgentID, Action: "agent.message.reply_wake_queued", Decision: "allow", Resource: request.ID, Result: resumeID, CreatedAt: waitingTask.UpdatedAt})
		}
	}
	if event.Actor == "" {
		event.Actor = message.SenderAgentID
	}
	if event.TaskID == "" {
		event.TaskID = message.TaskID
	}
	if event.AgentID == "" {
		event.AgentID = message.SenderAgentID
	}
	event.Action, event.Decision = "agent.message.sent", "allow"
	event.Resource, event.Result = "agent:"+message.RecipientAgentID, message.ID
	appendAuditLocked(s, event)
	return nil
}

// GetAgentMessage returns one immutable message envelope for signature verification.
func (s *Store) GetAgentMessage(ctx context.Context, id string) (AgentMessage, bool, error) {
	if err := ctx.Err(); err != nil {
		return AgentMessage{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	message, exists := s.agentMessages[id]
	if !exists {
		return AgentMessage{}, false, nil
	}
	return cloneAgentMessage(message), true, nil
}

// WaitForAgentReply atomically checks for an early reply or parks the requester's
// task. Message insertion and the task transition share the same store lock.
func (s *Store) WaitForAgentReply(ctx context.Context, taskID, agentID, requestID string, event AuditEvent) (AgentMessage, bool, error) {
	if err := ctx.Err(); err != nil {
		return AgentMessage{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, exists := s.tasks[taskID]
	if !exists {
		return AgentMessage{}, false, ErrNotFound
	}
	assignedAgentID := task.AgentID
	if assignedAgentID == "" {
		assignedAgentID = "parent-orchestrator"
	}
	if assignedAgentID != agentID || task.Status != "running" {
		return AgentMessage{}, false, ErrConflict
	}
	request, exists := s.agentMessages[requestID]
	if !exists || request.Kind != "request" || request.TaskID != taskID || request.SenderAgentID != agentID {
		return AgentMessage{}, false, errors.New("only the task that sent a request may wait for its reply")
	}
	rootID, err := rootTaskIDLocked(s.tasks, taskID)
	if err != nil {
		return AgentMessage{}, false, err
	}
	for _, incoming := range s.agentMessages {
		if incoming.Kind != "request" || incoming.RecipientAgentID != agentID {
			continue
		}
		incomingRoot, rootErr := rootTaskIDLocked(s.tasks, incoming.TaskID)
		if rootErr != nil || incomingRoot != rootID {
			continue
		}
		hasReply := false
		for _, candidate := range s.agentMessages {
			if candidate.Kind == "reply" && candidate.InReplyTo == incoming.ID {
				hasReply = true
				break
			}
		}
		if !hasReply {
			return AgentMessage{}, false, ErrUnansweredIncomingRequest
		}
	}
	for _, message := range s.agentMessages {
		if message.Kind == "reply" && message.InReplyTo == requestID && message.RecipientAgentID == agentID {
			return cloneAgentMessage(message), false, nil
		}
	}
	if task.WaitingMessageID != "" && task.WaitingMessageID != requestID {
		return AgentMessage{}, false, ErrConflict
	}
	task.Status = "awaiting_message"
	task.WaitingMessageID = requestID
	task.WaitingForAgentMessage = false
	task.ResumeMessageID = ""
	task.UpdatedAt = time.Now().UTC()
	s.tasks[taskID] = task
	event.Actor, event.TaskID, event.AgentID = agentID, taskID, agentID
	event.Action, event.Decision = "agent.message.waiting", "allow"
	event.Resource, event.Result = requestID, "awaiting_message"
	appendAuditLocked(s, event)
	return AgentMessage{}, true, nil
}

// WaitForAgentMessage atomically returns the oldest unanswered request for
// this agent in the current task tree, or durably parks the current task until
// a request arrives. It shares the store lock with request insertion so a
// request cannot be lost between the inbox check and the wait transition.
func (s *Store) WaitForAgentMessage(ctx context.Context, taskID, agentID string, event AuditEvent) (AgentMessage, bool, error) {
	if err := ctx.Err(); err != nil {
		return AgentMessage{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, exists := s.tasks[taskID]
	if !exists {
		return AgentMessage{}, false, ErrNotFound
	}
	assignedAgentID := task.AgentID
	if assignedAgentID == "" {
		assignedAgentID = "parent-orchestrator"
	}
	if assignedAgentID != agentID || task.Status != "running" {
		return AgentMessage{}, false, ErrConflict
	}
	rootID, err := rootTaskIDLocked(s.tasks, taskID)
	if err != nil {
		return AgentMessage{}, false, err
	}
	pending := make([]AgentMessage, 0)
	for _, message := range s.agentMessages {
		if message.Kind != "request" || message.RecipientAgentID != agentID {
			continue
		}
		messageRoot, rootErr := rootTaskIDLocked(s.tasks, message.TaskID)
		if rootErr != nil || messageRoot != rootID {
			continue
		}
		hasReply := false
		for _, candidate := range s.agentMessages {
			if candidate.Kind == "reply" && candidate.InReplyTo == message.ID {
				hasReply = true
				break
			}
		}
		if !hasReply {
			pending = append(pending, cloneAgentMessage(message))
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].CreatedAt.Equal(pending[j].CreatedAt) {
			return pending[i].ID < pending[j].ID
		}
		return pending[i].CreatedAt.Before(pending[j].CreatedAt)
	})
	if len(pending) > 0 {
		return pending[0], false, nil
	}
	for _, outgoing := range s.agentMessages {
		if outgoing.Kind != "request" || outgoing.SenderAgentID != agentID {
			continue
		}
		outgoingRoot, rootErr := rootTaskIDLocked(s.tasks, outgoing.TaskID)
		if rootErr != nil || outgoingRoot != rootID {
			continue
		}
		hasReply := false
		for _, candidate := range s.agentMessages {
			if candidate.Kind == "reply" && candidate.InReplyTo == outgoing.ID {
				hasReply = true
				break
			}
		}
		if !hasReply {
			return AgentMessage{}, false, ErrUnansweredOutgoingRequest
		}
	}
	task.Status = "awaiting_message"
	task.WaitingMessageID = ""
	task.WaitingForAgentMessage = true
	task.ResumeMessageID = ""
	task.UpdatedAt = time.Now().UTC()
	s.tasks[taskID] = task
	event.Actor, event.TaskID, event.AgentID = agentID, taskID, agentID
	event.Action, event.Decision = "agent.message.inbox_waiting", "allow"
	event.Resource, event.Result = "task:"+taskID, "awaiting_incoming_request"
	appendAuditLocked(s, event)
	return AgentMessage{}, true, nil
}

// ListAgentMessagesForAgent returns only messages addressed to the caller in
// the current task's hierarchy. A child cannot enumerate its siblings' inboxes.
func (s *Store) ListAgentMessagesForAgent(ctx context.Context, agentID, taskID string, limit int) ([]AgentMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(agentID) == "" || strings.TrimSpace(taskID) == "" {
		return nil, errors.New("agent and task identifiers are required")
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rootID, err := rootTaskIDLocked(s.tasks, taskID)
	if err != nil {
		return nil, err
	}
	if !taskTreeContainsAgentLocked(s.tasks, rootID, agentID, true) {
		return nil, errors.New("agent is not a participant in the requested task tree")
	}
	messages := make([]AgentMessage, 0)
	for _, message := range s.agentMessages {
		if message.RecipientAgentID != agentID {
			continue
		}
		messageRoot, rootErr := rootTaskIDLocked(s.tasks, message.TaskID)
		if rootErr != nil || messageRoot != rootID {
			continue
		}
		messages = append(messages, cloneAgentMessage(message))
	}
	sort.Slice(messages, func(i, j int) bool {
		if messages[i].CreatedAt.Equal(messages[j].CreatedAt) {
			return messages[i].ID < messages[j].ID
		}
		return messages[i].CreatedAt.Before(messages[j].CreatedAt)
	})
	if len(messages) > limit {
		messages = messages[len(messages)-limit:]
	}
	return messages, nil
}

// ListAgentMessagesForTaskTree returns the complete owner-visible transcript
// for a root task, including messages sent by an agent as well as messages
// addressed to it. Worker inbox reads must continue to use
// ListAgentMessagesForAgent, which intentionally exposes only recipient rows.
func (s *Store) ListAgentMessagesForTaskTree(ctx context.Context, rootTaskID string, limit int) ([]AgentMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rootTaskID) == "" {
		return nil, errors.New("root task identifier is required")
	}
	if limit <= 0 || limit > 10000 {
		limit = 5001
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	root, exists := s.tasks[rootTaskID]
	if !exists {
		return nil, ErrNotFound
	}
	if root.ParentTaskID != "" {
		return nil, errors.New("conversation must be requested for a root task")
	}
	tree := map[string]struct{}{rootTaskID: {}}
	for changed := true; changed; {
		changed = false
		for _, task := range s.tasks {
			if _, parentInTree := tree[task.ParentTaskID]; parentInTree {
				if _, alreadyInTree := tree[task.ID]; !alreadyInTree {
					tree[task.ID] = struct{}{}
					changed = true
				}
			}
		}
	}
	messages := make([]AgentMessage, 0)
	for _, message := range s.agentMessages {
		if _, belongs := tree[message.TaskID]; belongs {
			messages = append(messages, cloneAgentMessage(message))
		}
	}
	sort.Slice(messages, func(i, j int) bool {
		if messages[i].CreatedAt.Equal(messages[j].CreatedAt) {
			return messages[i].ID < messages[j].ID
		}
		return messages[i].CreatedAt.Before(messages[j].CreatedAt)
	})
	if len(messages) > limit {
		messages = messages[len(messages)-limit:]
	}
	return messages, nil
}

func cloneFileClaim(claim FileClaim) FileClaim {
	if claim.ReleasedAt != nil {
		value := *claim.ReleasedAt
		claim.ReleasedAt = &value
	}
	return claim
}

func cloneMergeProposal(proposal MergeProposal) MergeProposal {
	if proposal.ReviewedAt != nil {
		value := *proposal.ReviewedAt
		proposal.ReviewedAt = &value
	}
	if proposal.AppliedAt != nil {
		value := *proposal.AppliedAt
		proposal.AppliedAt = &value
	}
	return proposal
}

func (s *Store) CreateFileClaimWithAudit(ctx context.Context, claim FileClaim, event AuditEvent) (FileClaim, error) {
	if err := ctx.Err(); err != nil {
		return FileClaim{}, err
	}
	path, err := NormalizeProjectPath(claim.Path)
	if err != nil {
		return FileClaim{}, err
	}
	now := time.Now().UTC()
	claim.Path = path
	claim.ExpiresAt = claim.ExpiresAt.UTC()
	if claim.ID == "" || claim.TaskID == "" || claim.AgentID == "" || !claim.ExpiresAt.After(now) || claim.ExpiresAt.After(now.Add(MaxFileClaimLifetime)) {
		return FileClaim{}, errors.New("file claim ID, task, agent and expiry (within 15 minutes) are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return FileClaim{}, err
	}
	if _, exists := s.fileClaims[claim.ID]; exists {
		return FileClaim{}, ErrConflict
	}
	task, exists := s.tasks[claim.TaskID]
	if !exists {
		return FileClaim{}, ErrNotFound
	}
	if task.AgentID != claim.AgentID || task.Status != "running" {
		return FileClaim{}, ErrConflict
	}
	agent, exists := s.agents[claim.AgentID]
	if !exists {
		return FileClaim{}, ErrNotFound
	}
	if agent.Role != "worker" || agent.Status != "active" {
		return FileClaim{}, ErrConflict
	}
	rootID, err := rootTaskIDLocked(s.tasks, claim.TaskID)
	if err != nil {
		return FileClaim{}, err
	}
	if claim.RootTaskID != "" && claim.RootTaskID != rootID {
		return FileClaim{}, ErrConflict
	}
	for _, existing := range s.fileClaims {
		if existing.RootTaskID == rootID && existing.Status == "active" && existing.ExpiresAt.After(now) && pathsOverlap(existing.Path, claim.Path) {
			return FileClaim{}, ErrConflict
		}
	}
	claim.RootTaskID, claim.Status, claim.CreatedAt = rootID, "active", now
	s.fileClaims[claim.ID] = cloneFileClaim(claim)
	if event.Actor == "" {
		event.Actor = claim.AgentID
	}
	if event.TaskID == "" {
		event.TaskID = claim.TaskID
	}
	if event.AgentID == "" {
		event.AgentID = claim.AgentID
	}
	event.Action, event.Decision = "workspace.file_claimed", "allow"
	event.Resource, event.Result = claim.Path, claim.ID
	appendAuditLocked(s, event)
	return cloneFileClaim(claim), nil
}

func (s *Store) ReleaseFileClaimWithAudit(ctx context.Context, claimID, agentID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	claim, exists := s.fileClaims[claimID]
	if !exists {
		return ErrNotFound
	}
	if claim.Status != "active" || !claim.ExpiresAt.After(time.Now().UTC()) {
		return ErrConflict
	}
	ownerRelease := event.Actor == "owner"
	if !ownerRelease && (agentID == "" || claim.AgentID != agentID || event.Actor != agentID) {
		return ErrConflict
	}
	now := time.Now().UTC()
	claim.Status, claim.ReleasedAt = "released", &now
	s.fileClaims[claimID] = claim
	if event.Actor == "" {
		event.Actor = claim.AgentID
	}
	event.TaskID, event.AgentID = claim.TaskID, claim.AgentID
	event.Action, event.Decision = "workspace.file_claim_released", "allow"
	event.Resource, event.Result = claim.Path, claim.ID
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) FileClaimsForTaskTree(ctx context.Context, taskID string) ([]FileClaim, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rootID, err := rootTaskIDLocked(s.tasks, taskID)
	if err != nil {
		return nil, err
	}
	claims := make([]FileClaim, 0)
	now := time.Now().UTC()
	for _, claim := range s.fileClaims {
		if claim.RootTaskID != rootID {
			continue
		}
		copy := cloneFileClaim(claim)
		if copy.Status == "active" && !copy.ExpiresAt.After(now) {
			copy.Status = "expired"
		}
		claims = append(claims, copy)
	}
	sort.Slice(claims, func(i, j int) bool {
		if claims[i].CreatedAt.Equal(claims[j].CreatedAt) {
			return claims[i].ID < claims[j].ID
		}
		return claims[i].CreatedAt.Before(claims[j].CreatedAt)
	})
	return claims, nil
}

func (s *Store) CreateMergeProposalWithAudit(ctx context.Context, proposal MergeProposal, event AuditEvent) (MergeProposal, error) {
	if err := ctx.Err(); err != nil {
		return MergeProposal{}, err
	}
	if proposal.ID == "" || proposal.ClaimID == "" || !sha256DigestPattern.MatchString(proposal.ContentSHA256) || proposal.ArtifactID != "sha256:"+proposal.ContentSHA256 || !validOptionalSHA256(proposal.BaseSHA256) {
		return MergeProposal{}, errors.New("merge proposal requires an immutable SHA-256 artifact reference and optional valid base digest")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return MergeProposal{}, err
	}
	if _, exists := s.mergeProposals[proposal.ID]; exists {
		return MergeProposal{}, ErrConflict
	}
	claim, exists := s.fileClaims[proposal.ClaimID]
	if !exists {
		return MergeProposal{}, ErrNotFound
	}
	now := time.Now().UTC()
	if claim.Status != "active" || !claim.ExpiresAt.After(now) || claim.TaskID != proposal.TaskID || claim.AgentID != proposal.AgentID {
		return MergeProposal{}, ErrConflict
	}
	task, exists := s.tasks[proposal.TaskID]
	if !exists {
		return MergeProposal{}, ErrNotFound
	}
	rootID, err := rootTaskIDLocked(s.tasks, proposal.TaskID)
	if err != nil {
		return MergeProposal{}, err
	}
	if rootID != claim.RootTaskID || task.AgentID != proposal.AgentID || task.Status != "running" {
		return MergeProposal{}, ErrConflict
	}
	artifactKnown, artifactActive := false, false
	for _, artifact := range s.sandboxArtifacts {
		if artifact.ArtifactID != proposal.ArtifactID {
			continue
		}
		artifactKnown = true
		artifactActive = artifactActive || artifact.Status == "active"
	}
	if artifactKnown && !artifactActive {
		return MergeProposal{}, ErrConflict
	}
	for _, existing := range s.mergeProposals {
		if existing.ClaimID == claim.ID && existing.Status == "pending" {
			return MergeProposal{}, ErrConflict
		}
	}
	proposal.RootTaskID, proposal.TargetPath = rootID, claim.Path
	proposal.Status, proposal.CreatedAt = "pending", now
	s.mergeProposals[proposal.ID] = cloneMergeProposal(proposal)
	if event.Actor == "" {
		event.Actor = proposal.AgentID
	}
	if event.TaskID == "" {
		event.TaskID = proposal.TaskID
	}
	if event.AgentID == "" {
		event.AgentID = proposal.AgentID
	}
	event.Action, event.Decision = "workspace.merge_proposed", "allow"
	event.Resource, event.Result = proposal.TargetPath, proposal.ID
	appendAuditLocked(s, event)
	return cloneMergeProposal(proposal), nil
}

func (s *Store) ReviewMergeProposalWithAudit(ctx context.Context, proposalID, decision, note string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if decision != "approve" && decision != "reject" {
		return errors.New("merge review decision must be approve or reject")
	}
	if len(note) > 1000 {
		return errors.New("merge review note exceeds 1000 bytes")
	}
	if event.Actor != "owner" {
		return errors.New("merge proposal review requires the owner actor")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	proposal, exists := s.mergeProposals[proposalID]
	if !exists {
		return ErrNotFound
	}
	if proposal.Status != "pending" {
		return ErrConflict
	}
	now := time.Now().UTC()
	if decision == "approve" {
		proposal.Status = "approved"
	} else {
		proposal.Status = "rejected"
	}
	proposal.ReviewNote, proposal.ReviewedAt = note, &now
	s.mergeProposals[proposalID] = proposal
	event.TaskID, event.AgentID = proposal.TaskID, proposal.AgentID
	event.Action, event.Decision = "workspace.merge_reviewed", decision
	event.Resource, event.Result = proposal.TargetPath, proposal.ID+": "+note
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) MergeProposalsForTaskTree(ctx context.Context, taskID string) ([]MergeProposal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rootID, err := rootTaskIDLocked(s.tasks, taskID)
	if err != nil {
		return nil, err
	}
	proposals := make([]MergeProposal, 0)
	for _, proposal := range s.mergeProposals {
		if proposal.RootTaskID == rootID {
			proposals = append(proposals, cloneMergeProposal(proposal))
		}
	}
	sort.Slice(proposals, func(i, j int) bool {
		if proposals[i].CreatedAt.Equal(proposals[j].CreatedAt) {
			return proposals[i].ID < proposals[j].ID
		}
		return proposals[i].CreatedAt.Before(proposals[j].CreatedAt)
	})
	return proposals, nil
}

// ListMergeProposals returns a bounded, newest-first inventory page. The
// `(CreatedAt, ID)` cursor gives deterministic pagination when timestamps tie.
func (s *Store) ListMergeProposals(ctx context.Context, before time.Time, beforeID string, limit int) ([]MergeProposal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 101 || before.IsZero() != (beforeID == "") {
		return nil, errors.New("artifact inventory cursor or page size is invalid")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	proposals := make([]MergeProposal, 0, len(s.mergeProposals))
	for _, proposal := range s.mergeProposals {
		if !before.IsZero() && (proposal.CreatedAt.After(before) || proposal.CreatedAt.Equal(before) && proposal.ID >= beforeID) {
			continue
		}
		proposals = append(proposals, cloneMergeProposal(proposal))
	}
	sort.Slice(proposals, func(i, j int) bool {
		if proposals[i].CreatedAt.Equal(proposals[j].CreatedAt) {
			return proposals[i].ID > proposals[j].ID
		}
		return proposals[i].CreatedAt.After(proposals[j].CreatedAt)
	})
	if len(proposals) > limit {
		proposals = proposals[:limit]
	}
	return proposals, nil
}

func (s *Store) GetMergeProposal(ctx context.Context, proposalID string) (MergeProposal, bool, error) {
	if err := ctx.Err(); err != nil {
		return MergeProposal{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	proposal, exists := s.mergeProposals[proposalID]
	if !exists {
		return MergeProposal{}, false, nil
	}
	return cloneMergeProposal(proposal), true, nil
}

func (s *Store) MarkMergeProposalAppliedWithAudit(ctx context.Context, proposalID string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Actor != "owner" {
		return errors.New("applying a merge proposal requires the owner actor")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	proposal, exists := s.mergeProposals[proposalID]
	if !exists {
		return ErrNotFound
	}
	if proposal.Status != "approved" {
		return ErrConflict
	}
	now := time.Now().UTC()
	proposal.Status, proposal.AppliedAt = "applied", &now
	s.mergeProposals[proposalID] = proposal
	event.TaskID, event.AgentID = proposal.TaskID, proposal.AgentID
	event.Action, event.Decision = "workspace.merge_applied", "allow"
	event.Resource, event.Result = proposal.TargetPath, proposal.ID
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) GetAgentManifest(ctx context.Context, taskID string) (SignedAgentManifest, bool, error) {
	if err := ctx.Err(); err != nil {
		return SignedAgentManifest{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	manifest, exists := s.manifests[taskID]
	if !exists {
		return SignedAgentManifest{}, false, nil
	}
	return cloneSignedManifest(manifest), true, nil
}

func (s *Store) ChildTasks(ctx context.Context, parentTaskID string) ([]Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, exists := s.tasks[parentTaskID]; !exists {
		return nil, ErrNotFound
	}
	children := make([]Task, 0)
	for _, task := range s.tasks {
		if task.ParentTaskID == parentTaskID {
			children = append(children, task)
		}
	}
	sort.Slice(children, func(i, j int) bool { return children[i].CreatedAt.Before(children[j].CreatedAt) })
	return children, nil
}

func (s *Store) ChildReports(ctx context.Context, parentTaskID string) ([]TaskChildReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, exists := s.tasks[parentTaskID]; !exists {
		return nil, ErrNotFound
	}
	reports := make([]TaskChildReport, 0)
	for _, child := range s.tasks {
		if child.ParentTaskID != parentTaskID {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		child.Acceptance = append([]string(nil), child.Acceptance...)
		child.Dependencies = append([]string(nil), child.Dependencies...)
		report := TaskChildReport{Task: child}
		for _, memory := range s.memory {
			if memory.SourceTask != child.ID || memory.Category != "agent-output" || memory.Scope != "task-private" {
				continue
			}
			if report.Output == nil || memory.UpdatedAt.After(report.Output.UpdatedAt) || (memory.UpdatedAt.Equal(report.Output.UpdatedAt) && memory.ID > report.Output.ID) {
				copy := memory
				report.Output = &copy
			}
		}
		if child.Status == "rejected" {
			for i := len(s.audit) - 1; i >= 0; i-- {
				if s.audit[i].TaskID == child.ID && s.audit[i].Action == "task.verified" && s.audit[i].Decision == "reject" {
					report.VerificationNote = s.audit[i].Result
					break
				}
			}
		}
		if child.Status == "failed" {
			for i := len(s.audit) - 1; i >= 0; i-- {
				if s.audit[i].TaskID == child.ID && (s.audit[i].Action == "task.failed" || s.audit[i].Action == "task.dependency_failed") {
					report.FailureReason = s.audit[i].Result
					break
				}
			}
		}
		reports = append(reports, report)
	}
	sort.Slice(reports, func(i, j int) bool {
		if reports[i].Task.CreatedAt.Equal(reports[j].Task.CreatedAt) {
			return reports[i].Task.ID < reports[j].Task.ID
		}
		return reports[i].Task.CreatedAt.Before(reports[j].Task.CreatedAt)
	})
	return reports, nil
}

func (s *Store) PendingOutbox(_ context.Context, limit int) ([]OutboxEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	out := make([]OutboxEvent, 0, len(s.outbox))
	for _, event := range s.outbox {
		out = append(out, event)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s *Store) MarkOutboxPublished(_ context.Context, id, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.outbox[id]; !ok {
		return ErrNotFound
	}
	delete(s.outbox, id)
	return nil
}

func (s *Store) GetAgent(id string) (Agent, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	agent, exists := s.agents[id]
	return cloneAgentProfile(agent), exists
}

func (s *Store) SetAgentStatusWithAudit(ctx context.Context, id, status string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if status != "active" && status != "paused" {
		return errors.New("worker agent status must be active or paused")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	agent, exists := s.agents[id]
	if !exists {
		return ErrNotFound
	}
	if agent.Role != "worker" {
		return ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	agent.Status, agent.UpdatedAt = status, time.Now().UTC()
	s.agents[id] = agent
	if event.Actor == "" {
		event.Actor = "owner"
	}
	if event.AgentID == "" {
		event.AgentID = id
	}
	if event.Action == "" {
		if status == "active" {
			event.Action = "agent.activated"
		} else {
			event.Action = "agent.paused"
		}
	}
	event.Decision, event.Result = "allow", status
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) UpdateAgentProfileWithAudit(ctx context.Context, id string, expectedVersion uint64, model, instructions string, maxLLMCalls int, event AuditEvent) (Agent, error) {
	if err := ctx.Err(); err != nil {
		return Agent{}, err
	}
	model = strings.TrimSpace(model)
	if model == "" || len(model) > 128 || strings.ContainsRune(model, '\x00') || len(instructions) > 4000 || strings.ContainsRune(instructions, '\x00') || maxLLMCalls < 1 || maxLLMCalls > 20 || expectedVersion == 0 {
		return Agent{}, errors.New("worker profile fields or expected version are invalid")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	agent, exists := s.agents[id]
	if !exists {
		return Agent{}, ErrNotFound
	}
	if agent.Role != "worker" || agent.Status != "paused" || agent.ProfileVersion != expectedVersion || agent.ProfileVersion == ^uint64(0) {
		return Agent{}, ErrConflict
	}
	for _, task := range s.tasks {
		if task.AgentID == id && task.Status != "completed" && task.Status != "rejected" && task.Status != "failed" {
			return Agent{}, ErrConflict
		}
	}
	if err := ctx.Err(); err != nil {
		return Agent{}, err
	}
	agent.Model, agent.Instructions, agent.MaxLLMCalls = model, instructions, maxLLMCalls
	agent.ProfileVersion++
	agent.UpdatedAt = time.Now().UTC()
	s.agents[id] = cloneAgentProfile(agent)
	if event.Actor == "" {
		event.Actor = "owner"
	}
	if event.AgentID == "" {
		event.AgentID = id
	}
	event.Action, event.Decision = "agent.profile.updated", "allow"
	event.Resource = fmt.Sprintf("profile:%d", agent.ProfileVersion)
	event.Result = fmt.Sprintf("model=%s max_llm_calls=%d", model, maxLLMCalls)
	appendAuditLocked(s, event)
	return cloneAgentProfile(agent), nil
}

func (s *Store) HasAgent(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.agents[id]
	return ok
}

func (s *Store) HasTask(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.tasks[id]
	return ok
}

func (s *Store) GetTask(id string) (Task, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	task, ok := s.tasks[id]
	return task, ok
}

func dependenciesSatisfiedLocked(tasks map[string]Task, task Task) bool {
	for _, dependencyID := range task.Dependencies {
		dependency, exists := tasks[dependencyID]
		if !exists || dependency.Status != "completed" {
			return false
		}
	}
	return true
}

func (s *Store) TaskDependenciesSatisfied(ctx context.Context, id string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	task, exists := s.tasks[id]
	if !exists {
		return false, ErrNotFound
	}
	for _, dependencyID := range task.Dependencies {
		dependency, exists := s.tasks[dependencyID]
		if exists && (dependency.Status == "rejected" || dependency.Status == "failed") {
			return false, fmt.Errorf("%w: %s", ErrDependencyFailed, dependencyID)
		}
	}
	return dependenciesSatisfiedLocked(s.tasks, task), nil
}

func (s *Store) MarkTaskFailedWithAudit(ctx context.Context, id, reason string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(reason) > 1000 {
		return errors.New("task failure reason exceeds 1000 bytes")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, exists := s.tasks[id]
	if !exists {
		return ErrNotFound
	}
	if task.Status != "queued" && task.Status != "running" {
		return ErrConflict
	}
	now := time.Now().UTC()
	task.Status, task.UpdatedAt = "failed", now
	s.tasks[id] = task
	if event.Actor == "" {
		event.Actor = "system"
	}
	if event.TaskID == "" {
		event.TaskID = id
	}
	if event.AgentID == "" {
		event.AgentID = task.AgentID
	}
	if event.Action == "" {
		event.Action = "task.failed"
	}
	event.Decision, event.Result = "deny", reason
	if event.Resource == "" {
		event.Resource = task.ParentTaskID
	}
	appendAuditLocked(s, event)
	if task.ParentTaskID != "" {
		if parent, ok := s.tasks[task.ParentTaskID]; ok && parent.Status == "awaiting_children" && !hasPendingChildrenLocked(s.tasks, parent.ID) {
			s.queueParentResumeLocked(parent, id)
		}
	}
	return nil
}

func (s *Store) ClaimTask(id string, staleBefore time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok || !dependenciesSatisfiedLocked(s.tasks, task) || (task.Status != "queued" && !(task.Status == "running" && task.UpdatedAt.Before(staleBefore))) {
		return false
	}
	task.Status = "running"
	task.WaitingMessageID = ""
	task.WaitingForAgentMessage = false
	// Keep ResumeMessageID until the successful result transaction commits.
	// A task may be claimed by a second consumer while an older invocation is
	// unwinding; the new invocation still needs the correlated message.
	task.ClaimGeneration++
	task.UpdatedAt = time.Now().UTC()
	s.tasks[id] = task
	return true
}

// VerifyTaskWithAudit is the owner/reviewer transition that makes a worker
// result eligible for downstream dependencies. The decision and audit record
// are written under the same lock in the local development repository.
func (s *Store) VerifyTaskWithAudit(ctx context.Context, id, decision, note string, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	decision = strings.TrimSpace(decision)
	if decision != "accept" && decision != "reject" {
		return errors.New("verification decision must be accept or reject")
	}
	if len(note) > 1000 {
		return errors.New("verification note exceeds 1000 bytes")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, exists := s.tasks[id]
	if !exists {
		return ErrNotFound
	}
	if task.Status != "awaiting_verification" {
		return ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if decision == "accept" {
		task.Status = "completed"
	} else {
		task.Status = "rejected"
	}
	task.UpdatedAt = time.Now().UTC()
	s.tasks[id] = task
	if task.ParentTaskID != "" {
		parent, exists := s.tasks[task.ParentTaskID]
		if exists && parent.Status == "awaiting_children" && !hasPendingChildrenLocked(s.tasks, parent.ID) {
			s.queueParentResumeLocked(parent, id)
		}
	}
	if event.Actor == "" {
		event.Actor = "owner"
	}
	if event.TaskID == "" {
		event.TaskID = id
	}
	if event.AgentID == "" {
		event.AgentID = task.AgentID
	}
	if event.Action == "" {
		event.Action = "task.verified"
	}
	event.Decision = decision
	event.Result = note
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) UpdateTaskStatus(id, status string) bool {
	if strings.TrimSpace(status) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok {
		return false
	}
	task.Status = status
	task.UpdatedAt = time.Now().UTC()
	s.tasks[id] = task
	return true
}

func (s *Store) RequeueRunningTask(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok || task.Status != "running" {
		return false
	}
	task.Status, task.UpdatedAt = "queued", time.Now().UTC()
	s.tasks[id] = task
	return true
}

func hasChildrenLocked(tasks map[string]Task, parentTaskID string) bool {
	for _, child := range tasks {
		if child.ParentTaskID == parentTaskID {
			return true
		}
	}
	return false
}

func hasPendingChildrenLocked(tasks map[string]Task, parentTaskID string) bool {
	for _, child := range tasks {
		if child.ParentTaskID == parentTaskID && child.Status != "completed" && child.Status != "rejected" && child.Status != "failed" {
			return true
		}
	}
	return false
}

func (s *Store) queueParentResumeLocked(parent Task, completedChildID string) {
	parent.Status, parent.UpdatedAt = "queued", time.Now().UTC()
	s.tasks[parent.ID] = parent
	now := time.Now().UTC()
	resumeID := newID()
	s.outbox[resumeID] = OutboxEvent{ID: resumeID, Type: "task.resume", TaskID: parent.ID, Payload: map[string]any{"parent_task_id": parent.ID, "completed_child_id": completedChildID}, CreatedAt: now}
	appendAuditLocked(s, AuditEvent{ID: newID(), Actor: "system", TaskID: parent.ID, AgentID: parent.AgentID, Action: "task.resume_queued", Decision: "allow", Resource: completedChildID, Result: resumeID, CreatedAt: now})
}

func (s *Store) CompleteTaskWithMemory(id string, memory MemoryRecord) error {
	return s.CompleteTaskWithMemoryAndAudit(context.Background(), id, memory, AuditEvent{})
}

func (s *Store) CompleteTaskWithMemoryAndAudit(ctx context.Context, id string, memory MemoryRecord, event AuditEvent) error {
	return s.CompleteTaskWithMemoryAndAuditStatus(ctx, id, memory, event, "awaiting_verification")
}

func (s *Store) CompleteTaskWithMemoryAndAuditStatus(ctx context.Context, id string, memory MemoryRecord, event AuditEvent, nextStatus string) error {
	if nextStatus != "awaiting_verification" && nextStatus != "awaiting_children" {
		return errors.New("task result status must be awaiting_verification or awaiting_children")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok {
		return ErrNotFound
	}
	if task.Status != "running" {
		return ErrConflict
	}
	if memory.Scope != "task-private" || memory.SourceTask != id {
		return errors.New("task result memory must be scoped to its source task")
	}
	if memory.ID == "" {
		return errors.New("memory record ID is required")
	}
	if _, exists := s.memory[memory.ID]; exists {
		return ErrConflict
	}
	hasChildren := hasChildrenLocked(s.tasks, id)
	if nextStatus == "awaiting_children" && !hasChildren {
		return errors.New("awaiting_children requires at least one child task")
	}
	// Repository state is authoritative: a child can be delegated after the
	// worker assembled its provisional/final status snapshot. Never permit
	// the parent to enter owner verification while a child remains pending.
	if hasChildren && hasPendingChildrenLocked(s.tasks, id) {
		nextStatus = "awaiting_children"
	}
	now := time.Now().UTC()
	task.Status, task.UpdatedAt = nextStatus, now
	// Consume the resume pointer in the same transaction as the output. If the
	// invocation crashes before this commit, the next attempt still sees it.
	task.ResumeMessageID = ""
	task.WaitingMessageID = ""
	task.WaitingForAgentMessage = false
	memory.UpdatedAt = now
	s.tasks[id] = task
	s.memory[memory.ID] = memory
	if nextStatus == "awaiting_children" && !hasPendingChildrenLocked(s.tasks, id) {
		s.queueParentResumeLocked(task, id)
	}
	if event.Action != "" {
		if event.TaskID == "" {
			event.TaskID = id
		}
		if event.Resource == "" {
			event.Resource = memory.ID
		}
		appendAuditLocked(s, event)
	}
	return nil
}

func (s *Store) Approvals() []ApprovalRequest {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ApprovalRequest, 0, len(s.approvals))
	for _, v := range s.approvals {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}
func (s *Store) GetApproval(id string) (ApprovalRequest, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.approvals[id]
	return v, ok
}
func (s *Store) PutApproval(a ApprovalRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.approvals[a.ID] = a
}

func (s *Store) PutApprovalWithAudit(ctx context.Context, a ApprovalRequest, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.approvals[a.ID] = a
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) ConsumeApprovalWithAudit(ctx context.Context, id, fingerprint string, now time.Time, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request, ok := s.approvals[id]
	if !ok || request.ActionFingerprint != fingerprint || request.Status != "approved" || request.UsedAt != nil || !request.ExpiresAt.After(now) {
		return ErrConflict
	}
	request.Status = "consumed"
	request.UsedAt = &now
	s.approvals[id] = request
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) ConsumeApproval(id, fingerprint string, now time.Time) error {
	return s.ConsumeApprovalWithAudit(context.Background(), id, fingerprint, now, AuditEvent{Actor: "system", Action: "approval.consumed", Decision: "allow", ApprovalID: id, Result: "authorized-once"})
}

func (s *Store) Memory() []MemoryRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]MemoryRecord, 0, len(s.memory))
	for _, v := range s.memory {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}
func (s *Store) PutMemory(m MemoryRecord) { s.mu.Lock(); defer s.mu.Unlock(); s.memory[m.ID] = m }
func (s *Store) PutMemoryWithAudit(ctx context.Context, m MemoryRecord, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.memory[m.ID] = m
	if event.Resource == "" {
		event.Resource = m.ID
	}
	appendAuditLocked(s, event)
	return nil
}
func (s *Store) DeleteMemory(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.memory[id]; !ok {
		return false
	}
	delete(s.memory, id)
	return true
}
func (s *Store) DeleteMemoryWithAudit(ctx context.Context, id string, event AuditEvent) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.memory[id]; !ok {
		return false, nil
	}
	delete(s.memory, id)
	appendAuditLocked(s, event)
	return true, nil
}

func (s *Store) Skills() []Skill {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Skill, 0, len(s.skills))
	for _, v := range s.skills {
		out = append(out, v)
	}
	return out
}
func (s *Store) PutSkill(skill Skill) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if skill.ID == "" {
		skill.ID = newID()
	}
	if skill.CreatedAt.IsZero() {
		skill.CreatedAt = time.Now().UTC()
	}
	s.skills[skill.ID] = skill
}
func (s *Store) PutSkillWithAudit(ctx context.Context, skill Skill, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if skill.ID == "" {
		skill.ID = newID()
	}
	if skill.CreatedAt.IsZero() {
		skill.CreatedAt = time.Now().UTC()
	}
	s.skills[skill.ID] = skill
	if event.Resource == "" {
		event.Resource = skill.ID
	}
	appendAuditLocked(s, event)
	return nil
}
func (s *Store) Permissions() []ToolPermission {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]ToolPermission(nil), s.permissions...)
}
func (s *Store) SetPermission(p ToolPermission) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.permissions {
		if existing.AgentID == p.AgentID && existing.Tool == p.Tool && existing.Resource == p.Resource && existing.Operation == p.Operation {
			s.permissions[i] = p
			return
		}
	}
	s.permissions = append(s.permissions, p)
}

// SetPermissionWithAudit applies a policy change and records its audit event
// under the same lock so readers cannot observe an unaudited permission update.
func (s *Store) SetPermissionWithAudit(ctx context.Context, p ToolPermission, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.permissions {
		if existing.AgentID == p.AgentID && existing.Tool == p.Tool && existing.Resource == p.Resource && existing.Operation == p.Operation {
			s.permissions[i] = p
			appendAuditLocked(s, event)
			return nil
		}
	}
	s.permissions = append(s.permissions, p)
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) GlobalPolicyState(ctx context.Context) (bool, uint64, error) {
	if err := ctx.Err(); err != nil {
		return true, 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.globalKill, s.policyVersion, nil
}

func (s *Store) SetGlobalPolicyStateWithAudit(ctx context.Context, enabled bool, event AuditEvent) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if event.Actor == "" || event.Action == "" || event.Decision == "" {
		return 0, errors.New("policy audit actor, action and decision are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.globalKill = enabled
	s.policyVersion++
	appendAuditLocked(s, event)
	return s.policyVersion, nil
}

func (s *Store) AgentRevocationState(ctx context.Context, agentID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	revoked, exists := s.agentRevoked[agentID]
	_, agentExists := s.agents[agentID]
	if !exists || !agentExists {
		return true, ErrNotFound
	}
	return revoked, nil
}

func (s *Store) SetAgentRevocationStateWithAudit(ctx context.Context, agentID string, revoked bool, event AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Actor == "" || event.Action == "" || event.Decision == "" || agentID == "" {
		return errors.New("agent policy state and audit fields are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.agents[agentID]; !exists {
		return ErrNotFound
	}
	s.agentRevoked[agentID] = revoked
	appendAuditLocked(s, event)
	return nil
}

func (s *Store) AuditEvents() []AuditEvent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]AuditEvent(nil), s.audit...)
}

// AuditEventsForTaskTree returns only events belonging to a root task and its
// descendants. The newest bounded window is returned in chronological order.
func (s *Store) AuditEventsForTaskTree(ctx context.Context, rootTaskID string, limit int) ([]AuditEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rootTaskID) == "" {
		return nil, errors.New("root task identifier is required")
	}
	if limit <= 0 || limit > 10000 {
		limit = 5001
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	root, exists := s.tasks[rootTaskID]
	if !exists {
		return nil, ErrNotFound
	}
	if root.ParentTaskID != "" {
		return nil, errors.New("conversation must be requested for a root task")
	}
	tree := map[string]struct{}{rootTaskID: {}}
	for changed := true; changed; {
		changed = false
		for _, task := range s.tasks {
			if _, ok := tree[task.ParentTaskID]; !ok {
				continue
			}
			if _, exists := tree[task.ID]; exists {
				continue
			}
			tree[task.ID] = struct{}{}
			changed = true
		}
	}
	events := make([]AuditEvent, 0)
	for _, event := range s.audit {
		if _, ok := tree[event.TaskID]; ok {
			events = append(events, event)
		}
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].CreatedAt.Equal(events[j].CreatedAt) {
			return events[i].ID > events[j].ID
		}
		return events[i].CreatedAt.After(events[j].CreatedAt)
	})
	if len(events) > limit {
		events = events[:limit]
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].CreatedAt.Equal(events[j].CreatedAt) {
			return events[i].ID < events[j].ID
		}
		return events[i].CreatedAt.Before(events[j].CreatedAt)
	})
	return events, nil
}

// TaskOutputsForTaskTree returns the latest active private output per task in
// one delegation tree, avoiding an N+1 read for every child task.
func (s *Store) TaskOutputsForTaskTree(ctx context.Context, rootTaskID string, limit int) ([]MemoryRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rootTaskID) == "" {
		return nil, errors.New("root task identifier is required")
	}
	if limit <= 0 || limit > 2000 {
		limit = 1001
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	root, exists := s.tasks[rootTaskID]
	if !exists {
		return nil, ErrNotFound
	}
	if root.ParentTaskID != "" {
		return nil, errors.New("conversation must be requested for a root task")
	}
	tree := map[string]struct{}{rootTaskID: {}}
	for changed := true; changed; {
		changed = false
		for _, task := range s.tasks {
			if _, ok := tree[task.ParentTaskID]; !ok {
				continue
			}
			if _, exists := tree[task.ID]; exists {
				continue
			}
			tree[task.ID] = struct{}{}
			changed = true
		}
	}
	latest := make(map[string]MemoryRecord)
	for _, record := range s.memory {
		if _, ok := tree[record.SourceTask]; !ok || record.Scope != "task-private" || record.Category != "agent-output" || record.Status != "active" {
			continue
		}
		current, exists := latest[record.SourceTask]
		if !exists || record.UpdatedAt.After(current.UpdatedAt) || (record.UpdatedAt.Equal(current.UpdatedAt) && record.ID > current.ID) {
			latest[record.SourceTask] = record
		}
	}
	outputs := make([]MemoryRecord, 0, len(latest))
	for _, record := range latest {
		outputs = append(outputs, record)
	}
	sort.Slice(outputs, func(i, j int) bool {
		if outputs[i].UpdatedAt.Equal(outputs[j].UpdatedAt) {
			return outputs[i].ID < outputs[j].ID
		}
		return outputs[i].UpdatedAt.Before(outputs[j].UpdatedAt)
	})
	if len(outputs) > limit {
		outputs = outputs[:limit]
	}
	return outputs, nil
}

func (s *Store) AppendAudit(e AuditEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	appendAuditLocked(s, e)
}

func (s *Store) AppendAuditContext(ctx context.Context, e AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	appendAuditLocked(s, e)
	return nil
}

func (s *Store) AppendAuditOnceContext(ctx context.Context, e AuditEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.ID == "" {
		return errors.New("idempotent audit event requires an ID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.audit {
		if existing.ID == e.ID {
			return nil
		}
	}
	appendAuditLocked(s, e)
	return nil
}

func appendAuditLocked(s *Store, e AuditEvent) {
	if e.ID == "" {
		e.ID = newID()
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	s.audit = append(s.audit, e)
}

func (s *Store) SearchMemory(query string, allowedScopes ...string) []MemoryRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	q := strings.ToLower(query)
	scopes := make(map[string]bool, len(allowedScopes))
	for _, scope := range allowedScopes {
		scopes[scope] = true
	}
	out := make([]MemoryRecord, 0)
	for _, m := range s.memory {
		if len(scopes) > 0 && !scopes[m.Scope] {
			continue
		}
		if q == "" || strings.Contains(strings.ToLower(m.Content), q) || strings.Contains(strings.ToLower(m.Category), q) {
			out = append(out, m)
		}
	}
	return out
}
