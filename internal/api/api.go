package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/alibuildswebsites-ux/kavachflow/internal/auth"
	"github.com/alibuildswebsites-ux/kavachflow/internal/controlplane"
	"github.com/alibuildswebsites-ux/kavachflow/internal/credentials"
	"github.com/alibuildswebsites-ux/kavachflow/internal/evidence"
	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/alibuildswebsites-ux/kavachflow/internal/sandbox"
	"github.com/alibuildswebsites-ux/kavachflow/internal/webintel"
)

type Server struct {
	Store               platform.Repository
	Policy              *controlplane.PolicyEngine
	Approvals           *controlplane.ApprovalBroker
	Memory              *controlplane.MemoryService
	Quota               *controlplane.QuotaManager
	Skills              *controlplane.SkillRegistry
	Credentials         *credentials.Manager
	Gateway             *controlplane.ExecutionGateway
	Sessions            *auth.SessionManager
	OwnerUsername       string
	OwnerPasswordHash   string
	SecureCookies       bool
	LoginLimiter        *RateLimiter
	Evidence            *evidence.Registry
	ProjectMerger       *sandbox.ProjectMerger
	OwnerToken          string
	PublicOrigin        string
	Environment         string
	AllowedWorkerModels []string
	ReadinessCheck      func(context.Context) error
}

func nonNilSlice[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

type repositoryError interface{ Error() error }

func (s *Server) persistenceError() error {
	if reporter, ok := s.Store.(repositoryError); ok {
		return reporter.Error()
	}
	return nil
}

func NewServer(store platform.Repository, policy *controlplane.PolicyEngine, approvals *controlplane.ApprovalBroker, memory *controlplane.MemoryService, quota *controlplane.QuotaManager, skills *controlplane.SkillRegistry) *Server {
	environment := os.Getenv("KAVACHFLOW_ENV")
	if environment == "" {
		environment = "development"
	}
	primaryModel := strings.TrimSpace(os.Getenv("KAVACHFLOW_AGENT_MODEL"))
	if primaryModel == "" {
		primaryModel = "gemini-3.5-flash-lite"
	}
	allowedModels := []string{primaryModel}
	for _, model := range splitCSV(os.Getenv("KAVACHFLOW_ALLOWED_WORKER_MODELS")) {
		if !slices.Contains(allowedModels, model) {
			allowedModels = append(allowedModels, model)
		}
	}
	server := &Server{
		Store: store, Policy: policy, Approvals: approvals, Memory: memory, Quota: quota, Skills: skills,
		OwnerToken: os.Getenv("KAVACHFLOW_OWNER_TOKEN"), OwnerUsername: strings.TrimSpace(os.Getenv("KAVACHFLOW_OWNER_USERNAME")),
		OwnerPasswordHash: strings.TrimSpace(os.Getenv("KAVACHFLOW_OWNER_PASSWORD_HASH")), SecureCookies: environment == "production" || os.Getenv("KAVACHFLOW_SECURE_COOKIES") == "true",
		Environment: environment, AllowedWorkerModels: allowedModels, LoginLimiter: NewRateLimiter(5, 15*time.Minute),
	}
	if environment != "production" {
		server.Sessions, _ = auth.NewSessionManager(auth.NewMemorySessionStore())
	}
	return server
}

func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (s *Server) SetGateway(gateway *controlplane.ExecutionGateway)   { s.Gateway = gateway }
func (s *Server) SetEvidence(registry *evidence.Registry)             { s.Evidence = registry }
func (s *Server) SetProjectMerger(merger *sandbox.ProjectMerger)      { s.ProjectMerger = merger }
func (s *Server) SetCredentials(manager *credentials.Manager)         { s.Credentials = manager }
func (s *Server) SetReadinessCheck(check func(context.Context) error) { s.ReadinessCheck = check }
func (s *Server) SetSessionStore(store auth.SessionStore) error {
	manager, err := auth.NewSessionManager(store)
	if err != nil {
		return err
	}
	s.Sessions = manager
	return nil
}

func (s *Server) Handler(service *webintel.Service, health []webintel.HealthProvider) http.Handler {
	mux := http.NewServeMux()
	webintel.RegisterRoutes(mux, service, health)
	mux.HandleFunc("POST /api/session/login", s.sessionLogin)
	mux.HandleFunc("GET /api/session", s.sessionStatus)
	mux.HandleFunc("POST /api/session/logout", s.sessionLogout)
	mux.HandleFunc("GET /api/config", s.publicConfig)
	mux.HandleFunc("GET /api/overview", s.overview)
	mux.HandleFunc("GET /api/agents", s.agents)
	mux.HandleFunc("POST /api/agents", s.requireOwner(s.createAgent))
	mux.HandleFunc("POST /api/agents/{id}/status", s.requireOwner(s.setAgentStatus))
	mux.HandleFunc("PUT /api/agents/{id}/profile", s.requireOwner(s.updateAgentProfile))
	mux.HandleFunc("GET /api/tasks", s.tasks)
	mux.HandleFunc("POST /api/tasks", s.requireOwner(s.createTask))
	mux.HandleFunc("POST /api/tasks/{id}/verification", s.requireOwner(s.verifyTask))
	mux.HandleFunc("POST /api/tasks/{id}/verification/retry", s.requireOwner(s.retryTaskVerification))
	mux.HandleFunc("GET /api/tasks/{id}/children", s.requireOwner(s.childReports))
	mux.HandleFunc("GET /api/tasks/{id}/conversation", s.requireOwner(s.taskConversation))
	mux.HandleFunc("GET /api/tasks/{id}/output", s.requireOwner(s.taskOutput))
	mux.HandleFunc("GET /api/tasks/{id}/file-claims", s.fileClaims)
	mux.HandleFunc("GET /api/tasks/{id}/merge-proposals", s.mergeProposals)
	mux.HandleFunc("GET /api/artifacts", s.artifactInventory)
	mux.HandleFunc("GET /api/sandbox-artifacts", s.sandboxArtifactInventory)
	mux.HandleFunc("GET /api/sandbox-artifacts/{id}/content", s.requireOwner(s.downloadSandboxArtifact))
	mux.HandleFunc("DELETE /api/sandbox-artifacts/{id}", s.requireOwner(s.deleteSandboxArtifact))
	mux.HandleFunc("POST /api/file-claims/{id}/release", s.requireOwner(s.ownerReleaseFileClaim))
	mux.HandleFunc("POST /api/merge-proposals/{id}/review", s.requireOwner(s.reviewMergeProposal))
	mux.HandleFunc("GET /api/merge-proposals/{id}/artifact", s.requireOwner(s.downloadMergeArtifact))
	mux.HandleFunc("GET /api/merge-proposals/{id}/preview", s.requireOwner(s.previewMergeArtifact))
	mux.HandleFunc("POST /api/merge-proposals/{id}/apply", s.requireOwner(s.applyMergeProposal))
	mux.HandleFunc("GET /api/approvals", s.approvals)
	mux.HandleFunc("POST /api/approvals", s.requireOwner(s.createApproval))
	mux.HandleFunc("POST /api/approvals/{id}/decision", s.requireOwner(s.decideApproval))
	mux.HandleFunc("GET /api/memory", s.memory)
	mux.HandleFunc("GET /api/memory/export", s.memoryExport)
	mux.HandleFunc("POST /api/memory", s.requireOwner(s.createMemory))
	mux.HandleFunc("DELETE /api/memory/{id}", s.requireOwner(s.deleteMemory))
	mux.HandleFunc("GET /api/skills", s.skills)
	mux.HandleFunc("POST /api/skills", s.requireOwner(s.createSkill))
	mux.HandleFunc("GET /api/permissions", s.permissions)
	mux.HandleFunc("POST /api/permissions", s.requireOwner(s.setPermission))
	mux.HandleFunc("GET /api/audit", s.audit)
	mux.HandleFunc("GET /api/quota", s.quota)
	mux.HandleFunc("GET /api/keys", s.requireOwner(s.keys))
	mux.HandleFunc("POST /api/keys", s.requireOwner(s.addKey))
	mux.HandleFunc("DELETE /api/keys/{id}", s.requireOwner(s.deleteKey))
	mux.HandleFunc("POST /api/control/kill-switch", s.requireOwner(s.killSwitch))
	mux.HandleFunc("POST /api/control/agents/{id}/revoke", s.requireOwner(s.revokeAgent))
	mux.HandleFunc("POST /api/control/agents/{id}/restore", s.requireOwner(s.restoreAgent))
	mux.HandleFunc("GET /api/web/evidence", s.evidenceList)
	mux.HandleFunc("POST /api/web/evidence", s.requireOwner(s.evidenceAdd))
	mux.HandleFunc("DELETE /api/web/evidence/{id}", s.requireOwner(s.evidenceDelete))
	mux.HandleFunc("POST /api/web/evidence/{id}/verify", s.requireOwner(s.evidenceVerify))
	secured := s.withAPIAuth(mux)
	return withHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			write(w, http.StatusOK, map[string]string{"status": "alive"})
			return
		}
		if r.URL.Path == "/readyz" {
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if s.ReadinessCheck != nil {
				if err := s.ReadinessCheck(r.Context()); err != nil {
					write(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
					return
				}
			}
			write(w, http.StatusOK, map[string]string{"status": "ready"})
			return
		}
		secured.ServeHTTP(w, r)
	}))
}

func (s *Server) publicConfig(w http.ResponseWriter, _ *http.Request) {
	models := nonNilSlice(append([]string(nil), s.AllowedWorkerModels...))
	defaultModel := ""
	if len(models) > 0 {
		defaultModel = models[0]
	}
	write(w, http.StatusOK, map[string]any{
		"default_worker_model":  defaultModel,
		"allowed_worker_models": models,
	})
}

func (s *Server) overview(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, map[string]any{"agents": nonNilSlice(s.Store.Agents()), "tasks": nonNilSlice(s.Store.Tasks()), "approvals": nonNilSlice(s.Store.Approvals()), "capabilities": []string{"web-search", "url-extraction", "audit", "approvals", "scoped-memory", "quota-ledger"}, "global_kill_switch": s.Policy.GlobalKill()})
}

func (s *Server) evidenceList(w http.ResponseWriter, r *http.Request) {
	if s.Evidence == nil {
		write(w, http.StatusServiceUnavailable, map[string]string{"error": "evidence registry is not configured"})
		return
	}
	limit, offset := 50, 0
	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 100 {
			writeErr(w, http.StatusBadRequest, errors.New("limit must be between 1 and 100"))
			return
		}
		limit = parsed
	}
	if value := r.URL.Query().Get("offset"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 0 || parsed > 100000 {
			writeErr(w, http.StatusBadRequest, errors.New("offset must be between 0 and 100000"))
			return
		}
		offset = parsed
	}
	sources, err := s.Evidence.ListContext(r.Context(), limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	write(w, http.StatusOK, sources)
}

func (s *Server) evidenceAdd(w http.ResponseWriter, r *http.Request) {
	if s.Evidence == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("evidence registry is not configured"))
		return
	}
	var input evidence.Source
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	source, err := s.Evidence.AddAuditedContext(r.Context(), input, evidence.AuditEvent{
		Actor: "owner", Action: "evidence.added", Decision: "allow", Result: "stored",
	})
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, evidence.ErrInvalidSource) {
			status = http.StatusBadRequest
		}
		writeErr(w, status, err)
		return
	}
	write(w, http.StatusCreated, source)
}

func (s *Server) evidenceDelete(w http.ResponseWriter, r *http.Request) {
	if s.Evidence == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("evidence registry is not configured"))
		return
	}
	id := r.PathValue("id")
	deleted, err := s.Store.DeleteEvidenceSourceWithAudit(r.Context(), id, platform.AuditEvent{
		Actor: "owner", Action: "evidence.deleted", Decision: "allow", Resource: id, Result: "deleted",
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !deleted {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type verifyInput struct {
	Claim string `json:"claim"`
}

func (s *Server) evidenceVerify(w http.ResponseWriter, r *http.Request) {
	if s.Evidence == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("evidence registry is not configured"))
		return
	}
	var input verifyInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	supported, err := s.Evidence.VerifyClaimContext(r.Context(), r.PathValue("id"), input.Claim)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	write(w, http.StatusOK, map[string]any{"source_id": r.PathValue("id"), "claim": input.Claim, "supported": supported})
}
func (s *Server) agents(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, nonNilSlice(s.Store.Agents()))
}
func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	var input platform.Agent
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if input.ID != "" || input.Status != "" || input.ManagedByParent {
		writeErr(w, http.StatusBadRequest, errors.New("agent ID, status and managed lifecycle are server-controlled"))
		return
	}
	if input.Role != "worker" {
		writeErr(w, http.StatusBadRequest, errors.New("owner-created agents must use role worker"))
		return
	}
	if input.MaxLLMCalls < 0 || input.MaxLLMCalls > 20 || len(input.Instructions) > 4000 {
		writeErr(w, http.StatusBadRequest, errors.New("worker max_llm_calls must be 0–20 and instructions at most 4000 bytes"))
		return
	}
	if input.Model != "" && !slices.Contains(s.AllowedWorkerModels, input.Model) {
		writeErr(w, http.StatusBadRequest, errors.New("worker model is not in the deployment allowlist"))
		return
	}
	if len(input.SkillIDs) > 12 {
		writeErr(w, http.StatusBadRequest, errors.New("worker profile may reference at most 12 installed skills"))
		return
	}
	seenSkills := make(map[string]struct{}, len(input.SkillIDs))
	installedSkills := make(map[string]platform.Skill, len(s.Store.Skills()))
	for _, item := range s.Store.Skills() {
		installedSkills[item.ID] = item
	}
	for _, skillID := range input.SkillIDs {
		if _, duplicate := seenSkills[skillID]; duplicate {
			writeErr(w, http.StatusBadRequest, errors.New("worker profile contains a duplicate skill ID"))
			return
		}
		seenSkills[skillID] = struct{}{}
		item, exists := installedSkills[skillID]
		if !exists || item.SecurityStatus != "passed" || !strings.HasPrefix(item.Compatibility, "installed:") {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("skill %q is not installed and security-approved", skillID))
			return
		}
	}
	agent, err := s.Store.CreateAgentWithAudit(r.Context(), input, platform.AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow", Result: "paused"})
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent agent and audit write failed"))
		return
	}
	write(w, http.StatusCreated, agent)
}

type agentProfileInput struct {
	ExpectedVersion uint64 `json:"expected_profile_version"`
	Model           string `json:"model"`
	Instructions    string `json:"instructions"`
	MaxLLMCalls     int    `json:"max_llm_calls"`
}

func (s *Server) updateAgentProfile(w http.ResponseWriter, r *http.Request) {
	var input agentProfileInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !slices.Contains(s.AllowedWorkerModels, strings.TrimSpace(input.Model)) {
		writeErr(w, http.StatusBadRequest, errors.New("worker model is not in the deployment allowlist"))
		return
	}
	agent, err := s.Store.UpdateAgentProfileWithAudit(r.Context(), r.PathValue("id"), input.ExpectedVersion, input.Model, input.Instructions, input.MaxLLMCalls, platform.AuditEvent{Actor: "owner", AgentID: r.PathValue("id")})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, platform.ErrConflict) {
			status = http.StatusConflict
		} else if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	if err := s.persistenceError(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent agent profile update failed"))
		return
	}
	write(w, http.StatusOK, agent)
}

type agentStatusInput struct {
	Status string `json:"status"`
}

func (s *Server) setAgentStatus(w http.ResponseWriter, r *http.Request) {
	var input agentStatusInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if input.Status != "active" && input.Status != "paused" {
		writeErr(w, http.StatusBadRequest, errors.New("agent status must be active or paused"))
		return
	}
	event := platform.AuditEvent{Actor: "owner", AgentID: r.PathValue("id")}
	if input.Status == "active" {
		event.Action = "agent.activated"
	} else {
		event.Action = "agent.paused"
	}
	if err := s.Store.SetAgentStatusWithAudit(r.Context(), r.PathValue("id"), input.Status, event); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, platform.ErrConflict) {
			status = http.StatusConflict
		} else if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	if err := s.persistenceError(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent agent status update failed"))
		return
	}
	write(w, http.StatusOK, map[string]string{"agent_id": r.PathValue("id"), "status": input.Status})
}

func (s *Server) tasks(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, nonNilSlice(s.Store.Tasks()))
}
func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var input platform.Task
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if input.ID != "" || input.Status != "" || input.ParentTaskID != "" || input.Depth != 0 {
		writeErr(w, http.StatusBadRequest, errors.New("task ID, status and delegation fields are server-controlled"))
		return
	}
	if input.AgentID != "" {
		agent, exists := s.Store.GetAgent(input.AgentID)
		if !exists {
			writeErr(w, http.StatusBadRequest, platform.ErrNotFound)
			return
		}
		if agent.Role == "worker" && agent.Status != "active" {
			writeErr(w, http.StatusConflict, errors.New("assigned worker must be activated by the owner first"))
			return
		}
	}
	for _, dependency := range input.Dependencies {
		if !s.Store.HasTask(dependency) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("dependency task %q not found", dependency))
			return
		}
	}
	task, err := s.Store.CreateTaskWithOutbox(r.Context(), input)
	if err != nil || s.persistenceError() != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent task and dispatch intent write failed"))
		return
	}
	write(w, http.StatusCreated, task)
}

type taskVerificationInput struct {
	Decision string `json:"decision"`
	Note     string `json:"note,omitempty"`
}

func (s *Server) verifyTask(w http.ResponseWriter, r *http.Request) {
	var input taskVerificationInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(input.Note) > 1000 {
		writeErr(w, http.StatusBadRequest, errors.New("verification note must be at most 1000 bytes"))
		return
	}
	if input.Decision != "accept" && input.Decision != "reject" {
		writeErr(w, http.StatusBadRequest, errors.New("verification decision must be accept or reject"))
		return
	}
	event := platform.AuditEvent{Actor: "owner", TaskID: r.PathValue("id"), Action: "task.verified", Decision: input.Decision, Result: input.Note}
	if err := s.Store.VerifyTaskWithAudit(r.Context(), r.PathValue("id"), input.Decision, input.Note, event); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, platform.ErrConflict) {
			status = http.StatusConflict
		} else if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	if err := s.persistenceError(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent task verification failed"))
		return
	}
	status := "completed"
	if input.Decision == "reject" {
		status = "rejected"
	}
	write(w, http.StatusOK, map[string]string{"task_id": r.PathValue("id"), "status": status})
}

func (s *Server) retryTaskVerification(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	if err := s.Store.QueueVerifierRetry(r.Context(), taskID, platform.AuditEvent{Actor: "owner", TaskID: taskID}); err != nil {
		status := http.StatusConflict
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		} else if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	if err := s.persistenceError(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("verifier retry could not be persisted"))
		return
	}
	write(w, http.StatusAccepted, map[string]string{"task_id": taskID, "status": "verifier_queued"})
}

func (s *Server) childReports(w http.ResponseWriter, r *http.Request) {
	reports, err := s.Store.ChildReports(r.Context(), r.PathValue("id"))
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, err)
		return
	}
	write(w, http.StatusOK, reports)
}

type taskConversationMessage struct {
	ID               string    `json:"id"`
	TaskID           string    `json:"task_id"`
	SenderAgentID    string    `json:"sender_agent_id"`
	RecipientAgentID string    `json:"recipient_agent_id"`
	Kind             string    `json:"kind"`
	InReplyTo        string    `json:"in_reply_to,omitempty"`
	Content          string    `json:"content"`
	ContentHash      string    `json:"content_sha256"`
	CreatedAt        time.Time `json:"created_at"`
}

type taskConversationOutput struct {
	TaskID    string    `json:"task_id"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type taskConversationResponse struct {
	RootTask        platform.Task              `json:"root_task"`
	Tasks           []platform.Task            `json:"tasks"`
	Messages        []taskConversationMessage  `json:"messages"`
	Events          []platform.AuditEvent      `json:"events"`
	Outputs         []taskConversationOutput   `json:"outputs"`
	Approvals       []platform.ApprovalRequest `json:"approvals"`
	Proposals       []platform.MergeProposal   `json:"proposals"`
	Claims          []platform.FileClaim       `json:"file_claims"`
	Truncated       bool                       `json:"messages_truncated"`
	TasksTruncated  bool                       `json:"tasks_truncated"`
	EventsTruncated bool                       `json:"events_truncated"`
}

// taskConversation exposes the owner's complete view of one root task's
// delegation tree. Agent inbox endpoints remain recipient-scoped; this
// owner-only endpoint is intentionally broader so the UI can display every
// sender/recipient exchange in the same conversation.
func (s *Server) taskConversation(w http.ResponseWriter, r *http.Request) {
	rootID := strings.TrimSpace(r.PathValue("id"))
	root, found := s.Store.GetTask(rootID)
	if !found {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	if root.ParentTaskID != "" {
		writeErr(w, http.StatusBadRequest, errors.New("conversation must be opened from a root task"))
		return
	}

	const taskLimit = 1001
	const messageLimit = 5001
	const eventLimit = 5001
	treeTasks, err := s.Store.TaskTree(r.Context(), rootID, taskLimit)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, errors.New("task conversation tree could not be loaded"))
		return
	}
	if len(treeTasks) == 0 || treeTasks[0].ID != rootID {
		writeErr(w, http.StatusServiceUnavailable, errors.New("task conversation tree is incomplete"))
		return
	}
	tasksTruncated := len(treeTasks) >= taskLimit
	if tasksTruncated {
		treeTasks = treeTasks[:taskLimit-1]
	}
	included := make(map[string]struct{}, len(treeTasks))
	for _, task := range treeTasks {
		included[task.ID] = struct{}{}
	}

	storedMessages, err := s.Store.ListAgentMessagesForTaskTree(r.Context(), rootID, messageLimit)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, errors.New("task conversation messages could not be loaded"))
		return
	}
	messagesTruncated := len(storedMessages) >= messageLimit
	if messagesTruncated {
		storedMessages = storedMessages[len(storedMessages)-(messageLimit-1):]
	}
	messages := make([]taskConversationMessage, 0, len(storedMessages))
	for _, message := range storedMessages {
		messages = append(messages, taskConversationMessage{
			ID: message.ID, TaskID: message.TaskID, SenderAgentID: message.SenderAgentID,
			RecipientAgentID: message.RecipientAgentID, Kind: message.Kind, InReplyTo: message.InReplyTo,
			Content: message.Content, ContentHash: message.ContentHash, CreatedAt: message.CreatedAt,
		})
	}

	storedEvents, err := s.Store.AuditEventsForTaskTree(r.Context(), rootID, eventLimit)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, errors.New("task conversation activity could not be loaded"))
		return
	}
	eventsTruncated := len(storedEvents) >= eventLimit
	if eventsTruncated {
		storedEvents = storedEvents[len(storedEvents)-(eventLimit-1):]
	}
	events := make([]platform.AuditEvent, 0, len(storedEvents))
	events = append(events, storedEvents...)

	storedOutputs, err := s.Store.TaskOutputsForTaskTree(r.Context(), rootID, taskLimit)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, errors.New("task conversation outputs could not be loaded"))
		return
	}
	outputs := make([]taskConversationOutput, 0, len(storedOutputs))
	for _, output := range storedOutputs {
		if _, belongs := included[output.SourceTask]; !belongs {
			continue
		}
		outputs = append(outputs, taskConversationOutput{TaskID: output.SourceTask, Content: output.Content, CreatedAt: output.CreatedAt, UpdatedAt: output.UpdatedAt})
	}

	approvals := make([]platform.ApprovalRequest, 0)
	for _, approval := range s.Store.Approvals() {
		if _, belongs := included[approval.TaskID]; belongs {
			approvals = append(approvals, approval)
		}
	}
	proposals, err := s.Store.MergeProposalsForTaskTree(r.Context(), rootID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("task conversation proposals could not be loaded"))
		return
	}
	claims, err := s.Store.FileClaimsForTaskTree(r.Context(), rootID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("task conversation file claims could not be loaded"))
		return
	}
	if err := s.persistenceError(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("task conversation could not be loaded from persistent storage"))
		return
	}
	write(w, http.StatusOK, taskConversationResponse{
		RootTask: root, Tasks: treeTasks, Messages: messages, Events: events, Outputs: outputs,
		Approvals: approvals, Proposals: proposals, Claims: claims, Truncated: messagesTruncated,
		TasksTruncated: tasksTruncated, EventsTruncated: eventsTruncated,
	})
}

func (s *Server) taskOutput(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	latest, found, err := s.Store.GetTaskOutput(r.Context(), taskID)
	if errors.Is(err, platform.ErrNotFound) {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("task output lookup failed"))
		return
	}
	if err := s.persistenceError(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent task output lookup failed"))
		return
	}
	if !found {
		write(w, http.StatusOK, nil)
		return
	}
	write(w, http.StatusOK, latest)
}

func (s *Server) fileClaims(w http.ResponseWriter, r *http.Request) {
	claims, err := s.Store.FileClaimsForTaskTree(r.Context(), r.PathValue("id"))
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, err)
		return
	}
	write(w, http.StatusOK, claims)
}

func (s *Server) ownerReleaseFileClaim(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.ReleaseFileClaimWithAudit(r.Context(), r.PathValue("id"), "", platform.AuditEvent{Actor: "owner", Action: "workspace.file_claim_released", Decision: "allow"}); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, platform.ErrConflict) {
			status = http.StatusConflict
		} else if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	write(w, http.StatusOK, map[string]string{"claim_id": r.PathValue("id"), "status": "released"})
}

func (s *Server) mergeProposals(w http.ResponseWriter, r *http.Request) {
	proposals, err := s.Store.MergeProposalsForTaskTree(r.Context(), r.PathValue("id"))
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, err)
		return
	}
	write(w, http.StatusOK, proposals)
}

type artifactInventoryCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        string    `json:"id"`
}

type artifactInventoryPage struct {
	Items      []platform.MergeProposal `json:"items"`
	NextCursor string                   `json:"next_cursor,omitempty"`
}

func (s *Server) artifactInventory(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			writeErr(w, http.StatusBadRequest, errors.New("artifact inventory limit must be between 1 and 100"))
			return
		}
		limit = parsed
	}
	var before time.Time
	var beforeID string
	if token := r.URL.Query().Get("cursor"); token != "" {
		if len(token) > 1024 {
			writeErr(w, http.StatusBadRequest, errors.New("artifact inventory cursor is invalid"))
			return
		}
		payload, err := base64.RawURLEncoding.DecodeString(token)
		if err == nil {
			var cursor artifactInventoryCursor
			decoder := json.NewDecoder(strings.NewReader(string(payload)))
			decoder.DisallowUnknownFields()
			err = decoder.Decode(&cursor)
			if err == nil {
				var extra any
				if trailingErr := decoder.Decode(&extra); trailingErr != io.EOF {
					err = errors.New("cursor contains trailing JSON")
				}
			}
			if err == nil && (cursor.CreatedAt.IsZero() || strings.TrimSpace(cursor.ID) == "" || len(cursor.ID) > 128) {
				err = errors.New("cursor fields are invalid")
			}
			if err == nil {
				before, beforeID = cursor.CreatedAt, cursor.ID
			}
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("artifact inventory cursor is invalid"))
			return
		}
	}
	items, err := s.Store.ListMergeProposals(r.Context(), before, beforeID, limit+1)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact inventory is unavailable"))
		return
	}
	page := artifactInventoryPage{Items: items}
	if len(items) > limit {
		last := items[limit-1]
		page.Items = items[:limit]
		encoded, encodeErr := json.Marshal(artifactInventoryCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		if encodeErr != nil {
			writeErr(w, http.StatusInternalServerError, errors.New("artifact inventory cursor could not be created"))
			return
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
	}
	write(w, http.StatusOK, page)
}

type sandboxArtifactInventoryPage struct {
	Items      []platform.SandboxArtifact `json:"items"`
	NextCursor string                     `json:"next_cursor,omitempty"`
}

func (s *Server) sandboxArtifactInventory(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			writeErr(w, http.StatusBadRequest, errors.New("sandbox artifact inventory limit must be between 1 and 100"))
			return
		}
		limit = parsed
	}
	var before time.Time
	var beforeID string
	if token := r.URL.Query().Get("cursor"); token != "" {
		if len(token) > 1024 {
			writeErr(w, http.StatusBadRequest, errors.New("sandbox artifact inventory cursor is invalid"))
			return
		}
		payload, err := base64.RawURLEncoding.DecodeString(token)
		if err == nil {
			var cursor artifactInventoryCursor
			decoder := json.NewDecoder(strings.NewReader(string(payload)))
			decoder.DisallowUnknownFields()
			err = decoder.Decode(&cursor)
			if err == nil {
				var extra any
				if trailingErr := decoder.Decode(&extra); trailingErr != io.EOF {
					err = errors.New("cursor contains trailing JSON")
				}
			}
			if err == nil && (cursor.CreatedAt.IsZero() || strings.TrimSpace(cursor.ID) == "" || len(cursor.ID) > 128) {
				err = errors.New("cursor fields are invalid")
			}
			if err == nil {
				before, beforeID = cursor.CreatedAt, cursor.ID
			}
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, errors.New("sandbox artifact inventory cursor is invalid"))
			return
		}
	}
	items, err := s.Store.ListSandboxArtifacts(r.Context(), before, beforeID, limit+1)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("sandbox artifact inventory is unavailable"))
		return
	}
	page := sandboxArtifactInventoryPage{Items: items}
	if len(items) > limit {
		last := items[limit-1]
		page.Items = items[:limit]
		encoded, encodeErr := json.Marshal(artifactInventoryCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		if encodeErr != nil {
			writeErr(w, http.StatusInternalServerError, errors.New("sandbox artifact cursor could not be created"))
			return
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
	}
	write(w, http.StatusOK, page)
}

func (s *Server) downloadSandboxArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, found, err := s.Store.GetSandboxArtifact(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("sandbox artifact lookup failed"))
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	if s.ProjectMerger == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact storage is unavailable"))
		return
	}
	content, err := s.ProjectMerger.ReadArtifact(r.Context(), artifact.ArtifactID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("sandbox artifact content is unavailable or failed integrity verification"))
		return
	}
	if int64(len(content)) != artifact.Size {
		writeErr(w, http.StatusServiceUnavailable, errors.New("sandbox artifact size does not match its inventory record"))
		return
	}
	if err := s.Store.AppendAuditContext(r.Context(), platform.AuditEvent{
		Actor: "owner", TaskID: artifact.TaskID, AgentID: artifact.AgentID,
		Action: "sandbox.artifact.downloaded", Decision: "allow", Resource: artifact.Name,
		Result: "artifact=" + artifact.ID + " sha256=" + artifact.SHA256,
	}); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("sandbox artifact access could not be audited"))
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(artifact.Name)}))
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

func (s *Server) deleteSandboxArtifact(w http.ResponseWriter, r *http.Request) {
	if s.ProjectMerger == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact storage is unavailable"))
		return
	}
	lifecycle := sandbox.ArtifactLifecycle{Repository: s.Store, Merger: s.ProjectMerger}
	if err := lifecycle.Delete(r.Context(), r.PathValue("id"), "owner"); err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, platform.ErrConflict) {
			status = http.StatusConflict
		}
		writeErr(w, status, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) auditArtifactAccess(r *http.Request, proposal platform.MergeProposal, action string) error {
	return s.Store.AppendAuditContext(r.Context(), platform.AuditEvent{
		Actor: "owner", TaskID: proposal.TaskID, AgentID: proposal.AgentID,
		Action: action, Decision: "allow", Resource: proposal.TargetPath,
		Result: "proposal=" + proposal.ID + " sha256=" + proposal.ContentSHA256,
	})
}

type mergeReviewInput struct {
	Decision string `json:"decision"`
	Note     string `json:"note,omitempty"`
}

func (s *Server) reviewMergeProposal(w http.ResponseWriter, r *http.Request) {
	var input mergeReviewInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if input.Decision != "approve" && input.Decision != "reject" {
		writeErr(w, http.StatusBadRequest, errors.New("decision must be approve or reject"))
		return
	}
	if len(input.Note) > 1000 {
		writeErr(w, http.StatusBadRequest, errors.New("review note must be at most 1000 bytes"))
		return
	}
	event := platform.AuditEvent{Actor: "owner", Action: "workspace.merge_reviewed", Decision: input.Decision, Result: input.Note}
	if err := s.Store.ReviewMergeProposalWithAudit(r.Context(), r.PathValue("id"), input.Decision, input.Note, event); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, platform.ErrConflict) {
			status = http.StatusConflict
		} else if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	proposal, found, err := s.Store.GetMergeProposal(r.Context(), r.PathValue("id"))
	if err != nil || !found {
		writeErr(w, http.StatusServiceUnavailable, errors.New("merge review was recorded but proposal state could not be read"))
		return
	}
	write(w, http.StatusOK, proposal)
}

func (s *Server) applyMergeProposal(w http.ResponseWriter, r *http.Request) {
	if s.ProjectMerger == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("project merge application is disabled; configure a shared project root and sandbox artifact root"))
		return
	}
	proposal, found, err := s.Store.GetMergeProposal(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("merge proposal lookup failed"))
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	if proposal.Status != "approved" {
		writeErr(w, http.StatusConflict, errors.New("only an owner-approved merge proposal can be applied"))
		return
	}
	actualHash, err := s.ProjectMerger.ApplyApprovedArtifact(r.Context(), proposal.ArtifactID, proposal.TargetPath, proposal.BaseSHA256)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusRequestTimeout
		} else if !errors.Is(err, sandbox.ErrMergeBaseConflict) {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	if actualHash != proposal.ContentSHA256 {
		writeErr(w, http.StatusConflict, errors.New("applied artifact hash did not match the approved proposal"))
		return
	}
	if err := s.Store.MarkMergeProposalAppliedWithAudit(r.Context(), proposal.ID, platform.AuditEvent{Actor: "owner", Action: "workspace.merge_applied", Decision: "allow", Result: actualHash}); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact was installed but merge status could not be committed; retrying the same proposal is safe"))
		return
	}
	proposal, found, err = s.Store.GetMergeProposal(r.Context(), r.PathValue("id"))
	if err != nil || !found {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact was installed but applied proposal state could not be loaded"))
		return
	}
	write(w, http.StatusOK, proposal)
}

func (s *Server) downloadMergeArtifact(w http.ResponseWriter, r *http.Request) {
	proposal, found, err := s.Store.GetMergeProposal(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("merge proposal lookup failed"))
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	if s.ProjectMerger == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact storage is unavailable"))
		return
	}
	content, err := s.ProjectMerger.ReadArtifact(r.Context(), proposal.ArtifactID)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusRequestTimeout
		}
		writeErr(w, status, errors.New("approved artifact content is unavailable or failed integrity verification"))
		return
	}
	if err := s.auditArtifactAccess(r, proposal, "artifact.downloaded"); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact access could not be audited"))
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(proposal.TargetPath)}))
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

const maxArtifactPreviewBytes = 256 * 1024

type artifactPreview struct {
	ProposalID string `json:"proposal_id"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	Content    string `json:"content"`
}

func (s *Server) previewMergeArtifact(w http.ResponseWriter, r *http.Request) {
	proposal, found, err := s.Store.GetMergeProposal(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("merge proposal lookup failed"))
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	if s.ProjectMerger == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact storage is unavailable"))
		return
	}
	content, err := s.ProjectMerger.ReadArtifact(r.Context(), proposal.ArtifactID)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusRequestTimeout
		}
		writeErr(w, status, errors.New("artifact content is unavailable or failed integrity verification"))
		return
	}
	if len(content) > maxArtifactPreviewBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, errors.New("artifact exceeds the 256 KiB text preview limit; download it to inspect"))
		return
	}
	if !utf8.Valid(content) {
		writeErr(w, http.StatusUnsupportedMediaType, errors.New("artifact is not valid UTF-8 text; download it to inspect"))
		return
	}
	for _, r := range string(content) {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			writeErr(w, http.StatusUnsupportedMediaType, errors.New("artifact contains binary control data; download it to inspect"))
			return
		}
	}
	if err := s.auditArtifactAccess(r, proposal, "artifact.previewed"); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("artifact access could not be audited"))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	write(w, http.StatusOK, artifactPreview{ProposalID: proposal.ID, Path: proposal.TargetPath, SHA256: proposal.ContentSHA256, Content: string(content)})
}

func (s *Server) approvals(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, nonNilSlice(s.Store.Approvals()))
}

type approvalInput struct {
	AgentID   string   `json:"agent_id"`
	TaskID    string   `json:"task_id"`
	Tool      string   `json:"tool"`
	Operation string   `json:"operation"`
	Arguments any      `json:"arguments"`
	Resources []string `json:"resources"`
	Risk      string   `json:"risk"`
	Preview   string   `json:"preview"`
}

func (s *Server) createApproval(w http.ResponseWriter, r *http.Request) {
	var input approvalInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	approval, err := s.Approvals.RequestContext(r.Context(), input.AgentID, input.TaskID, input.Tool, input.Operation, input.Arguments, input.Resources, input.Risk, input.Preview, 0)
	if err != nil {
		status := http.StatusBadRequest
		if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	if err := s.persistenceError(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent approval write failed"))
		return
	}
	write(w, http.StatusCreated, approval)
}

type decisionInput struct {
	Action string `json:"action"`
	Note   string `json:"note"`
}

func (s *Server) decideApproval(w http.ResponseWriter, r *http.Request) {
	var input decisionInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	approval, err := s.Approvals.DecideContext(r.Context(), r.PathValue("id"), input.Action, input.Note)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, platform.ErrNotFound) {
			status = http.StatusNotFound
		} else if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	if err := s.persistenceError(); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent approval decision failed"))
		return
	}
	write(w, http.StatusOK, approval)
}
func (s *Server) memory(w http.ResponseWriter, r *http.Request) {
	write(w, http.StatusOK, nonNilSlice(s.Store.SearchMemory(r.URL.Query().Get("q"), "owner-global", "workspace", "project", "parent-global", "agent-private", "task-private")))
}
func (s *Server) memoryExport(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	for _, record := range s.Store.Memory() {
		_, _ = fmt.Fprintf(w, "## %s\n\n- Scope: %s\n- Category: %s\n- Creator: %s\n- Confidence: %.2f\n\n%s\n\n", record.ID, record.Scope, record.Category, record.Creator, record.Confidence, record.Content)
	}
}
func (s *Server) createMemory(w http.ResponseWriter, r *http.Request) {
	var input platform.MemoryRecord
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if input.ID != "" || input.Creator != "" || input.SourceTask != "" || input.Provenance != "" || input.Version != 0 || !input.CreatedAt.IsZero() || !input.UpdatedAt.IsZero() {
		writeErr(w, http.StatusBadRequest, errors.New("memory identity and provenance fields are server-controlled"))
		return
	}
	input.Creator = "owner"
	record, err := s.Memory.PutAudited(r.Context(), input, platform.AuditEvent{Actor: "owner", Action: "memory.created", Decision: "allow", Result: "stored"})
	if err != nil {
		status := http.StatusUnprocessableEntity
		if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	write(w, http.StatusCreated, record)
}
func (s *Server) deleteMemory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deleted, err := s.Memory.DeleteAudited(r.Context(), id, platform.AuditEvent{Actor: "owner", Action: "memory.deleted", Decision: "allow", Resource: id, Result: "deleted"})
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent memory deletion and audit write failed"))
		return
	}
	if !deleted {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) skills(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, nonNilSlice(s.Store.Skills()))
}
func (s *Server) createSkill(w http.ResponseWriter, r *http.Request) {
	var input platform.Skill
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	skill, err := s.Skills.RegisterAudited(r.Context(), input, platform.AuditEvent{Actor: "owner", Action: "skill.registered", Decision: "allow", Result: "pending-security-review"})
	if err != nil {
		status := http.StatusBadRequest
		if s.persistenceError() != nil {
			status = http.StatusServiceUnavailable
		}
		writeErr(w, status, err)
		return
	}
	write(w, http.StatusCreated, skill)
}
func (s *Server) permissions(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, nonNilSlice(s.Store.Permissions()))
}
func (s *Server) setPermission(w http.ResponseWriter, r *http.Request) {
	var input platform.ToolPermission
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if input.Effect != "allow" && input.Effect != "deny" {
		writeErr(w, http.StatusBadRequest, errors.New("effect must be allow or deny"))
		return
	}
	if input.AgentID == "" || input.Tool == "" || input.Resource == "" || input.Operation == "" {
		writeErr(w, http.StatusBadRequest, errors.New("agent, tool, resource and operation are required"))
		return
	}
	err := s.Store.SetPermissionWithAudit(r.Context(), input, platform.AuditEvent{Actor: "owner", AgentID: input.AgentID, Action: "permission.changed", Decision: "allow", Resource: input.Resource, Result: input.Effect})
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent permission and audit write failed"))
		return
	}
	write(w, http.StatusCreated, input)
}
func (s *Server) audit(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, nonNilSlice(s.Store.AuditEvents()))
}
func (s *Server) quota(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, s.Quota.Snapshot())
}

func (s *Server) keys(w http.ResponseWriter, _ *http.Request) {
	if s.Credentials == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("credential manager is unavailable"))
		return
	}
	write(w, http.StatusOK, s.Credentials.List())
}

type addKeyInput struct {
	Provider string `json:"provider"`
	Label    string `json:"label"`
	Value    string `json:"value"`
}

func (s *Server) addKey(w http.ResponseWriter, r *http.Request) {
	if s.Credentials == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("credential manager is unavailable"))
		return
	}
	var input addKeyInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	key, err := s.Credentials.Add(input.Provider, input.Label, input.Value)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.Store.AppendAuditContext(r.Context(), platform.AuditEvent{Actor: "owner", Action: "credential.added", Decision: "allow", Resource: key.ID, Result: key.Provider}); err != nil {
		s.Credentials.Delete(key.ID)
		writeErr(w, http.StatusServiceUnavailable, errors.New("credential could not be audited"))
		return
	}
	write(w, http.StatusCreated, key)
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	if s.Credentials == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("credential manager is unavailable"))
		return
	}
	id := r.PathValue("id")
	if !s.Credentials.Delete(id) {
		writeErr(w, http.StatusNotFound, errors.New("credential not found"))
		return
	}
	if err := s.Store.AppendAuditContext(r.Context(), platform.AuditEvent{Actor: "owner", Action: "credential.deleted", Decision: "allow", Resource: id, Result: "deleted"}); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("credential deletion could not be audited"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type killInput struct {
	Enabled bool `json:"enabled"`
}

func (s *Server) killSwitch(w http.ResponseWriter, r *http.Request) {
	var input killInput
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.Policy.SetGlobalKillContext(r.Context(), input.Enabled, platform.AuditEvent{Actor: "owner", Action: "control.global_kill_switch", Decision: "allow", Result: fmt.Sprint(input.Enabled)}); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("shared kill switch state is unavailable"))
		return
	}
	write(w, http.StatusOK, map[string]any{"enabled": input.Enabled, "policy_version": s.Policy.Version()})
}

func (s *Server) revokeAgent(w http.ResponseWriter, r *http.Request) {
	if s.Gateway == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("execution gateway is not configured"))
		return
	}
	if !s.Store.HasAgent(r.PathValue("id")) {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	if err := s.Gateway.SetAgentRevokedContext(r.Context(), r.PathValue("id"), true); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("shared agent revocation state is unavailable"))
		return
	}
	write(w, http.StatusOK, map[string]string{"agent_id": r.PathValue("id"), "status": "revoked"})
}

func (s *Server) restoreAgent(w http.ResponseWriter, r *http.Request) {
	if s.Gateway == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("execution gateway is not configured"))
		return
	}
	if !s.Store.HasAgent(r.PathValue("id")) {
		writeErr(w, http.StatusNotFound, platform.ErrNotFound)
		return
	}
	if err := s.Gateway.SetAgentRevokedContext(r.Context(), r.PathValue("id"), false); err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("shared agent revocation state is unavailable"))
		return
	}
	write(w, http.StatusOK, map[string]string{"agent_id": r.PathValue("id"), "status": "restored"})
}

func (s *Server) requireOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok, _, err := s.ownerAuth(r)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("owner session service is unavailable"))
			return
		}
		if !ok {
			writeErr(w, http.StatusUnauthorized, errors.New("owner authentication required"))
			return
		}
		next(w, r)
	}
}

func (s *Server) withAPIAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session/login" && r.Method == http.MethodPost || r.URL.Path == "/api/session" && r.Method == http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			ok, session, err := s.ownerAuth(r)
			if err != nil {
				writeErr(w, http.StatusServiceUnavailable, errors.New("owner session service is unavailable"))
				return
			}
			if !ok {
				status := http.StatusUnauthorized
				message := "owner authentication required"
				writeErr(w, status, errors.New(message))
				return
			}
			if session != nil && !isSafeMethod(r.Method) && !session.VerifyCSRF(r.Header.Get("X-CSRF-Token")) {
				writeErr(w, http.StatusForbidden, errors.New("valid CSRF token required"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) ownerAuth(r *http.Request) (bool, *auth.OwnerSession, error) {
	if cookie, err := r.Cookie(ownerSessionCookieFor(s.SecureCookies)); err == nil {
		if s.Sessions == nil {
			return false, nil, errors.New("owner session manager is unavailable")
		}
		session, found, err := s.Sessions.Lookup(r.Context(), cookie.Value)
		if err != nil || !found {
			return false, nil, err
		}
		return true, &session, nil
	}
	provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	// Explicit development-only bearer tokens remain available for local tests
	// and non-browser development clients. The deployed dashboard never uses them.
	if s.Environment != "development" || s.OwnerToken == "" {
		return false, nil, nil
	}
	token := s.OwnerToken
	if provided == "" || len(provided) != len(token) {
		return false, nil, nil
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(token)) == 1, nil, nil
}
func decode(r *http.Request, destination any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	return decoder.Decode(destination)
}
func write(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeErr(w http.ResponseWriter, status int, err error) {
	write(w, status, map[string]string{"error": err.Error()})
}
func withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}
