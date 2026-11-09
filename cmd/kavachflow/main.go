package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kavachflow/kavachflow/internal/api"
	"github.com/kavachflow/kavachflow/internal/auth"
	"github.com/kavachflow/kavachflow/internal/controlplane"
	"github.com/kavachflow/kavachflow/internal/dashboard"
	"github.com/kavachflow/kavachflow/internal/evidence"
	"github.com/kavachflow/kavachflow/internal/platform"
	"github.com/kavachflow/kavachflow/internal/queue"
	"github.com/kavachflow/kavachflow/internal/webintel"
	"github.com/redis/go-redis/v9"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	port := getenv("KAVACHFLOW_PORT", "8080")
	environment := getenv("KAVACHFLOW_ENV", "development")
	bindAddress := getenv("KAVACHFLOW_BIND_ADDR", "127.0.0.1")
	if environment == "production" && (strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_ISSUER")) == "" || strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_AUDIENCE")) == "" || strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_CLIENT_SECRET")) == "" || strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_MFA_CLAIM")) == "" || strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_MFA_VALUE")) == "" || !hasNonEmptyCSV(os.Getenv("KAVACHFLOW_OIDC_SUBJECTS")) || strings.TrimSpace(os.Getenv("DATABASE_URL")) == "" || strings.TrimSpace(os.Getenv("KAVACHFLOW_REDIS_ADDR")) == "" || !api.IsValidHTTPSOrigin(strings.TrimSpace(os.Getenv("KAVACHFLOW_PUBLIC_ORIGIN")))) {
		logger.Error("production startup refused: OIDC issuer, audience, client secret, MFA claim/value, owner subjects, HTTPS public origin, DATABASE_URL and KAVACHFLOW_REDIS_ADDR are required")
		os.Exit(1)
	}
	if environment != "production" && bindAddress != "127.0.0.1" && bindAddress != "localhost" && os.Getenv("KAVACHFLOW_ALLOW_INSECURE_EXTERNAL_BIND") != "true" {
		logger.Error("startup refused: development binds must remain local; set KAVACHFLOW_ALLOW_INSECURE_EXTERNAL_BIND=true only for an explicit isolated test")
		os.Exit(1)
	}

	exa := webintel.NewExaMCPProvider(webintel.ExaMCPConfig{
		Endpoint: getenv("KAVACHFLOW_EXA_MCP_URL", "https://mcp.exa.ai/mcp"),
		Client:   &http.Client{Timeout: 30 * time.Second},
	})
	jina := webintel.NewJinaReaderProvider(webintel.JinaReaderConfig{
		BaseURL: getenv("KAVACHFLOW_JINA_READER_URL", "https://r.jina.ai/"),
		APIKey:  os.Getenv("JINA_API_KEY"),
		Client:  &http.Client{Timeout: 30 * time.Second},
	})
	jinaSearch := webintel.NewJinaSearchProvider(os.Getenv("JINA_API_KEY"), &http.Client{Timeout: 30 * time.Second})
	geminiSearch := webintel.NewGeminiSearchProvider(os.Getenv("GEMINI_API_KEY"), os.Getenv("KAVACHFLOW_GEMINI_SEARCH_MODEL"), os.Getenv("KAVACHFLOW_GEMINI_SEARCH_ENABLED") == "true", &http.Client{Timeout: 45 * time.Second})
	reach := webintel.NewAgentReachProvider(webintel.AgentReachConfig{
		Binary:  getenv("KAVACHFLOW_AGENT_REACH_BINARY", "agent-reach"),
		Timeout: 5 * time.Second,
	})
	browser := webintel.NewAgentBrowserProvider(getenv("KAVACHFLOW_AGENT_BROWSER_BINARY", "agent-browser"), 5*time.Second)

	var store platform.Repository
	var postgresStore *platform.PostgresStore
	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		var err error
		postgresStore, err = platform.NewPostgresStore(context.Background(), databaseURL)
		if err != nil {
			logger.Error("postgres initialization failed", "error", err)
			os.Exit(1)
		}
		defer postgresStore.Close()
		if environment == "production" {
			if err := postgresStore.ValidateRuntimeRole(context.Background()); err != nil {
				logger.Error("postgres runtime role is not production-safe", "error", err)
				os.Exit(1)
			}
		}
		if err := postgresStore.SchemaReady(context.Background()); err != nil {
			logger.Error("postgres schema is not ready; run cmd/migrate", "error", err)
			os.Exit(1)
		}
		store = postgresStore
	} else {
		store = platform.NewStore()
	}
	var redisClient *redis.Client
	redisReady := false
	redisAddress := os.Getenv("KAVACHFLOW_REDIS_ADDR")
	redisConfigured := redisAddress != ""
	if redisConfigured {
		redisClient = redis.NewClient(&redis.Options{Addr: redisAddress, DialTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second})
		if err := redisClient.Ping(context.Background()).Err(); err != nil {
			logger.Error("redis initialization failed", "error", err)
			if environment == "production" {
				os.Exit(1)
			}
			redisClient.Close()
			redisClient = nil
		} else {
			redisReady = true
		}
	}
	var policy *controlplane.PolicyEngine
	sharedPolicyState, err := controlplane.NewRepositoryPolicyState(store)
	if err != nil {
		logger.Error("durable policy state initialization failed", "error", err)
		os.Exit(1)
	}
	policy = controlplane.NewPolicyEngineWithState(store, sharedPolicyState)
	approvals := controlplane.NewApprovalBroker(store, policy)
	memory := controlplane.NewMemoryService(store)
	quota := controlplane.NewQuotaManager()
	if redisReady {
		sharedQuota, err := controlplane.NewRedisQuotaBackend(redisClient, "kavachflow:quota")
		if err != nil {
			logger.Error("shared quota initialization failed", "error", err)
			os.Exit(1)
		}
		quota.SetBackend(sharedQuota)
	}
	quota.Configure(getenv("KAVACHFLOW_GEMINI_PROJECT", "development"), getenvInt("KAVACHFLOW_GEMINI_RPM", 10), getenvInt("KAVACHFLOW_GEMINI_TPM", 100000), getenvInt("KAVACHFLOW_GEMINI_RPD", 100))
	quota.Configure("exa-mcp", 30, 100000, 1000)
	quota.Configure("jina-search", 100, 100000, 1000)
	quota.Configure("jina-reader", 20, 100000, 1000)
	quota.Configure("gemini-search-grounding", 10, 100000, 100)
	skills := controlplane.NewSkillRegistry(store)
	gateway := controlplane.NewExecutionGatewayWithRevocations(store, policy, approvals, quota, sharedPolicyState)
	service := webintel.NewService([]webintel.SearchProvider{exa, jinaSearch, geminiSearch}, []webintel.ContentProvider{jina, exa})
	evidenceRegistry, err := evidence.NewPersistentRegistry(context.Background(), store)
	if err != nil {
		logger.Error("evidence registry initialization failed", "error", err)
		os.Exit(1)
	}
	service.SetEvidenceRecorder(evidenceRegistry.Record)
	service.SetGuard(func(ctx context.Context, provider string) error {
		if policy.GlobalKill() {
			return errors.New("global kill switch is active")
		}
		project := provider
		if provider == "gemini-search-grounding" {
			project = getenv("KAVACHFLOW_GEMINI_PROJECT", "development")
		}
		if !quota.Allow(project, 1000) {
			return errors.New("provider quota exhausted")
		}
		return nil
	})
	apiServer := api.NewServer(store, policy, approvals, memory, quota, skills)
	apiServer.PublicOrigin = strings.TrimSuffix(strings.TrimSpace(os.Getenv("KAVACHFLOW_PUBLIC_ORIGIN")), "/")
	apiServer.RequiredMFAClaim = strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_MFA_CLAIM"))
	apiServer.RequiredMFAValue = strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_MFA_VALUE"))
	if redisReady {
		sessionStore, err := auth.NewRedisSessionStore(redisClient, "kavachflow:sessions")
		if err != nil {
			logger.Error("owner session store initialization failed", "error", err)
			os.Exit(1)
		}
		if err := apiServer.SetSessionStore(sessionStore); err != nil {
			logger.Error("owner session manager initialization failed", "error", err)
			os.Exit(1)
		}
		if issuer := strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_ISSUER")); issuer != "" && strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_CLIENT_SECRET")) != "" && api.IsValidHTTPSOrigin(apiServer.PublicOrigin) {
			login, err := auth.NewOIDCLogin(issuer, strings.TrimSpace(os.Getenv("KAVACHFLOW_OIDC_AUDIENCE")), os.Getenv("KAVACHFLOW_OIDC_CLIENT_SECRET"), apiServer.PublicOrigin+"/api/session/callback", sessionStore, nil)
			if err != nil {
				logger.Error("OIDC authorization-code login configuration failed", "error", err)
				os.Exit(1)
			}
			apiServer.OIDCLogin = login
		}
	}
	apiServer.SetGateway(gateway)
	apiServer.SetEvidence(evidenceRegistry)
	dispatcherReady := false
	var eventQueue *queue.RedisQueue
	if redisReady {
		defer redisClient.Close()
		var queueErr error
		eventQueue, queueErr = queue.NewRedisQueue(redisClient, getenv("KAVACHFLOW_REDIS_STREAM", "kavachflow:events"), getenv("KAVACHFLOW_REDIS_GROUP", "kavachflow-workers"))
		if queueErr == nil {
			queueErr = eventQueue.EnsureGroup(context.Background())
		}
		if queueErr != nil {
			logger.Error("redis queue initialization failed", "error", queueErr)
			if environment == "production" {
				os.Exit(1)
			}
		} else {
			dispatcherReady = true
		}
	}
	apiServer.SetReadinessCheck(func(checkCtx context.Context) error {
		if postgresStore != nil {
			if err := postgresStore.SchemaReady(checkCtx); err != nil {
				return err
			}
		} else if environment == "production" {
			return errors.New("production PostgreSQL store is unavailable")
		}
		if redisReady {
			if err := redisClient.Ping(checkCtx).Err(); err != nil {
				return err
			}
		} else if redisConfigured || environment == "production" {
			return errors.New("configured Redis is unavailable")
		}
		if environment == "production" && !dispatcherReady {
			return errors.New("production task dispatcher is unavailable")
		}
		return nil
	})
	apiHandler := apiServer.Handler(service, []webintel.HealthProvider{exa, jinaSearch, jina, geminiSearch, reach, browser})
	mux := http.NewServeMux()
	mux.Handle("/", dashboard.Handler())
	mux.Handle("/api/", apiHandler)
	mux.Handle("/healthz", apiHandler)
	mux.Handle("/readyz", apiHandler)
	handler := securityHeaders(api.WithRateLimit(mux, api.NewRateLimiter(120, time.Minute)))
	server := &http.Server{
		Addr:              bindAddress + ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// Search providers are queried with bounded provider-level timeouts and
		// may fall back serially; keep the response budget above that chain.
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	certFile := os.Getenv("KAVACHFLOW_TLS_CERT_FILE")
	keyFile := os.Getenv("KAVACHFLOW_TLS_KEY_FILE")
	if environment == "production" && (certFile == "" || keyFile == "") {
		logger.Error("production startup refused: TLS certificate and key are not configured")
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	retentionConfig, retentionConfigErr := parseEvidenceRetentionConfig(
		os.Getenv("KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE"),
		os.Getenv("KAVACHFLOW_EVIDENCE_RETENTION_INTERVAL"),
		os.Getenv("KAVACHFLOW_EVIDENCE_RETENTION_BATCH"),
		environment == "production",
	)
	if retentionConfigErr != nil {
		logger.Error("startup refused: invalid evidence retention policy", "error", retentionConfigErr)
		os.Exit(1)
	}
	if !retentionConfig.Enabled {
		logger.Info("evidence retention is disabled; set KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE to enable an owner-selected policy")
	} else {
		go func() {
			if err := evidence.RunRetention(ctx, evidenceRegistry, retentionConfig.MaxAge, retentionConfig.Interval, retentionConfig.Batch, func(runErr error) {
				logger.Error("evidence retention batch failed", "error", runErr)
			}); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("evidence retention loop stopped", "error", err)
			}
		}()
		logger.Info("evidence retention enabled", "max_age", retentionConfig.MaxAge.String(), "interval", retentionConfig.Interval.String(), "batch", retentionConfig.Batch)
	}

	if eventQueue != nil {
		go queue.RunOutboxPublisher(ctx, store, eventQueue, logger)
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("server shutdown failed", "error", err)
		}
	}()

	logger.Info("kavachflow web intelligence service listening", "addr", server.Addr)
	var serveErr error
	if certFile != "" && keyFile != "" {
		serveErr = server.ListenAndServeTLS(certFile, keyFile)
	} else {
		serveErr = server.ListenAndServe()
	}
	if err := serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func hasNonEmptyCSV(value string) bool {
	for _, item := range strings.Split(value, ",") {
		if strings.TrimSpace(item) != "" {
			return true
		}
	}
	return false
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

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}
