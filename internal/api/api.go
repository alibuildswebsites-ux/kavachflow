package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/kavachflow/kavachflow/internal/auth"
	"github.com/kavachflow/kavachflow/internal/controlplane"
	"github.com/kavachflow/kavachflow/internal/evidence"
	"github.com/kavachflow/kavachflow/internal/platform"
	"github.com/kavachflow/kavachflow/internal/webintel"
)

type Server struct {
	Store                    platform.Repository
	Policy                   *controlplane.PolicyEngine
	Approvals                *controlplane.ApprovalBroker
	Memory                   *controlplane.MemoryService
	Quota                    *controlplane.QuotaManager
	Skills                   *controlplane.SkillRegistry
	Gateway                  *controlplane.ExecutionGateway
	OIDC                     *auth.Verifier
	OIDCLogin                *auth.OIDCLogin
	Sessions                 *auth.SessionManager
	AuthConfigErr            error
	RequiredMFAClaim         string
	RequiredMFAValue         string
	Evidence                 *evidence.Registry
	OwnerToken               string
	PublicOrigin             string
	Environment              string
	AllowDevelopmentSessions bool
	ReadinessCheck           func(context.Context) error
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
	bindAddress := strings.TrimSpace(os.Getenv("KAVACHFLOW_BIND_ADDR"))
	if bindAddress == "" {
		bindAddress = "127.0.0.1"
	}
	allowDevelopmentSessions := environment == "development" && (bindAddress == "127.0.0.1" || bindAddress == "localhost" || bindAddress == "::1" || os.Getenv("KAVACHFLOW_DEV_DASHBOARD_SESSION") == "true")
	server := &Server{Store: store, Policy: policy, Approvals: approvals, Memory: memory, Quota: quota, Skills: skills, OwnerToken: os.Getenv("KAVACHFLOW_OWNER_TOKEN"), Environment: environment, AllowDevelopmentSessions: allowDevelopmentSessions}
	if environment != "production" {
		server.Sessions, _ = auth.NewSessionManager(auth.NewMemorySessionStore())
	}
	if issuer := os.Getenv("KAVACHFLOW_OIDC_ISSUER"); issuer != "" {
		verifier, err := auth.NewVerifierWithSubjects(issuer, os.Getenv("KAVACHFLOW_OIDC_AUDIENCE"), splitCSV(os.Getenv("KAVACHFLOW_OIDC_SUBJECTS")), nil)
		if err != nil {
			server.AuthConfigErr = err
		} else {
			server.OIDC = verifier
		}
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
	mux.HandleFunc("GET /api/session/login", s.sessionLogin)
	mux.HandleFunc("GET /api/session/callback", s.sessionCallback)
	mux.HandleFunc("GET /api/session", s.sessionStatus)
	mux.HandleFunc("POST /api/session/logout", s.sessionLogout)
	mux.HandleFunc("GET /api/overview", s.overview)
	mux.HandleFunc("GET /api/agents", s.agents)
	mux.HandleFunc("POST /api/agents", s.requireOwner(s.createAgent))
	mux.HandleFunc("GET /api/tasks", s.tasks)
	mux.HandleFunc("POST /api/tasks", s.requireOwner(s.createTask))
	mux.HandleFunc("POST /api/tasks/{id}/verification", s.requireOwner(s.verifyTask))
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

func (s *Server) overview(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, map[string]any{"agents": s.Store.Agents(), "tasks": s.Store.Tasks(), "approvals": s.Store.Approvals(), "capabilities": []string{"web-search", "url-extraction", "audit", "approvals", "scoped-memory", "quota-ledger"}, "global_kill_switch": s.Policy.GlobalKill()})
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
	write(w, http.StatusOK, s.Store.Agents())
}
func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	var input platform.Agent
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if input.ID != "" || input.Status != "" {
		writeErr(w, http.StatusBadRequest, errors.New("agent ID and status are server-controlled"))
		return
	}
	agent, err := s.Store.CreateAgentWithAudit(r.Context(), input, platform.AuditEvent{Actor: "owner", Action: "agent.created", Decision: "allow", Result: "paused"})
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("persistent agent and audit write failed"))
		return
	}
	write(w, http.StatusCreated, agent)
}
func (s *Server) tasks(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, s.Store.Tasks())
}
func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var input platform.Task
	if err := decode(r, &input); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if input.ID != "" || input.Status != "" {
		writeErr(w, http.StatusBadRequest, errors.New("task ID and status are server-controlled"))
		return
	}
	if input.AgentID != "" && !s.Store.HasAgent(input.AgentID) {
		writeErr(w, http.StatusBadRequest, platform.ErrNotFound)
		return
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

func (s *Server) approvals(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, s.Store.Approvals())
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
	write(w, http.StatusOK, s.Store.SearchMemory(r.URL.Query().Get("q"), "owner-global", "workspace", "project", "parent-global", "agent-private", "task-private"))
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
	write(w, http.StatusOK, s.Store.Skills())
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
	write(w, http.StatusOK, s.Store.Permissions())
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
	write(w, http.StatusOK, s.Store.AuditEvents())
}
func (s *Server) quota(w http.ResponseWriter, _ *http.Request) {
	write(w, http.StatusOK, s.Quota.Snapshot())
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
		if r.URL.Path == "/api/session/login" && r.Method == http.MethodGet || r.URL.Path == "/api/session/callback" && r.Method == http.MethodGet || r.URL.Path == "/api/session" && r.Method == http.MethodGet {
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
				if s.Environment != "development" && (s.AuthConfigErr != nil || s.OIDC == nil) {
					status = http.StatusServiceUnavailable
					message = "owner authentication is not configured"
				}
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
	if cookie, err := r.Cookie(ownerSessionCookieFor(s.Environment == "production")); err == nil {
		if s.Sessions == nil {
			return false, nil, errors.New("owner session manager is unavailable")
		}
		session, found, err := s.Sessions.Lookup(r.Context(), cookie.Value)
		if err != nil || !found {
			return false, nil, err
		}
		if s.Environment != "development" && (s.OIDC == nil || s.AuthConfigErr != nil) {
			_ = s.Sessions.Revoke(r.Context(), cookie.Value)
			return false, nil, nil
		}
		if s.OIDC != nil && !s.OIDC.AllowsSubject(session.Subject) || s.RequiredMFAClaim != "" && (session.MFAClaim != s.RequiredMFAClaim || session.MFAValue != s.RequiredMFAValue) {
			_ = s.Sessions.Revoke(r.Context(), cookie.Value)
			return false, nil, nil
		}
		return true, &session, nil
	}
	provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if s.OIDC != nil {
		claims, err := s.OIDC.Verify(r.Context(), provided)
		if err != nil || s.RequiredMFAClaim != "" && !auth.HasClaimValue(claims, s.RequiredMFAClaim, s.RequiredMFAValue) {
			return false, nil, nil
		}
		return true, nil, nil
	}
	token := s.OwnerToken
	if token == "" {
		if s.Environment != "development" {
			return false, nil, nil
		}
		token = "dev-owner-token"
	}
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
