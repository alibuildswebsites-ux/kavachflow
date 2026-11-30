package platform

import (
	"slices"
	"time"
)

const MaxActiveDelegatedChildren = 5

type Agent struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Role            string    `json:"role"`
	Status          string    `json:"status"`
	Model           string    `json:"model"`
	Instructions    string    `json:"instructions,omitempty"`
	MaxLLMCalls     int       `json:"max_llm_calls"`
	ProfileVersion  uint64    `json:"profile_version"`
	Tools           []string  `json:"tools"`
	MemoryScopes    []string  `json:"memory_scopes"`
	SkillIDs        []string  `json:"skill_ids,omitempty"`
	ManagedByParent bool      `json:"managed_by_parent,omitempty"`
	PolicyVersion   uint64    `json:"policy_version"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// normalizeAgentProfile copies owner-supplied capabilities and ensures a
// worker has the private scope required to persist its own task result. This
// scope does not grant access to another task's memory.
func normalizeAgentProfile(agent Agent) Agent {
	agent.Tools = append([]string(nil), agent.Tools...)
	agent.MemoryScopes = append([]string(nil), agent.MemoryScopes...)
	agent.SkillIDs = append([]string(nil), agent.SkillIDs...)
	if agent.MaxLLMCalls == 0 {
		agent.MaxLLMCalls = 8
	}
	if agent.ProfileVersion == 0 {
		agent.ProfileVersion = 1
	}
	if agent.Role == "worker" && !slices.Contains(agent.MemoryScopes, "task-private") {
		agent.MemoryScopes = append(agent.MemoryScopes, "task-private")
	}
	return agent
}

func cloneAgentProfile(agent Agent) Agent {
	agent.Tools = append([]string(nil), agent.Tools...)
	agent.MemoryScopes = append([]string(nil), agent.MemoryScopes...)
	agent.SkillIDs = append([]string(nil), agent.SkillIDs...)
	return agent
}

type Task struct {
	ID                     string    `json:"id"`
	Objective              string    `json:"objective"`
	Status                 string    `json:"status"`
	AgentID                string    `json:"agent_id,omitempty"`
	Workspace              string    `json:"workspace,omitempty"`
	Acceptance             []string  `json:"acceptance_criteria,omitempty"`
	Dependencies           []string  `json:"dependencies,omitempty"`
	ParentTaskID           string    `json:"parent_task_id,omitempty"`
	Depth                  int       `json:"delegation_depth,omitempty"`
	WaitingMessageID       string    `json:"-"`
	WaitingForAgentMessage bool      `json:"-"`
	ResumeMessageID        string    `json:"-"`
	ClaimGeneration        int64     `json:"-"`
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// TaskChildReport is the durable, owner-reviewed output of one child task.
// Output is nil when a child has not persisted a report; verification notes are
// present only when the owner rejected that child's result.
type TaskChildReport struct {
	Task             Task          `json:"task"`
	Output           *MemoryRecord `json:"output,omitempty"`
	VerificationNote string        `json:"verification_note,omitempty"`
	FailureReason    string        `json:"failure_reason,omitempty"`
}

// AgentManifest is the signed, per-task capability envelope issued by a
// parent orchestrator. It is restrictive metadata; repository permissions and
// execution leases remain authoritative at tool invocation time.
type AgentManifest struct {
	Version        int       `json:"version"`
	TaskID         string    `json:"task_id"`
	ParentTaskID   string    `json:"parent_task_id"`
	AgentID        string    `json:"agent_id"`
	IssuerAgentID  string    `json:"issuer_agent_id"`
	AllowedTools   []string  `json:"allowed_tools"`
	MemoryScopes   []string  `json:"memory_scopes"`
	Model          string    `json:"model"`
	ProfileVersion uint64    `json:"profile_version"`
	MaxLLMCalls    int       `json:"max_llm_calls"`
	ExpiresAt      time.Time `json:"expires_at"`
	Nonce          string    `json:"nonce"`
}

type SignedAgentManifest struct {
	KeyID     string        `json:"key_id"`
	Manifest  AgentManifest `json:"manifest"`
	Signature []byte        `json:"signature"`
}

// AgentMessage is an append-only, signed message exchanged between agents
// within one parent/child task tree. Content is untrusted even after signature
// verification; the signature proves sender attribution and integrity only.
type AgentMessage struct {
	ID               string    `json:"id"`
	TaskID           string    `json:"task_id"`
	SenderAgentID    string    `json:"sender_agent_id"`
	RecipientAgentID string    `json:"recipient_agent_id"`
	Nonce            string    `json:"nonce"`
	KeyID            string    `json:"key_id"`
	Kind             string    `json:"kind"`
	InReplyTo        string    `json:"in_reply_to,omitempty"`
	Content          string    `json:"content"`
	ContentHash      string    `json:"content_sha256"`
	Signature        []byte    `json:"signature"`
	CreatedAt        time.Time `json:"created_at"`
}

func cloneAgentMessage(message AgentMessage) AgentMessage {
	message.Signature = append([]byte(nil), message.Signature...)
	return message
}

type ApprovalRequest struct {
	ID                string     `json:"id"`
	AgentID           string     `json:"agent_id"`
	TaskID            string     `json:"task_id"`
	Tool              string     `json:"tool"`
	Operation         string     `json:"operation"`
	Arguments         any        `json:"arguments"`
	Resources         []string   `json:"resources"`
	Risk              string     `json:"risk"`
	Preview           string     `json:"preview"`
	ActionFingerprint string     `json:"action_fingerprint"`
	PolicyVersion     uint64     `json:"policy_version"`
	Status            string     `json:"status"`
	DecisionNote      string     `json:"decision_note,omitempty"`
	ExpiresAt         time.Time  `json:"expires_at"`
	CreatedAt         time.Time  `json:"created_at"`
	DecidedAt         *time.Time `json:"decided_at,omitempty"`
	UsedAt            *time.Time `json:"used_at,omitempty"`
}

type MemoryRecord struct {
	ID         string    `json:"id"`
	Scope      string    `json:"scope"`
	Category   string    `json:"category"`
	Content    string    `json:"content"`
	Creator    string    `json:"creator"`
	SourceTask string    `json:"source_task,omitempty"`
	Confidence float64   `json:"confidence"`
	Version    int       `json:"version"`
	Provenance string    `json:"provenance,omitempty"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Skill struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	SourceURL      string    `json:"source_url"`
	CommitSHA      string    `json:"commit_sha"`
	Version        string    `json:"version"`
	ContentHash    string    `json:"content_hash"`
	SecurityStatus string    `json:"security_status"`
	Compatibility  string    `json:"compatibility"`
	CreatedAt      time.Time `json:"created_at"`
}

type AuditEvent struct {
	ID         string    `json:"id"`
	Actor      string    `json:"actor"`
	TaskID     string    `json:"task_id,omitempty"`
	AgentID    string    `json:"agent_id,omitempty"`
	Action     string    `json:"action"`
	Resource   string    `json:"resource,omitempty"`
	Decision   string    `json:"decision"`
	ApprovalID string    `json:"approval_id,omitempty"`
	Result     string    `json:"result"`
	CreatedAt  time.Time `json:"created_at"`
}

type ToolPermission struct {
	AgentID   string `json:"agent_id"`
	Tool      string `json:"tool"`
	Resource  string `json:"resource"`
	Operation string `json:"operation"`
	Effect    string `json:"effect"`
	Approval  bool   `json:"approval_required"`
}

type Capability struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Available bool   `json:"available"`
	Message   string `json:"message,omitempty"`
}
