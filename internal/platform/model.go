package platform

import "time"

type Agent struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Role          string    `json:"role"`
	Status        string    `json:"status"`
	Model         string    `json:"model"`
	Tools         []string  `json:"tools"`
	MemoryScopes  []string  `json:"memory_scopes"`
	PolicyVersion uint64    `json:"policy_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Task struct {
	ID           string    `json:"id"`
	Objective    string    `json:"objective"`
	Status       string    `json:"status"`
	AgentID      string    `json:"agent_id,omitempty"`
	Workspace    string    `json:"workspace,omitempty"`
	Acceptance   []string  `json:"acceptance_criteria,omitempty"`
	Dependencies []string  `json:"dependencies,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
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
