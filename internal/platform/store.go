package platform

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kavachflow/kavachflow/internal/evidence"
)

var ErrNotFound = errors.New("record not found")
var ErrConflict = errors.New("record state conflict")

// Store is a safe local development store. Production deployments should use
// the SQL schema in infrastructure/database and keep this interface intact.
type Store struct {
	mu            sync.RWMutex
	agents        map[string]Agent
	tasks         map[string]Task
	approvals     map[string]ApprovalRequest
	memory        map[string]MemoryRecord
	skills        map[string]Skill
	audit         []AuditEvent
	permissions   []ToolPermission
	outbox        map[string]OutboxEvent
	evidence      map[string]evidence.Source
	globalKill    bool
	policyVersion uint64
	agentRevoked  map[string]bool
}

func NewStore() *Store {
	now := time.Now().UTC()
	s := &Store{
		agents: make(map[string]Agent), tasks: make(map[string]Task),
		approvals: make(map[string]ApprovalRequest), memory: make(map[string]MemoryRecord),
		skills: make(map[string]Skill), permissions: make([]ToolPermission, 0), outbox: make(map[string]OutboxEvent), evidence: make(map[string]evidence.Source),
		policyVersion: 1, agentRevoked: make(map[string]bool),
	}
	owner := Agent{ID: "owner", Name: "Owner", Role: "owner", Status: "active", Model: "human", CreatedAt: now, UpdatedAt: now}
	parent := Agent{ID: "parent-orchestrator", Name: "Parent Orchestrator", Role: "orchestrator", Status: "paused", Model: "configurable", Tools: []string{"search_web", "open_url", "extract_page"}, MemoryScopes: []string{"owner-global", "workspace"}, PolicyVersion: 1, CreatedAt: now, UpdatedAt: now}
	s.agents[owner.ID] = owner
	s.agents[parent.ID] = parent
	s.agentRevoked[owner.ID] = false
	s.agentRevoked[parent.ID] = false
	s.permissions = append(s.permissions,
		ToolPermission{AgentID: parent.ID, Tool: "search_web", Resource: "public-web", Operation: "read", Effect: "allow"},
		ToolPermission{AgentID: parent.ID, Tool: "open_url", Resource: "public-web", Operation: "read", Effect: "allow"},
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
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}
func (s *Store) CreateAgent(a Agent) Agent {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	// IDs and lifecycle state are server-owned. Callers may not overwrite
	// reserved identities or manufacture an already-active agent.
	a.ID = newID()
	a.CreatedAt = now
	a.UpdatedAt = now
	a.Status = "paused"
	s.agents[a.ID] = a
	s.agentRevoked[a.ID] = false
	return a
}

func (s *Store) CreateAgentWithAudit(ctx context.Context, a Agent, event AuditEvent) (Agent, error) {
	if err := ctx.Err(); err != nil {
		return Agent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	a.ID, a.CreatedAt, a.UpdatedAt, a.Status = newID(), now, now, "paused"
	s.agents[a.ID] = a
	s.agentRevoked[a.ID] = false
	if event.AgentID == "" {
		event.AgentID = a.ID
	}
	appendAuditLocked(s, event)
	return a, nil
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

func (s *Store) CreateTaskWithOutbox(_ context.Context, t Task) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	t.ID, t.CreatedAt, t.UpdatedAt, t.Status = newID(), now, now, "queued"
	s.tasks[t.ID] = t
	s.outbox[t.ID] = OutboxEvent{ID: t.ID, Type: "task.created", TaskID: t.ID, Payload: map[string]any{"objective": t.Objective, "agent_id": t.AgentID}, CreatedAt: now}
	s.audit = append(s.audit, AuditEvent{ID: newID(), Actor: "owner", TaskID: t.ID, Action: "task.created", Decision: "allow", Result: "queued", CreatedAt: now})
	return t, nil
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
	return dependenciesSatisfiedLocked(s.tasks, task), nil
}

func (s *Store) ClaimTask(id string, staleBefore time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[id]
	if !ok || !dependenciesSatisfiedLocked(s.tasks, task) || (task.Status != "queued" && !(task.Status == "running" && task.UpdatedAt.Before(staleBefore))) {
		return false
	}
	task.Status = "running"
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

func (s *Store) CompleteTaskWithMemory(id string, memory MemoryRecord) error {
	return s.CompleteTaskWithMemoryAndAudit(context.Background(), id, memory, AuditEvent{})
}

func (s *Store) CompleteTaskWithMemoryAndAudit(ctx context.Context, id string, memory MemoryRecord, event AuditEvent) error {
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
	now := time.Now().UTC()
	task.Status, task.UpdatedAt = "awaiting_verification", now
	memory.UpdatedAt = now
	s.tasks[id] = task
	s.memory[memory.ID] = memory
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
