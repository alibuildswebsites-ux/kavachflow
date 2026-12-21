package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

var (
	ErrDenied     = errors.New("operation denied by policy")
	ErrApproval   = errors.New("approval required")
	ErrExpired    = errors.New("approval expired")
	ErrReplay     = errors.New("approval already consumed")
	ErrSecret     = errors.New("memory contains a prohibited secret")
	ErrPrivateURL = errors.New("private or local network URL is blocked")
)

type Decision struct {
	Effect        string `json:"effect"`
	Reason        string `json:"reason"`
	PolicyVersion uint64 `json:"policy_version"`
}

type PolicyEngine struct {
	store  platform.Repository
	shared interface {
		GlobalKill() (bool, error)
		Version() (uint64, error)
		SetGlobalKill(bool) (uint64, error)
	}
	mu         sync.RWMutex
	version    uint64
	globalKill bool
}

func NewPolicyEngine(store platform.Repository) *PolicyEngine {
	return &PolicyEngine{store: store, version: 1}
}

// NewPolicyEngineWithState is for a shared, durable policy backend. Production
// callers should pass RepositoryPolicyState; Redis-only state is not durable
// enough to authorize restart recovery.
func NewPolicyEngineWithState(store platform.Repository, shared interface {
	GlobalKill() (bool, error)
	Version() (uint64, error)
	SetGlobalKill(bool) (uint64, error)
}) *PolicyEngine {
	policy := NewPolicyEngine(store)
	policy.shared = shared
	return policy
}
func (p *PolicyEngine) Version() uint64 {
	if p.shared != nil {
		if version, err := p.shared.Version(); err == nil && version > 0 {
			p.mu.Lock()
			p.version = version
			p.mu.Unlock()
		}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, version, err := p.store.GlobalPolicyState(ctx); err == nil && version > 0 {
			return version
		}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.version
}
func (p *PolicyEngine) GlobalKill() bool {
	if p.shared != nil {
		if enabled, err := p.shared.GlobalKill(); err == nil {
			p.mu.Lock()
			p.globalKill = enabled
			p.mu.Unlock()
			return enabled
		}
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	enabled, _, err := p.store.GlobalPolicyState(ctx)
	if err != nil {
		return true
	}
	return enabled
}
func (p *PolicyEngine) SetGlobalKill(enabled bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return p.SetGlobalKillContext(ctx, enabled, platform.AuditEvent{ID: newID(), Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: fmt.Sprint(enabled), CreatedAt: time.Now().UTC()})
}

func (p *PolicyEngine) SetGlobalKillContext(ctx context.Context, enabled bool, event platform.AuditEvent) error {
	if err := preparePolicyAudit(&event); err != nil {
		return err
	}
	if p.shared != nil {
		var version uint64
		var err error
		if audited, ok := p.shared.(interface {
			SetGlobalKillWithAudit(context.Context, bool, platform.AuditEvent) (uint64, error)
		}); ok {
			version, err = audited.SetGlobalKillWithAudit(ctx, enabled, event)
		} else {
			return errors.New("shared policy backend does not support atomic audited updates")
		}
		if err != nil {
			p.mu.Lock()
			p.globalKill = true
			p.mu.Unlock()
			return err
		}
		p.mu.Lock()
		p.globalKill = enabled
		if version > 0 {
			p.version = version
		}
		p.mu.Unlock()
		return nil
	}
	version, err := p.store.SetGlobalPolicyStateWithAudit(ctx, enabled, event)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.globalKill = enabled
	p.version = version
	return nil
}
func (p *PolicyEngine) Evaluate(agentID, tool, resource, operation string, approvalConfigured bool) Decision {
	version := p.Version()
	if p.GlobalKill() {
		return Decision{Effect: "deny", Reason: "global kill switch is active", PolicyVersion: version}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	matchedAllow := false
	approvalRequired := approvalConfigured
	for _, permission := range p.store.Permissions() {
		if permission.AgentID != agentID || permission.Tool != tool || !prefixMatch(permission.Resource, resource) || (permission.Operation != operation && permission.Operation != "*") {
			continue
		}
		// Deny-overrides is intentional: rule insertion order must never let an
		// earlier allow shadow a later explicit deny for the same resource.
		if permission.Effect == "deny" {
			return Decision{Effect: "deny", Reason: "explicit deny rule takes precedence over matching grants", PolicyVersion: version}
		}
		if permission.Effect == "allow" {
			matchedAllow = true
			approvalRequired = approvalRequired || permission.Approval
		}
	}
	if !matchedAllow {
		return Decision{Effect: "deny", Reason: "no matching explicit permission", PolicyVersion: version}
	}
	if approvalRequired {
		return Decision{Effect: "approval_required", Reason: "owner approval is required by the operation or a matching permission", PolicyVersion: version}
	}
	return Decision{Effect: "allow", Reason: "explicit permission grant with no matching deny", PolicyVersion: version}
}
func prefixMatch(scope, resource string) bool {
	return scope == resource || strings.HasSuffix(scope, "*") && strings.HasPrefix(resource, strings.TrimSuffix(scope, "*"))
}

type ApprovalBroker struct {
	store  platform.Repository
	policy *PolicyEngine
	mu     sync.Mutex
}

func NewApprovalBroker(store platform.Repository, policy *PolicyEngine) *ApprovalBroker {
	return &ApprovalBroker{store: store, policy: policy}
}
func Fingerprint(tool, operation string, arguments any, resources []string, policyVersion uint64) (string, error) {
	payload := struct {
		Tool          string   `json:"tool"`
		Operation     string   `json:"operation"`
		Arguments     any      `json:"arguments"`
		Resources     []string `json:"resources"`
		PolicyVersion uint64   `json:"policy_version"`
	}{tool, operation, arguments, append([]string(nil), resources...), policyVersion}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
func (b *ApprovalBroker) Request(agentID, taskID, tool, operation string, arguments any, resources []string, risk, preview string, ttl time.Duration) (platform.ApprovalRequest, error) {
	return b.RequestContext(context.Background(), agentID, taskID, tool, operation, arguments, resources, risk, preview, ttl)
}

func (b *ApprovalBroker) RequestContext(ctx context.Context, agentID, taskID, tool, operation string, arguments any, resources []string, risk, preview string, ttl time.Duration) (platform.ApprovalRequest, error) {
	if !b.store.HasAgent(agentID) || !b.store.HasTask(taskID) {
		return platform.ApprovalRequest{}, platform.ErrNotFound
	}
	if strings.TrimSpace(operation) == "" {
		operation = "execute"
	}
	if len(resources) == 0 {
		return platform.ApprovalRequest{}, errors.New("approval requires at least one target resource")
	}
	for _, resource := range resources {
		decision := b.policy.Evaluate(agentID, tool, resource, operation, true)
		if decision.Effect == "deny" {
			return platform.ApprovalRequest{}, ErrDenied
		}
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	policyVersion := b.policy.Version()
	fp, err := Fingerprint(tool, operation, arguments, resources, policyVersion)
	if err != nil {
		return platform.ApprovalRequest{}, err
	}
	now := time.Now().UTC()
	request := platform.ApprovalRequest{ID: newID(), AgentID: agentID, TaskID: taskID, Tool: tool, Operation: operation, Arguments: arguments, Resources: resources, Risk: risk, Preview: preview, ActionFingerprint: fp, PolicyVersion: policyVersion, Status: "pending", ExpiresAt: now.Add(ttl), CreatedAt: now}
	if err := b.store.PutApprovalWithAudit(ctx, request, platform.AuditEvent{Actor: agentID, TaskID: taskID, AgentID: agentID, Action: "approval.requested", Decision: "approval_required", ApprovalID: request.ID, Result: "paused"}); err != nil {
		return platform.ApprovalRequest{}, err
	}
	return request, nil
}
func (b *ApprovalBroker) Decide(id, action, note string) (platform.ApprovalRequest, error) {
	return b.DecideContext(context.Background(), id, action, note)
}

func (b *ApprovalBroker) DecideContext(ctx context.Context, id, action, note string) (platform.ApprovalRequest, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	request, ok := b.store.GetApproval(id)
	if !ok {
		return platform.ApprovalRequest{}, platform.ErrNotFound
	}
	if request.Status != "pending" {
		return request, ErrReplay
	}
	if time.Now().UTC().After(request.ExpiresAt) {
		request.Status = "expired"
		if err := b.store.PutApprovalWithAudit(ctx, request, platform.AuditEvent{Actor: "system", TaskID: request.TaskID, AgentID: request.AgentID, Action: "approval.expired", Decision: "deny", ApprovalID: id, Result: "expired"}); err != nil {
			return platform.ApprovalRequest{}, err
		}
		return request, ErrExpired
	}
	if action != "approved" && action != "rejected" && action != "changes" {
		return request, fmt.Errorf("invalid approval action %q", action)
	}
	now := time.Now().UTC()
	request.Status = action
	request.DecisionNote = note
	request.DecidedAt = &now
	if err := b.store.PutApprovalWithAudit(ctx, request, platform.AuditEvent{Actor: "owner", TaskID: request.TaskID, AgentID: request.AgentID, Action: "approval." + action, Decision: action, ApprovalID: id, Result: "recorded"}); err != nil {
		return platform.ApprovalRequest{}, err
	}
	return request, nil
}
func (b *ApprovalBroker) validateExecution(request platform.ApprovalRequest, tool, operation string, arguments any, resources []string) error {
	if request.Status != "approved" {
		return ErrDenied
	}
	if request.UsedAt != nil {
		return ErrReplay
	}
	if time.Now().UTC().After(request.ExpiresAt) {
		return ErrExpired
	}
	fp, err := Fingerprint(tool, operation, arguments, resources, request.PolicyVersion)
	if err != nil {
		return err
	}
	if fp != request.ActionFingerprint {
		return ErrReplay
	}
	if request.PolicyVersion != b.policy.Version() {
		return ErrDenied
	}
	if request.AgentID == "" || request.TaskID == "" || !b.store.HasAgent(request.AgentID) || !b.store.HasTask(request.TaskID) {
		return ErrDenied
	}
	for _, resource := range resources {
		decision := b.policy.Evaluate(request.AgentID, tool, resource, operation, false)
		if decision.Effect == "deny" {
			return ErrDenied
		}
	}
	return nil
}
func (b *ApprovalBroker) ValidateExecution(request platform.ApprovalRequest, tool, operation string, arguments any, resources []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	fresh, ok := b.store.GetApproval(request.ID)
	if !ok {
		return platform.ErrNotFound
	}
	return b.validateExecution(fresh, tool, operation, arguments, resources)
}

// ConsumeExecution is the only method that may authorize a side effect. It
// marks the approval consumed while holding the broker lock, preventing two
// concurrent workers from reusing the same approval.
func (b *ApprovalBroker) ConsumeExecution(id, tool, operation string, arguments any, resources []string) error {
	return b.consumeExecution(id, "", "", tool, operation, arguments, resources)
}

// ConsumeExecutionForLease binds approval use to the exact worker lease. This
// prevents a worker from presenting another agent's approved action.
func (b *ApprovalBroker) ConsumeExecutionForLease(id, agentID, taskID, tool, operation string, arguments any, resources []string) error {
	return b.consumeExecution(id, agentID, taskID, tool, operation, arguments, resources)
}

func (b *ApprovalBroker) consumeExecution(id, agentID, taskID, tool, operation string, arguments any, resources []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	request, ok := b.store.GetApproval(id)
	if !ok {
		return platform.ErrNotFound
	}
	if err := b.validateExecution(request, tool, operation, arguments, resources); err != nil {
		return err
	}
	if (agentID != "" && request.AgentID != agentID) || (taskID != "" && request.TaskID != taskID) {
		return ErrDenied
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return b.store.ConsumeApprovalWithAudit(ctx, id, request.ActionFingerprint, now, platform.AuditEvent{Actor: request.AgentID, TaskID: request.TaskID, AgentID: request.AgentID, Action: "approval.consumed", Decision: "allow", ApprovalID: id, Result: "authorized-once"})
}

type MemoryService struct{ store platform.Repository }

func NewMemoryService(store platform.Repository) *MemoryService { return &MemoryService{store: store} }
func (m *MemoryService) Put(record platform.MemoryRecord) (platform.MemoryRecord, error) {
	prepared, err := m.prepare(record)
	if err != nil {
		return platform.MemoryRecord{}, err
	}
	m.store.PutMemory(prepared)
	if reporter, ok := m.store.(interface{ Error() error }); ok {
		if err := reporter.Error(); err != nil {
			return platform.MemoryRecord{}, err
		}
	}
	return prepared, nil
}

func (m *MemoryService) PutAudited(ctx context.Context, record platform.MemoryRecord, event platform.AuditEvent) (platform.MemoryRecord, error) {
	prepared, err := m.prepare(record)
	if err != nil {
		return platform.MemoryRecord{}, err
	}
	if err := m.store.PutMemoryWithAudit(ctx, prepared, event); err != nil {
		return platform.MemoryRecord{}, err
	}
	return prepared, nil
}

func (m *MemoryService) PutTaskOutput(record platform.MemoryRecord) (platform.MemoryRecord, error) {
	return m.PutTaskOutputAudited(context.Background(), record, platform.AuditEvent{})
}

func (m *MemoryService) PutTaskOutputAudited(ctx context.Context, record platform.MemoryRecord, event platform.AuditEvent) (platform.MemoryRecord, error) {
	return m.PutTaskOutputAuditedStatus(ctx, record, event, "awaiting_verification")
}

func (m *MemoryService) PutTaskOutputAuditedStatus(ctx context.Context, record platform.MemoryRecord, event platform.AuditEvent, nextStatus string) (platform.MemoryRecord, error) {
	prepared, err := m.prepare(record)
	if err != nil {
		return platform.MemoryRecord{}, err
	}
	if prepared.Scope != "task-private" || prepared.SourceTask == "" {
		return platform.MemoryRecord{}, errors.New("task output must have task-private scope and a source task")
	}
	if err := m.store.CompleteTaskWithMemoryAndAuditStatus(ctx, prepared.SourceTask, prepared, event, nextStatus); err != nil {
		return platform.MemoryRecord{}, err
	}
	return prepared, nil
}

func (m *MemoryService) CompleteVerifierRetry(ctx context.Context, record platform.MemoryRecord, event platform.AuditEvent) error {
	prepared, err := m.prepare(record)
	if err != nil {
		return err
	}
	if prepared.Scope != "task-private" || prepared.Category != "agent-output" || prepared.SourceTask == "" {
		return errors.New("verifier retry output must be task-private agent output")
	}
	return m.store.CompleteVerifierRetry(ctx, prepared.SourceTask, prepared, event)
}

func (m *MemoryService) prepare(record platform.MemoryRecord) (platform.MemoryRecord, error) {
	if secretLike(record.Content) {
		return platform.MemoryRecord{}, ErrSecret
	}
	if record.Scope == "" {
		record.Scope = "task-private"
	}
	if !validMemoryScope(record.Scope) {
		return platform.MemoryRecord{}, errors.New("invalid memory scope")
	}
	if record.Creator == "" {
		record.Creator = "owner"
	}
	if record.Category == "" {
		record.Category = "episodic"
	}
	if record.Version == 0 {
		record.Version = 1
	}
	if record.Status == "" {
		record.Status = "active"
	}
	now := time.Now().UTC()
	if record.ID == "" {
		record.ID = newID()
		record.CreatedAt = now
	}
	record.UpdatedAt = now
	return record, nil
}
func validMemoryScope(scope string) bool {
	switch scope {
	case "owner-global", "workspace", "project", "parent-global", "agent-private", "task-private":
		return true
	default:
		return false
	}
}
func (m *MemoryService) Delete(id string) error {
	if !m.store.DeleteMemory(id) {
		return platform.ErrNotFound
	}
	return nil
}

func (m *MemoryService) DeleteAudited(ctx context.Context, id string, event platform.AuditEvent) (bool, error) {
	return m.store.DeleteMemoryWithAudit(ctx, id, event)
}
func secretLike(value string) bool {
	lower := strings.ToLower(value)
	markers := []string{"api_key=", "apikey:", "access_token", "password=", "private_key", "secret_key", "begin rsa private key", "recovery code"}
	for _, marker := range markers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

type QuotaManager struct {
	mu       sync.Mutex
	projects map[string]*quotaProject
	backend  *RedisQuotaBackend
}
type quotaProject struct {
	RPM, TPM, RPD int
	requests      []time.Time
	tokens        []usage
	day           string
	usedDaily     int
}
type usage struct {
	at     time.Time
	tokens int
}

func NewQuotaManager() *QuotaManager { return &QuotaManager{projects: make(map[string]*quotaProject)} }
func quotaDayKey(now time.Time) string {
	location, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		location = time.FixedZone("PST", -8*60*60)
	}
	return now.In(location).Format("20060102")
}
func (q *QuotaManager) SetBackend(backend *RedisQuotaBackend) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.backend = backend
}
func (q *QuotaManager) Configure(project string, rpm, tpm, rpd int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.projects[project] = &quotaProject{RPM: rpm, TPM: tpm, RPD: rpd, day: quotaDayKey(time.Now())}
}
func (q *QuotaManager) Allow(project string, estimatedTokens int) bool {
	q.mu.Lock()
	p, ok := q.projects[project]
	backend := q.backend
	if !ok {
		q.mu.Unlock()
		return false
	}
	if backend != nil {
		rpm, tpm, rpd := p.RPM, p.TPM, p.RPD
		q.mu.Unlock()
		return backend.Allow(project, estimatedTokens, rpm, tpm, rpd)
	}
	defer q.mu.Unlock()
	now := time.Now().UTC()
	cutoff := now.Add(-time.Minute)
	kept := p.requests[:0]
	for _, t := range p.requests {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	p.requests = kept
	tokenKept := p.tokens[:0]
	tokenTotal := 0
	for _, u := range p.tokens {
		if u.at.After(cutoff) {
			tokenKept = append(tokenKept, u)
			tokenTotal += u.tokens
		}
	}
	p.tokens = tokenKept
	if p.day != quotaDayKey(now) {
		p.day = quotaDayKey(now)
		p.usedDaily = 0
	}
	if p.RPM > 0 && len(p.requests) >= p.RPM || p.TPM > 0 && tokenTotal+estimatedTokens > p.TPM || p.RPD > 0 && p.usedDaily >= p.RPD {
		return false
	}
	p.requests = append(p.requests, now)
	p.tokens = append(p.tokens, usage{at: now, tokens: estimatedTokens})
	p.usedDaily++
	return true
}
func (q *QuotaManager) Snapshot() map[string]any {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := map[string]any{}
	for id, p := range q.projects {
		if q.backend != nil {
			out[id] = q.backend.Snapshot(id, p.RPM, p.TPM, p.RPD)
			continue
		}
		out[id] = map[string]any{"rpm": p.RPM, "tpm": p.TPM, "rpd": p.RPD, "requests_last_minute": len(p.requests), "requests_today": p.usedDaily}
	}
	return out
}

type SkillRegistry struct{ store platform.Repository }

func NewSkillRegistry(store platform.Repository) *SkillRegistry { return &SkillRegistry{store: store} }
func (r *SkillRegistry) Register(skill platform.Skill) (platform.Skill, error) {
	skill, err := prepareSkill(skill)
	if err != nil {
		return platform.Skill{}, err
	}
	r.store.PutSkill(skill)
	if reporter, ok := r.store.(interface{ Error() error }); ok {
		if err := reporter.Error(); err != nil {
			return platform.Skill{}, err
		}
	}
	return skill, nil
}

func (r *SkillRegistry) RegisterAudited(ctx context.Context, skill platform.Skill, event platform.AuditEvent) (platform.Skill, error) {
	skill, err := prepareSkill(skill)
	if err != nil {
		return platform.Skill{}, err
	}
	if err := r.store.PutSkillWithAudit(ctx, skill, event); err != nil {
		return platform.Skill{}, err
	}
	return skill, nil
}

func prepareSkill(skill platform.Skill) (platform.Skill, error) {
	if skill.SourceURL == "" || skill.CommitSHA == "" || skill.ContentHash == "" {
		return platform.Skill{}, errors.New("skill requires source URL, commit SHA and content hash")
	}
	// The owner-facing registration API records a source for later review; it
	// must never mark a package as installed or scan-passing. Only the trusted
	// parent installer can persist the installed state after validating bytes.
	skill.SecurityStatus = "pending"
	skill.Compatibility = "manual-registration-only"
	if skill.ID == "" {
		skill.ID = newID()
	}
	if skill.CreatedAt.IsZero() {
		skill.CreatedAt = time.Now().UTC()
	}
	return skill, nil
}

func ValidatePublicURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return ErrPrivateURL
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || host == "metadata.google.internal" || strings.HasSuffix(host, ".local") {
		return ErrPrivateURL
	}
	ip := net.ParseIP(host)
	if ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) {
		return ErrPrivateURL
	}
	return nil
}

func newID() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
	return hex.EncodeToString(sum[:8])
}
