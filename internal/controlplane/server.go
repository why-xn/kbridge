package controlplane

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/why-xn/kbridge/internal/auth"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/grpc"
)

// DisconnectCheckInterval is how often to check for disconnected connectors.
const DisconnectCheckInterval = 15 * time.Second

// Server is the main control plane that runs both HTTP and gRPC servers.
type Server struct {
	config         *Config
	httpServer     *http.Server
	grpcServer     *grpc.Server
	connectorStore *ConnectorStore
	store          Store
	commandQueue   *CommandQueue
	policy         *PolicyEngine
	notifier       *WebhookNotifier
	stopCh         chan struct{}
}

// failQueuedOnDisconnect fails a dropped connector's commands with the message the
// CLI shows for a disconnected cluster, so the user sees one wording.
func failQueuedOnDisconnect(q *CommandQueue) func(string, string) {
	return func(id, cluster string) {
		q.FailForConnector(id, fmt.Sprintf("cluster %q: connector is disconnected", cluster))
	}
}

// onConnectorDisconnect fails a dropped connector's commands and closes its streams.
func onConnectorDisconnect(q *CommandQueue, sm *SessionManager) func(string, string) {
	failQueued := failQueuedOnDisconnect(q)
	return func(id, cluster string) {
		failQueued(id, cluster)
		sm.DropConnector(id)
	}
}

// NewServer creates a new control plane server with the given configuration.
func NewServer(cfg *Config) (*Server, error) {
	connectorStore := NewConnectorStore()
	commandQueue := NewCommandQueue()

	// Open SQLite store
	dbStore, err := NewSQLiteStore(cfg.Database.Path)
	if err != nil {
		return nil, fmt.Errorf("opening database %q: %w (check that its directory exists and the control plane can write it, or set database.path)", cfg.Database.Path, err)
	}

	// Run migrations
	if err := dbStore.Migrate(context.Background()); err != nil {
		dbStore.Close()
		return nil, fmt.Errorf("running migrations: %w", err)
	}

	// Seed admin user if configured
	if cfg.Auth.AdminEmail != "" && cfg.Auth.AdminPassword != "" {
		seedAdminUser(dbStore, cfg)
	}

	// Seed a bootstrap connector token if configured (development convenience)
	if cfg.Bootstrap.ConnectorToken != "" && cfg.Bootstrap.ConnectorCluster != "" {
		seedConnectorToken(dbStore, cfg)
	}

	// Set up auth components
	jwtManager := auth.NewJWTManager(cfg.Auth.JWTSecret, cfg.Auth.AccessTokenExpiry)
	authHandlers := NewAuthHandlers(dbStore, jwtManager, cfg.Auth.RefreshTokenExpiry)
	adminHandlers := NewAdminHandlers(dbStore, cfg.ConnectorTokenPepper(), connectorStore)
	authenticator := NewConnectorAuthenticator(dbStore, cfg.ConnectorTokenPepper())
	auditRecorder := NewAuditRecorder(dbStore)

	// Load the RBAC policy if configured; nil engine means enforcement is off.
	var policy *PolicyEngine
	if cfg.RBAC.PolicyFile != "" {
		policy, err = NewPolicyEngineFromFile(cfg.RBAC.PolicyFile)
		if err != nil {
			dbStore.Close()
			return nil, fmt.Errorf("loading rbac policy: %w", err)
		}
		log.Printf("RBAC enforcement enabled from %s", cfg.RBAC.PolicyFile)
	} else {
		log.Printf("RBAC enforcement disabled (no rbac.policy_file configured)")
	}

	sessionManager := NewSessionManager(cfg.Streams.MaxConcurrent)
	connectorStore.OnDisconnect = onConnectorDisconnect(commandQueue, sessionManager)
	grantService := NewGrantService(dbStore, auditRecorder, cfg.Grants)
	notifier := NewWebhookNotifier(cfg.Grants.Notify)
	grantService.SetNotifier(notifier)
	if n := len(cfg.Grants.Notify); n > 0 {
		log.Printf("grant notifications enabled for %d webhook(s)", n)
	}

	httpHandler := NewHTTPServer(connectorStore, commandQueue, authHandlers, adminHandlers, policy,
		auditRecorder, sessionManager, jwtManager, WithGrants(grantService, cfg.Grants))
	if cfg.UI.Enabled {
		httpHandler.registerConsole()
	}
	grpcHandler := NewGRPCServer(connectorStore, commandQueue, authenticator, sessionManager)
	grpcHandler.policy = policy
	adminHandlers.SetPolicy(policy)
	adminHandlers.SetSeededAdmin(cfg.Auth.AdminEmail)

	grpcOpts, err := grpcServerOptions(cfg.TLS)
	if err != nil {
		dbStore.Close()
		return nil, fmt.Errorf("configuring grpc tls: %w", err)
	}
	grpcSrv := grpc.NewServer(append(append(grpcOpts, connectorKeepalive...), grpc.UnknownServiceHandler(logUnknownService))...)
	grpcHandler.RegisterWithServer(grpcSrv)

	var httpHandlerFunc http.Handler = httpHandler.Handler()
	if !cfg.TLS.Enabled {
		// HTTP/2 over cleartext for the interactive exec bidi stream in dev.
		httpHandlerFunc = h2c.NewHandler(httpHandlerFunc, &http2.Server{})
	}
	httpSrv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Server.HTTPPort),
		Handler:           httpHandlerFunc,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	return &Server{
		config:         cfg,
		httpServer:     httpSrv,
		grpcServer:     grpcSrv,
		connectorStore: connectorStore,
		store:          dbStore,
		commandQueue:   commandQueue,
		policy:         policy,
		notifier:       notifier,
		stopCh:         make(chan struct{}),
	}, nil
}

func seedAdminUser(store *SQLiteStore, cfg *Config) {
	ctx := context.Background()
	existing, _ := store.GetUserByEmail(ctx, cfg.Auth.AdminEmail)
	if existing != nil {
		return
	}
	hash, err := auth.HashPassword(cfg.Auth.AdminPassword)
	if err != nil {
		log.Printf("warning: failed to hash admin password: %v", err)
		return
	}
	name := cfg.Auth.AdminName
	if name == "" {
		name = "Admin"
	}
	user := &User{
		Email:        cfg.Auth.AdminEmail,
		PasswordHash: hash,
		Name:         name,
		IsActive:     true,
		IsAdmin:      true,
	}
	if err := store.CreateUser(ctx, user); err != nil {
		log.Printf("warning: failed to create admin user: %v", err)
	}
}

// seedConnectorToken creates a bootstrap connector token (and its cluster) if one with
// the same value does not already exist. Idempotent across restarts.
func seedConnectorToken(store *SQLiteStore, cfg *Config) {
	ctx := context.Background()
	hash := hashConnectorToken(cfg.ConnectorTokenPepper(), cfg.Bootstrap.ConnectorToken)
	if existing, _ := store.GetConnectorTokenByHash(ctx, hash); existing != nil {
		return
	}

	cluster, err := store.GetClusterByName(ctx, cfg.Bootstrap.ConnectorCluster)
	if err != nil {
		log.Printf("Warning: failed to look up bootstrap cluster: %v", err)
		return
	}
	if cluster == nil {
		cluster = &Cluster{Name: cfg.Bootstrap.ConnectorCluster, Status: ClusterStatusPending}
		if err := store.CreateCluster(ctx, cluster); err != nil {
			log.Printf("Warning: failed to create bootstrap cluster: %v", err)
			return
		}
	}

	token := &ConnectorToken{
		ClusterID:   cluster.ID,
		TokenHash:   hash,
		TokenPrefix: cfg.Bootstrap.ConnectorToken[:min(len(cfg.Bootstrap.ConnectorToken), connectorTokenPrefixLen)],
		Description: "bootstrap token (seeded from config)",
	}
	if err := store.CreateConnectorToken(ctx, token); err != nil {
		log.Printf("Warning: failed to seed bootstrap connector token: %v", err)
	}
}

// ConnectorStore returns the server's connector store for external access.
func (s *Server) ConnectorStore() *ConnectorStore {
	return s.connectorStore
}

// CommandQueue returns the server's command queue for external access.
func (s *Server) CommandQueue() *CommandQueue {
	return s.commandQueue
}

// Run starts both HTTP and gRPC servers and handles graceful shutdown.
func (s *Server) Run() error {
	errCh := make(chan error, 2)

	// Start disconnect checker in goroutine
	go s.runDisconnectChecker()

	// Start RBAC policy hot-reload: a file watcher (where the filesystem
	// delivers events) plus a SIGHUP handler (works anywhere).
	if s.policy != nil {
		s.policy.Watch(s.stopCh)
		go s.runPolicyReloadOnSignal()
	}

	// Start the audit log retention cleanup loop if configured
	if s.config.Audit.RetentionDays > 0 && s.config.Audit.CleanupInterval > 0 {
		go s.runAuditCleanup()
	}

	// Periodically purge expired refresh tokens
	go s.runRefreshTokenCleanup()

	// Start gRPC server in goroutine
	go func() {
		if err := s.startGRPC(); err != nil {
			errCh <- fmt.Errorf("gRPC server error: %w", err)
		}
	}()

	// Start HTTP server in goroutine
	go func() {
		if err := s.startHTTP(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("HTTP server error: %w", err)
		}
	}()

	// Wait for shutdown signal or error
	return s.waitForShutdown(errCh)
}

func (s *Server) startGRPC() error {
	addr := fmt.Sprintf(":%d", s.config.Server.GRPCPort)
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", addr, err)
	}

	scheme := "gRPC"
	if s.config.TLS.Enabled {
		scheme = "gRPC (TLS)"
	}
	log.Printf("%s server listening on %s", scheme, addr)
	return s.grpcServer.Serve(lis)
}

func (s *Server) startHTTP() error {
	if s.config.TLS.Enabled {
		log.Printf("HTTPS server listening on %s", s.httpServer.Addr)
		return s.httpServer.ListenAndServeTLS(s.config.TLS.CertFile, s.config.TLS.KeyFile)
	}
	log.Printf("HTTP server listening on %s", s.httpServer.Addr)
	return s.httpServer.ListenAndServe()
}

// runPolicyReloadOnSignal reloads the RBAC policy on SIGHUP. This complements
// the file watcher and works on filesystems that do not deliver inotify events.
func (s *Server) runPolicyReloadOnSignal() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP)
	defer signal.Stop(ch)

	for {
		select {
		case <-ch:
			if err := s.policy.Reload(); err != nil {
				log.Printf("rbac reload (SIGHUP) failed, keeping previous policy: %v", err)
			} else {
				log.Printf("rbac policy reloaded (SIGHUP)")
			}
		case <-s.stopCh:
			return
		}
	}
}

// gracefulStopWithTimeout calls GracefulStop but falls back to a hard Stop if a
// stuck stream prevents graceful drain within d.
func gracefulStopWithTimeout(srv *grpc.Server, d time.Duration) {
	done := make(chan struct{})
	go func() { srv.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		srv.Stop()
		<-done
	}
}

// runAuditCleanup periodically deletes audit logs older than the configured
// retention window.
func (s *Server) runAuditCleanup() {
	ticker := time.NewTicker(s.config.Audit.CleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			s.cleanupAuditLogs()
		case <-s.stopCh:
			return
		}
	}
}

func (s *Server) cleanupAuditLogs() {
	cutoff := time.Now().UTC().AddDate(0, 0, -s.config.Audit.RetentionDays)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n, err := s.store.CleanupOldAuditLogs(ctx, cutoff)
	if err != nil {
		log.Printf("audit cleanup failed: %v", err)
		return
	}
	if n > 0 {
		log.Printf("audit cleanup: removed %d log(s) older than %d days", n, s.config.Audit.RetentionDays)
	}
}

// runRefreshTokenCleanup periodically removes expired refresh tokens from the store.
func (s *Server) runRefreshTokenCleanup() {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := s.store.CleanupExpiredRefreshTokens(context.Background()); err != nil {
				log.Printf("refresh token cleanup failed: %v", err)
			}
		case <-s.stopCh:
			return
		}
	}
}

// runDisconnectChecker periodically checks for and marks disconnected connectors.
func (s *Server) runDisconnectChecker() {
	ticker := time.NewTicker(DisconnectCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			s.connectorStore.MarkDisconnected()
		case <-s.stopCh:
			return
		}
	}
}

func (s *Server) waitForShutdown(errCh chan error) error {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return err
	case sig := <-sigCh:
		log.Printf("Received signal %v, shutting down...", sig)
		return s.shutdown()
	}
}

func (s *Server) shutdown() error {
	// Signal disconnect checker to stop
	close(s.stopCh)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Gracefully stop gRPC server (with deadline to avoid stuck streams)
	gracefulStopWithTimeout(s.grpcServer, 15*time.Second)
	log.Println("gRPC server stopped")

	// Gracefully shutdown HTTP server
	if err := s.httpServer.Shutdown(ctx); err != nil {
		return fmt.Errorf("HTTP server shutdown error: %w", err)
	}
	log.Println("HTTP server stopped")

	// Let in-flight notifications finish before the process exits.
	if s.notifier != nil {
		s.notifier.Flush()
	}

	// Close database
	if s.store != nil {
		s.store.Close()
	}

	return nil
}
