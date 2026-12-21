package platform

import (
	"context"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
)

// Repository is the persistence boundary for the control plane. The local
// Store implements it for development; PostgresStore is the production
// implementation selected when DATABASE_URL is configured.
type Repository interface {
	Agents() []Agent
	CreateAgent(Agent) Agent
	CreateAgentWithAudit(context.Context, Agent, AuditEvent) (Agent, error)
	GetAgent(string) (Agent, bool)
	HasAgent(string) bool
	SetAgentStatusWithAudit(context.Context, string, string, AuditEvent) error
	UpdateAgentProfileWithAudit(context.Context, string, uint64, string, string, int, AuditEvent) (Agent, error)
	Tasks() []Task
	TaskTree(context.Context, string, int) ([]Task, error)
	CreateTask(Task) Task
	CreateTaskWithOutbox(context.Context, Task) (Task, error)
	CreateDelegatedTaskWithOutbox(context.Context, Task, SignedAgentManifest, AuditEvent) (Task, error)
	GetAgentManifest(context.Context, string) (SignedAgentManifest, bool, error)
	CreateAgentMessageWithAudit(context.Context, AgentMessage, AuditEvent) error
	GetAgentMessage(context.Context, string) (AgentMessage, bool, error)
	ListAgentMessagesForAgent(context.Context, string, string, int) ([]AgentMessage, error)
	ListAgentMessagesForTaskTree(context.Context, string, int) ([]AgentMessage, error)
	WaitForAgentReply(context.Context, string, string, string, AuditEvent) (AgentMessage, bool, error)
	WaitForAgentMessage(context.Context, string, string, AuditEvent) (AgentMessage, bool, error)
	CreateFileClaimWithAudit(context.Context, FileClaim, AuditEvent) (FileClaim, error)
	ReleaseFileClaimWithAudit(context.Context, string, string, AuditEvent) error
	FileClaimsForTaskTree(context.Context, string) ([]FileClaim, error)
	CreateMergeProposalWithAudit(context.Context, MergeProposal, AuditEvent) (MergeProposal, error)
	ReviewMergeProposalWithAudit(context.Context, string, string, string, AuditEvent) error
	MergeProposalsForTaskTree(context.Context, string) ([]MergeProposal, error)
	ListMergeProposals(context.Context, time.Time, string, int) ([]MergeProposal, error)
	GetMergeProposal(context.Context, string) (MergeProposal, bool, error)
	RegisterSandboxArtifactsWithAudit(context.Context, []SandboxArtifact, AuditEvent) error
	ListSandboxArtifacts(context.Context, time.Time, string, int) ([]SandboxArtifact, error)
	GetSandboxArtifact(context.Context, string) (SandboxArtifact, bool, error)
	ListExpiredSandboxArtifacts(context.Context, time.Time, int) ([]SandboxArtifact, error)
	BeginSandboxArtifactDeletionWithAudit(context.Context, string, AuditEvent) (SandboxArtifactDeletion, error)
	CompleteSandboxArtifactDeletionWithAudit(context.Context, string, AuditEvent) error
	BeginOrphanArtifactDeletionWithAudit(context.Context, string, int64, AuditEvent) (OrphanArtifactDeletion, bool, error)
	ListPendingOrphanArtifactDeletions(context.Context, int) ([]OrphanArtifactDeletion, error)
	CompleteOrphanArtifactDeletionWithAudit(context.Context, string, AuditEvent) error
	CreateTaskWorktreeWithAudit(context.Context, TaskWorktree, AuditEvent) error
	GetTaskWorktree(context.Context, string) (TaskWorktree, bool, error)
	MarkTaskWorktreeRemovedWithAudit(context.Context, string, string, AuditEvent) error
	MarkMergeProposalAppliedWithAudit(context.Context, string, AuditEvent) error
	ChildTasks(context.Context, string) ([]Task, error)
	ChildReports(context.Context, string) ([]TaskChildReport, error)
	GetTaskOutput(context.Context, string) (MemoryRecord, bool, error)
	QueueVerifierRetry(context.Context, string, AuditEvent) error
	ClaimVerifierRetry(context.Context, string, time.Time) bool
	CompleteVerifierRetry(context.Context, string, MemoryRecord, AuditEvent) error
	AbortVerifierRetry(context.Context, string, AuditEvent) error
	PendingOutbox(context.Context, int) ([]OutboxEvent, error)
	MarkOutboxPublished(context.Context, string, string) error
	HasTask(string) bool
	GetTask(string) (Task, bool)
	TaskDependenciesSatisfied(context.Context, string) (bool, error)
	MarkTaskFailedWithAudit(context.Context, string, string, AuditEvent) error
	ClaimTask(string, time.Time) bool
	VerifyTaskWithAudit(context.Context, string, string, string, AuditEvent) error
	UpdateTaskStatus(string, string) bool
	RequeueRunningTask(string) bool
	CompleteTaskWithMemory(string, MemoryRecord) error
	CompleteTaskWithMemoryAndAudit(context.Context, string, MemoryRecord, AuditEvent) error
	CompleteTaskWithMemoryAndAuditStatus(context.Context, string, MemoryRecord, AuditEvent, string) error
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
	AuditEventsForTaskTree(context.Context, string, int) ([]AuditEvent, error)
	TaskOutputsForTaskTree(context.Context, string, int) ([]MemoryRecord, error)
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
