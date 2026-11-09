package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/kavachflow/kavachflow/internal/agentruntime"
	"github.com/kavachflow/kavachflow/internal/agenttools"
	"github.com/kavachflow/kavachflow/internal/controlplane"
	"github.com/kavachflow/kavachflow/internal/evidence"
	"github.com/kavachflow/kavachflow/internal/platform"
	"github.com/kavachflow/kavachflow/internal/queue"
	"github.com/kavachflow/kavachflow/internal/sandbox"
	"github.com/kavachflow/kavachflow/internal/webintel"
	"github.com/kavachflow/kavachflow/internal/worker"
	"github.com/redis/go-redis/v9"
	"google.golang.org/adk/v2/tool"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	environment := getenv("KAVACHFLOW_ENV", "development")
	client := redis.NewClient(&redis.Options{Addr: getenv("KAVACHFLOW_REDIS_ADDR", "127.0.0.1:6379"), DialTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second})
	defer client.Close()
	workerQueue, err := queue.NewRedisQueue(client, getenv("KAVACHFLOW_REDIS_STREAM", "kavachflow:events"), getenv("KAVACHFLOW_REDIS_GROUP", "kavachflow-workers"))
	if err != nil {
		logger.Error("queue configuration failed", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := workerQueue.EnsureGroup(ctx); err != nil {
		logger.Error("redis unavailable", "error", err)
		os.Exit(1)
	}
	handler, handlerErr := newHandler(ctx, client)
	if handlerErr != nil {
		logger.Error("worker handler initialization failed; refusing to consume or dead-letter work without an executor", "error", handlerErr, "environment", environment)
		os.Exit(1)
	}
	defer handler.Close()
	consumer := getenv("KAVACHFLOW_WORKER_CONSUMER", "worker-"+strconv.Itoa(os.Getpid()))
	maxAttempts := 5
	if configured, err := strconv.Atoi(getenv("KAVACHFLOW_WORKER_MAX_ATTEMPTS", "5")); err == nil && configured > 0 {
		maxAttempts = configured
	}
	logger.Info("agent worker started", "consumer", consumer)
	lastClaim := "0-0"
	lastClaimAt := time.Time{}
	for ctx.Err() == nil {
		if time.Since(lastClaimAt) > 30*time.Second {
			recovered, next, claimErr := workerQueue.AutoClaim(ctx, consumer, time.Minute, lastClaim, 10)
			if claimErr == nil {
				lastClaim, lastClaimAt = next, time.Now()
				for _, event := range recovered {
					handleEvent(ctx, workerQueue, handler, logger, event, maxAttempts)
				}
			}
		}
		events, err := workerQueue.Consume(ctx, consumer, 1, 2*time.Second)
		if err != nil {
			logger.Error("consume failed", "error", err)
			time.Sleep(time.Second)
			continue
		}
		for _, event := range events {
			handleEvent(ctx, workerQueue, handler, logger, event, maxAttempts)
		}
	}
}

func handleEvent(ctx context.Context, workerQueue *queue.RedisQueue, handler *worker.Handler, logger *slog.Logger, event queue.Event, maxAttempts int) {
	if handler == nil {
		logger.Error("refusing to consume event without an executor", "event_id", event.ID)
		return
	}
	attempts, err := workerQueue.PendingAttempts(ctx, event.ID)
	if err != nil {
		logger.Error("could not inspect event delivery count", "event_id", event.ID, "error", err)
		return
	}
	err = handler.Handle(ctx, event)
	if err == nil {
		if ackErr := workerQueue.Ack(ctx, event.ID); ackErr != nil {
			logger.Error("event completed but acknowledgement failed", "event_id", event.ID, "error", ackErr)
			return
		}
		logger.Info("worker event completed", "event_id", event.ID, "task_id", event.TaskID)
		return
	}
	if errors.Is(err, worker.ErrTaskInProgress) {
		logger.Info("task has an active or recovering execution; leaving event pending", "event_id", event.ID, "task_id", event.TaskID)
		return
	}
	if errors.Is(err, worker.ErrDependenciesPending) {
		logger.Info("task dependencies are not completed; leaving event pending for recovery", "event_id", event.ID, "task_id", event.TaskID)
		return
	}
	if attempts >= int64(maxAttempts) {
		if deadErr := workerQueue.DeadLetter(ctx, event, err.Error()); deadErr != nil {
			logger.Error("dead-letter handoff failed", "event_id", event.ID, "error", deadErr)
			return
		}
		logger.Error("event moved to dead letter after bounded retries", "event_id", event.ID, "attempts", attempts, "error", err)
		return
	}
	if delay := worker.RetryAfter(err); delay > 0 {
		if delayErr := workerQueue.SetRetryDelay(ctx, event.ID, delay); delayErr != nil {
			logger.Error("could not persist provider retry delay; exponential backoff remains active", "event_id", event.ID, "error", delayErr)
		} else {
			logger.Info("persisted provider retry delay", "event_id", event.ID, "delay", delay)
		}
	}
	logger.Warn("worker event pending after handler failure", "event_id", event.ID, "type", event.Type, "task_id", event.TaskID, "attempts", attempts, "max_attempts", maxAttempts, "error", err)
}

func newHandler(ctx context.Context, client *redis.Client) (*worker.Handler, error) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return nil, errors.New("DATABASE_URL is required for the worker")
	}
	store, err := platform.NewPostgresStore(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	if getenv("KAVACHFLOW_ENV", "development") == "production" {
		if err := store.ValidateRuntimeRole(ctx); err != nil {
			store.Close()
			return nil, fmt.Errorf("postgres runtime role: %w", err)
		}
	}
	if err := store.SchemaReady(ctx); err != nil {
		store.Close()
		return nil, fmt.Errorf("postgres schema: %w", err)
	}
	// The worker owns this process and the store remains live for the lifetime
	// of the handler. The process shutdown closes its DB pool through defer.
	sharedPolicy, err := controlplane.NewRepositoryPolicyState(store)
	if err != nil {
		store.Close()
		return nil, err
	}
	policy := controlplane.NewPolicyEngineWithState(store, sharedPolicy)
	approvals := controlplane.NewApprovalBroker(store, policy)
	memory := controlplane.NewMemoryService(store)
	quota := controlplane.NewQuotaManager()
	quota.Configure(getenv("KAVACHFLOW_GEMINI_PROJECT", "development"), getenvInt("KAVACHFLOW_GEMINI_RPM", 10), getenvInt("KAVACHFLOW_GEMINI_TPM", 100000), getenvInt("KAVACHFLOW_GEMINI_RPD", 100))
	quota.Configure("web-search", 30, 100000, 1000)
	quota.Configure("web-fetch", 30, 100000, 1000)
	quota.Configure("exa-mcp", 30, 100000, 1000)
	quota.Configure("jina-search", 100, 100000, 1000)
	quota.Configure("jina-reader", 20, 100000, 1000)
	sharedQuota, err := controlplane.NewRedisQuotaBackend(client, "kavachflow:quota")
	if err != nil {
		store.Close()
		return nil, err
	}
	quota.SetBackend(sharedQuota)
	gateway := controlplane.NewExecutionGatewayWithRevocations(store, policy, approvals, quota, sharedPolicy)
	webClient := &http.Client{Timeout: 30 * time.Second}
	exa := webintel.NewExaMCPProvider(webintel.ExaMCPConfig{Endpoint: getenv("KAVACHFLOW_EXA_MCP_URL", "https://mcp.exa.ai/mcp"), Client: webClient})
	jinaReader := webintel.NewJinaReaderProvider(webintel.JinaReaderConfig{BaseURL: getenv("KAVACHFLOW_JINA_READER_URL", "https://r.jina.ai/"), APIKey: os.Getenv("JINA_API_KEY"), Client: webClient})
	jinaSearch := webintel.NewJinaSearchProvider(os.Getenv("JINA_API_KEY"), webClient)
	geminiSearch := webintel.NewGeminiSearchProvider(os.Getenv("GEMINI_API_KEY"), os.Getenv("KAVACHFLOW_GEMINI_SEARCH_MODEL"), os.Getenv("KAVACHFLOW_GEMINI_SEARCH_ENABLED") == "true", webClient)
	webService := webintel.NewService([]webintel.SearchProvider{exa, jinaSearch, geminiSearch}, []webintel.ContentProvider{jinaReader, exa})
	evidenceRegistry, err := evidence.NewPersistentRegistry(ctx, store)
	if err != nil {
		store.Close()
		return nil, fmt.Errorf("evidence registry: %w", err)
	}
	webService.SetEvidenceRecorder(evidenceRegistry.Record)
	webService.SetGuard(func(ctx context.Context, provider string) error {
		if policy.GlobalKill() {
			return errors.New("global kill switch is active")
		}
		if !quota.Allow(provider, 1000) {
			return errors.New("web provider quota exhausted")
		}
		return nil
	})
	searchTool, err := agenttools.NewBoundSearch(webService, gateway)
	if err != nil {
		store.Close()
		return nil, err
	}
	fetchTool, err := agenttools.NewBoundFetch(webService, gateway)
	if err != nil {
		store.Close()
		return nil, err
	}
	tools := []tool.Tool{searchTool.Tool(), fetchTool.Tool()}
	sandboxConfig, sandboxEnabled, err := parseSandboxConfig(os.Getenv)
	if err != nil {
		store.Close()
		return nil, fmt.Errorf("sandbox configuration: %w", err)
	}
	if sandboxEnabled {
		workspaceManager, managerErr := sandbox.NewWorkspaceManager(sandbox.WorkspaceConfig{
			Root: sandboxConfig.WorkspaceRoot, ArtifactRoot: sandboxConfig.ArtifactRoot,
			MaxWorkspaceBytes: sandboxConfig.WorkspaceBytes, MaxArtifactBytes: sandboxConfig.ArtifactBytes,
			MaxArtifactFiles: sandboxConfig.ArtifactFiles,
		})
		if managerErr != nil {
			store.Close()
			return nil, fmt.Errorf("sandbox workspace configuration: %w", managerErr)
		}
		workspaceRunner := sandbox.Runner{
			DockerBinary: sandboxConfig.DockerBinary, DockerHost: sandboxConfig.DockerHost,
			AllowedImages: map[string]struct{}{sandboxConfig.Image: {}}, WorkspaceRoot: workspaceManager.Root(),
			Timeout: sandboxConfig.Timeout, Policy: sandbox.DefaultPolicy(),
		}
		if readyErr := workspaceRunner.ValidateReady(ctx); readyErr != nil {
			store.Close()
			return nil, fmt.Errorf("sandbox daemon preflight: %w", readyErr)
		}
		sandboxTool, toolErr := agenttools.NewBoundSandboxExec(workspaceRunner, workspaceManager, gateway, sandboxConfig.Image)
		if toolErr != nil {
			store.Close()
			return nil, fmt.Errorf("sandbox tool: %w", toolErr)
		}
		tools = append(tools, sandboxTool.Tool())
	} else {
		slog.Info("sandbox execution disabled; it requires an explicit digest-pinned image, rootless Docker Unix socket and persistent artifact root")
	}
	apiKey := os.Getenv("GEMINI_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("GOOGLE_API_KEY")
	}
	project := getenv("KAVACHFLOW_GEMINI_PROJECT", "development")
	runtime, err := agentruntime.New(ctx, agentruntime.Config{APIKey: apiKey, Model: getenv("KAVACHFLOW_AGENT_MODEL", "gemini-3.5-flash-lite"), DatabaseURL: databaseURL, AppName: getenv("KAVACHFLOW_ADK_APP_NAME", "kavachflow"), Tools: tools, AllowModelRequest: func(estimatedTokens int) bool { return quota.Allow(project, estimatedTokens) }})
	if err != nil {
		store.Close()
		return nil, err
	}
	handler := &worker.Handler{Store: store, Memory: memory, Gateway: gateway, Runtime: runtime}
	if configured, parseErr := strconv.Atoi(getenv("KAVACHFLOW_MAX_LLM_CALLS", "8")); parseErr == nil && configured > 0 {
		handler.MaxLLMCalls = configured
	}
	if err := handler.Validate(); err != nil {
		store.Close()
		return nil, err
	}
	handler.Close = store.Close
	return handler, nil
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func getenvInt(key string, fallback int) int {
	value, err := strconv.Atoi(os.Getenv(key))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}
