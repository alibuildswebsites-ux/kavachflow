package platform

import (
	"context"
	"time"

	"github.com/kavachflow/kavachflow/internal/evidence"
)

// Repository is the persistence boundary for the control plane. The local
// Store implements it for development; PostgresStore is the production
// implementation selected when DATABASE_URL is configured.
type Repository interface {
	Agents() []Agent
	CreateAgent(Agent) Agent
	CreateAgentWithAudit(context.Context, Agent, AuditEvent) (Agent, error)
	HasAgent(string) bool
	Tasks() []Task
	CreateTask(Task) Task
	CreateTaskWithOutbox(context.Context, Task) (Task, error)
	PendingOutbox(context.Context, int) ([]OutboxEvent, error)
	MarkOutboxPublished(context.Context, string, string) error
	HasTask(string) bool
	GetTask(string) (Task, bool)
	TaskDependenciesSatisfied(context.Context, string) (bool, error)
	ClaimTask(string, time.Time) bool
	VerifyTaskWithAudit(context.Context, string, string, string, AuditEvent) error
	UpdateTaskStatus(string, string) bool
	RequeueRunningTask(string) bool
	CompleteTaskWithMemory(string, MemoryRecord) error
	CompleteTaskWithMemoryAndAudit(context.Context, string, MemoryRecord, AuditEvent) error
	Approvals() []ApprovalRequest
	GetApproval(string) (ApprovalRequest, bool)
	PutApproval(ApprovalRequest)
	PutApprovalWithAudit(context.Context, ApprovalRequest, AuditEvent) error
	ConsumeApprovalWithAudit(context.Context, string, string, time.Time, AuditEvent) error
	Memory() []MemoryRecord
	PutMemory(MemoryRecord)
	PutMemoryWithAudit(context.Context, MemoryRecord, AuditEvent) error
	DeleteMemory(string) bool
	DeleteMemoryWithAudit(context.Context, string, AuditEvent) (bool, error)
	Skills() []Skill
	PutSkill(Skill)
	PutSkillWithAudit(context.Context, Skill, AuditEvent) error
	Permissions() []ToolPermission
	SetPermission(ToolPermission)
	SetPermissionWithAudit(context.Context, ToolPermission, AuditEvent) error
	GlobalPolicyState(context.Context) (bool, uint64, error)
	SetGlobalPolicyStateWithAudit(context.Context, bool, AuditEvent) (uint64, error)
	AgentRevocationState(context.Context, string) (bool, error)
	SetAgentRevocationStateWithAudit(context.Context, string, bool, AuditEvent) error
	AuditEvents() []AuditEvent
	AppendAudit(AuditEvent)
	AppendAuditContext(context.Context, AuditEvent) error
	AppendAuditOnceContext(context.Context, AuditEvent) error
	DeleteEvidenceSourceWithAudit(context.Context, string, AuditEvent) (bool, error)
	PutEvidenceSourceWithAudit(context.Context, evidence.Source, evidence.AuditEvent) error
	SearchMemory(string, ...string) []MemoryRecord
	evidence.SourceRepository
}

// OutboxEvent is committed with its task and may be published repeatedly until
// MarkOutboxPublished succeeds. Consumers must therefore be idempotent.
type OutboxEvent struct {
	ID        string
	Type      string
	TaskID    string
	Payload   map[string]any
	CreatedAt time.Time
}
