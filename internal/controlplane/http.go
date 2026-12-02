package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/internal/auth"
	"github.com/why-xn/kbridge/internal/kubeargs"
	"github.com/why-xn/kbridge/internal/policy"
	"github.com/why-xn/kbridge/internal/version"
)

// ClusterResponse represents a cluster in API responses.
type ClusterResponse struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// ExecRequest represents a command execution request.
type ExecRequest struct {
	Command   []string `json:"command" binding:"required"`
	Namespace string   `json:"namespace,omitempty"`
	Timeout   int      `json:"timeout,omitempty"` // seconds, default 30
	Stdin     string   `json:"stdin,omitempty"`   // optional stdin input for the command
	Reason    string   `json:"reason,omitempty"`  // justification, when a guardrail requires one

	// grantID is set by the server when an approved grant admitted the command.
	// It is deliberately not decoded from the request body: a client asserting
	// its own grant would defeat the approval.
	GrantID string `json:"-"`
	User    string `json:"-"` // set from verified JWT claims by authorizeExec, never from the body

	portForward bool // the port-forward route's own request: the one path that may run port-forward
	interactive bool // the interactive route's own request: the one path that may run attach
}

// ExecResponse represents a command execution response.
type ExecResponse struct {
	Output string `json:"output"` // kubectl's stdout
	// OutputBytes is kubectl's stdout again, base64 in JSON, when it is not
	// UTF-8: JSON text would replace those bytes. Older clients read Output.
	OutputBytes []byte `json:"output_bytes,omitempty"`
	Stderr      string `json:"stderr,omitempty"` // kubectl's stderr; a control plane before v0.4.0 merged it into output
	ExitCode    int32  `json:"exit_code"`
	Error       string `json:"error,omitempty"`
	Kind        string `json:"kind,omitempty"` // set only when the command did not run to its own end
}

// DefaultExecTimeout is the default timeout for command execution.
const DefaultExecTimeout = 30 * time.Second

// MaxExecTimeout is the maximum allowed timeout for command execution.
const MaxExecTimeout = 5 * time.Minute

// HTTPServer handles REST API requests from CLI clients.
type HTTPServer struct {
	router         *gin.Engine
	connectorStore *ConnectorStore
	commandQueue   *CommandQueue
	authHandlers   *AuthHandlers
	adminHandlers  *AdminHandlers
	grantHandlers  *GrantHandlers
	grants         *GrantService
	policy         *PolicyEngine
	audit          *AuditRecorder
	sessions       *SessionManager
	jwtManager     *auth.JWTManager
	loginLimiter   *loginLimiter
}

// NewHTTPServer creates a new HTTP server with configured routes.
func NewHTTPServer(connectorStore *ConnectorStore, cmdQueue *CommandQueue, ah *AuthHandlers, adminH *AdminHandlers, policy *PolicyEngine, audit *AuditRecorder, sessions *SessionManager, jm *auth.JWTManager, opts ...HTTPOption) *HTTPServer {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	// Disable Gin's default trusted-proxy behaviour so c.ClientIP() returns the
	// real socket IP rather than an attacker-controlled X-Forwarded-For value.
	router.SetTrustedProxies(nil) //nolint:errcheck
	router.Use(gin.Recovery())
	router.Use(accessLogMiddleware())

	s := &HTTPServer{
		router:         router,
		connectorStore: connectorStore,
		commandQueue:   cmdQueue,
		authHandlers:   ah,
		adminHandlers:  adminH,
		policy:         policy,
		audit:          audit,
		sessions:       sessions,
		jwtManager:     jm,
		loginLimiter:   newLoginLimiter(5.0/60.0, 5),
	}
	for _, opt := range opts {
		opt(s)
	}
	s.setupRoutes()
	return s
}

// HTTPOption configures optional server collaborators. Grants are optional so a
// deployment that does not use just-in-time access wires nothing extra, and so
// existing tests keep their call signature.
type HTTPOption func(*HTTPServer)

// WithGrants enables the just-in-time access endpoints and lets an approved
// grant admit a command that a require-approval guardrail would refuse.
func WithGrants(svc *GrantService, limits GrantsConfig) HTTPOption {
	return func(s *HTTPServer) {
		s.grants = svc
		s.grantHandlers = NewGrantHandlers(svc, limits)
	}
}

// userTokens is the user token sign-in, or nil when the server has no store.
// It returns the interface, not *UserTokens, so nil stays a nil interface.
func (s *HTTPServer) userTokens() auth.TokenAuthenticator {
	if s.adminHandlers == nil {
		return nil
	}
	return s.adminHandlers.tokens
}

// Handler returns the HTTP handler for the server.
func (s *HTTPServer) Handler() http.Handler {
	return s.router
}

func (s *HTTPServer) setupRoutes() {
	s.router.GET("/health", s.handleHealth)

	// Auth routes (no auth required for login/refresh)
	if s.authHandlers != nil {
		authGroup := s.router.Group("/auth", noStore)
		authGroup.Use(loginRateLimitMiddleware(s.loginLimiter))
		authGroup.Use(bodyLimitMiddleware(1 << 20))
		{
			authGroup.POST("/login", s.authHandlers.HandleLogin)
			authGroup.POST("/refresh", s.authHandlers.HandleRefresh)
		}
	}

	// Protected API routes
	api := s.router.Group("/api/v1", noStore)
	if s.jwtManager != nil {
		api.Use(auth.AuthMiddleware(s.jwtManager, s.userTokens()))
	}
	{
		api.GET("/clusters", s.handleListClusters)
		api.POST("/clusters/:name/exec", bodyLimitMiddleware(1<<20), s.handleExecCommand)
		if s.sessions != nil {
			api.POST("/clusters/:name/stream", bodyLimitMiddleware(1<<20), s.handleStreamCommand)
			api.POST("/clusters/:name/exec/attach", s.handleExecAttach)
			api.POST("/clusters/:name/port-forward", s.handlePortForward)
		}

		// Just-in-time access: anyone may ask, only admins may decide.
		if s.grantHandlers != nil {
			api.POST("/grants", bodyLimitMiddleware(1<<20), s.grantHandlers.HandleRequestGrant)
			api.GET("/grants", s.grantHandlers.HandleListMyGrants)
		}

		// Auth routes that require authentication
		if s.authHandlers != nil {
			api.POST("/auth/logout", bodyLimitMiddleware(1<<20), s.authHandlers.HandleLogout)
			api.POST("/auth/change-password", bodyLimitMiddleware(1<<20), s.authHandlers.HandleChangePassword)
		}
		if s.adminHandlers != nil {
			api.GET("/me", s.adminHandlers.HandleMe)
		}

		// Admin routes require the admin account.
		if s.adminHandlers != nil {
			admin := api.Group("/admin")
			if s.jwtManager != nil {
				admin.Use(auth.AdminRequired())
			}
			admin.Use(bodyLimitMiddleware(1 << 20))
			{
				admin.POST("/connector-tokens", s.adminHandlers.HandleCreateConnectorToken)
				admin.GET("/connector-tokens", s.adminHandlers.HandleListConnectorTokens)
				admin.DELETE("/connector-tokens/:id", s.adminHandlers.HandleRevokeConnectorToken)

				admin.GET("/users", s.adminHandlers.HandleListUsers)
				admin.POST("/users", s.adminHandlers.HandleCreateUser)
				admin.PUT("/users/:id", s.adminHandlers.HandleUpdateUser)
				admin.DELETE("/users/:id", s.adminHandlers.HandleDeleteUser)
				admin.POST("/users/:id/token", s.adminHandlers.HandleRotateUserToken)
				admin.DELETE("/users/:id/token", s.adminHandlers.HandleRevokeUserToken)

				admin.GET("/audit", s.adminHandlers.HandleListAuditLogs)

				if s.grantHandlers != nil {
					admin.GET("/grants", s.grantHandlers.HandleListGrants)
					admin.POST("/grants/:id/approve", s.grantHandlers.HandleApproveGrant)
					admin.POST("/grants/:id/deny", s.grantHandlers.HandleDenyGrant)
					admin.DELETE("/grants/:id", s.grantHandlers.HandleRevokeGrant)
				}
				admin.GET("/rbac/status", s.handleRBACStatus)
				admin.GET("/policy", func(c *gin.Context) { c.JSON(http.StatusOK, s.policy.View()) })

				admin.GET("/clusters", s.handleAdminClusters)
			}
		}
	}
}

// handleHealth returns the health status and the release tag, which the
// console's sign-in page shows.
func (s *HTTPServer) handleHealth(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":  "healthy",
		"version": version.Version,
	})
}

// handleListClusters returns every known cluster, sorted by name.
func (s *HTTPServer) handleListClusters(c *gin.Context) {
	statuses, err := s.clusterStatuses(c.Request.Context())
	if err != nil {
		log.Printf("listing clusters: %v", err)
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	clusters := make([]ClusterResponse, 0, len(statuses))
	for name, status := range statuses {
		clusters = append(clusters, ClusterResponse{Name: name, Status: status})
	}
	slices.SortFunc(clusters, func(a, b ClusterResponse) int { return strings.Compare(a.Name, b.Name) })
	c.JSON(http.StatusOK, gin.H{"clusters": clusters})
}

// AdminCluster is a cluster as the admin console sees it. A disconnected
// cluster that never connected is waiting for its connector's first registration.
type AdminCluster struct {
	Name          string     `json:"name"`
	Status        string     `json:"status"`
	LastHeartbeat *time.Time `json:"last_heartbeat"`
	EverConnected bool       `json:"ever_connected"`
	// TokenRevoked is set while the cluster is down because its connector's
	// token was revoked; LastHeartbeat is then that connector's last one.
	TokenRevoked bool      `json:"token_revoked,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// handleAdminClusters lists every known cluster with its connector's last
// heartbeat and whether a connector ever connected, sorted by name.
func (s *HTTPServer) handleAdminClusters(c *gin.Context) {
	ctx := c.Request.Context()
	statuses, err := s.clusterStatuses(ctx)
	if err != nil {
		log.Printf("listing admin clusters: %v", err)
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	persisted, err := s.adminHandlers.store.ListClusters(ctx)
	if err != nil {
		log.Printf("listing admin clusters: %v", err)
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"clusters": s.adminClusters(statuses, persisted)})
}

// adminClusters joins each cluster's status with its persisted record and
// its connector's last heartbeat, sorted by name.
func (s *HTTPServer) adminClusters(statuses map[string]string, persisted []*Cluster) []AdminCluster {
	byName := make(map[string]*Cluster, len(persisted))
	for _, cl := range persisted {
		byName[cl.Name] = cl
	}
	clusters := make([]AdminCluster, 0, len(statuses))
	for name, status := range statuses {
		ac := AdminCluster{Name: name, Status: status}
		if cl := byName[name]; cl != nil {
			ac.EverConnected, ac.CreatedAt = cl.LastSeenAt != nil, cl.CreatedAt
		}
		if connector, ok := s.connectorStore.GetByClusterName(name); ok {
			ac.LastHeartbeat = &connector.LastSeen
		} else if seen, ok := s.connectorStore.RevokedHeartbeat(name); ok {
			ac.LastHeartbeat, ac.TokenRevoked = &seen, true
		}
		clusters = append(clusters, ac)
	}
	slices.SortFunc(clusters, func(a, b AdminCluster) int { return strings.Compare(a.Name, b.Name) })
	return clusters
}

// clusterStatuses maps each known cluster to its status. A persisted cluster
// (after a control plane restart, all of them until their connectors register
// again) or a revoked one is disconnected unless a connector is registered for
// it; the persisted status is not used, it is stale after a restart.
func (s *HTTPServer) clusterStatuses(ctx context.Context) (map[string]string, error) {
	statuses := make(map[string]string)
	if s.adminHandlers != nil {
		persisted, err := s.adminHandlers.store.ListClusters(ctx)
		if err != nil {
			return nil, err
		}
		for _, cl := range persisted {
			statuses[cl.Name] = ConnectorStatusDisconnected
		}
	}
	for _, name := range s.connectorStore.RevokedClusters() {
		statuses[name] = ConnectorStatusDisconnected
	}
	for _, connector := range s.connectorStore.List() {
		statuses[connector.ClusterName] = connector.Status
	}
	return statuses, nil
}

// connectedConnector returns the cluster's connector if it is connected, or answers
// 404 or 503. A known cluster without a registered connector (persisted, or its
// connector dropped by token revocation) is disconnected, as the clusters list
// shows it, not unknown; 404 is only for a name nobody knows. A 503 is audited
// as a failed attempt of req, so every command attempt is recorded.
func (s *HTTPServer) connectedConnector(c *gin.Context, clusterName string, req ExecRequest) (*ConnectorInfo, bool) {
	connector, exists := s.connectorStore.GetByClusterName(clusterName)
	if !exists {
		statuses, err := s.clusterStatuses(c.Request.Context())
		if err != nil {
			log.Printf("looking up cluster %s: %v", clusterName, err)
			respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
			return nil, false
		}
		if _, known := statuses[clusterName]; !known {
			respondError(c, http.StatusNotFound, KindClusterUnavailable, "cluster not found")
			return nil, false
		}
	}
	if !exists || connector.Status != ConnectorStatusConnected {
		s.recordExecAudit(c, clusterName, req, AuditStatusFailed, nil, nil, "connector is disconnected")
		respondError(c, http.StatusServiceUnavailable, KindClusterUnavailable, "cluster connector is disconnected")
		return nil, false
	}
	return connector, true
}

// handleExecCommand executes a kubectl command on a cluster.
func (s *HTTPServer) handleExecCommand(c *gin.Context) {
	clusterName := c.Param("name")

	// Parse request body
	var req ExecRequest
	if !bindJSON(c, &req) {
		return
	}

	// Validate command
	if len(req.Command) == 0 {
		respondError(c, http.StatusBadRequest, KindUsage, "command is required")
		return
	}

	connector, ok := s.connectedConnector(c, clusterName, req)
	if !ok {
		return
	}

	// Enforce RBAC before routing the command to the connector.
	if !requireImpersonation(c, connector) || !s.authorizeExec(c, connector, clusterName, &req) {
		return
	}

	// Determine timeout
	timeout := DefaultExecTimeout
	if req.Timeout > 0 {
		timeout = time.Duration(req.Timeout) * time.Second
		if timeout > MaxExecTimeout {
			timeout = MaxExecTimeout
		}
	}

	// Queue the command
	requestID, err := s.commandQueue.Enqueue(
		connector.ID,
		clusterName,
		req.User,
		req.Command,
		req.Namespace,
		int32(timeout.Seconds()),
		[]byte(req.Stdin),
	)
	if err != nil {
		log.Printf("Failed to queue command: %v", err)
		respondError(c, http.StatusInternalServerError, KindUnavailable, "failed to queue command")
		return
	}

	log.Printf("Queued command %s for cluster %s: %v", requestID, clusterName, req.Command)

	// Wait for result with timeout
	start := time.Now()
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout+5*time.Second)
	defer cancel()

	result, err := s.commandQueue.WaitForResult(ctx, requestID)

	// Clean up the command from queue
	defer s.commandQueue.Remove(requestID)

	if err != nil {
		// The connector stops its kubectl, so the command does not hold the cluster's
		// queue after nobody waits for it.
		s.sessions.CancelCommand(connector.ID, requestID)
		s.recordUnanswered(c, clusterName, req, err, timeout, time.Since(start).Milliseconds())
		return
	}

	if s.respondUnfinished(c, clusterName, req, result, timeout, time.Since(start).Milliseconds()) {
		return
	}
	s.recordExecResult(c, clusterName, req, result, time.Since(start).Milliseconds())

	// Build response
	response := ExecResponse{
		ExitCode: result.ExitCode,
	}

	// kubectl's stderr stays apart from its stdout, so -o json output parses.
	response.Output, response.Stderr = string(result.Stdout), string(result.Stderr)
	if !utf8.Valid(result.Stdout) {
		response.OutputBytes = result.Stdout
	}

	if result.ErrorMessage != "" {
		response.Error = result.ErrorMessage
		response.Kind = KindUnavailable
		if result.ConnectorGone {
			response.Kind = KindClusterUnavailable
		}
	}

	c.JSON(http.StatusOK, response)
}

// recordUnanswered audits and answers a one-shot command nobody waits for any
// more: its client went away (canceled), it outlived its timeout, or it never
// got a free slot on the connector within it (busy).
func (s *HTTPServer) recordUnanswered(c *gin.Context, cluster string, req ExecRequest, err error, timeout time.Duration, durationMs int64) {
	if errors.Is(c.Request.Context().Err(), context.Canceled) {
		s.recordExecAudit(c, cluster, req, AuditStatusCanceled, nil, &durationMs, "the client went away")
		return
	}
	msg := "command execution timed out"
	if errors.Is(err, ErrClusterBusy) {
		msg = fmt.Sprintf("the cluster is busy: it already runs %d commands and none ended within %s; try again shortly", maxRunningPerConnector, timeout)
	}
	log.Printf("Command on cluster %s: %s", cluster, msg)
	s.recordExecAudit(c, cluster, req, AuditStatusTimeout, nil, &durationMs, msg)
	respondError(c, http.StatusGatewayTimeout, KindTimeout, msg)
}

// respondUnfinished answers and audits a command the connector killed at its
// timeout (504) or whose request the window refused (403), and reports
// whether it did. Neither is a 200: a CLI that knows no kind still fails.
func (s *HTTPServer) respondUnfinished(c *gin.Context, cluster string, req ExecRequest, result *CommandResult, timeout time.Duration, durationMs int64) bool {
	exitCode := result.ExitCode
	switch {
	case result.TimedOut:
		msg := fmt.Sprintf("command timed out after %s", timeout)
		s.recordExecAudit(c, cluster, req, AuditStatusTimeout, &exitCode, &durationMs, msg)
		respondError(c, http.StatusGatewayTimeout, KindTimeout, msg)
	// A refused path that kubectl got past is not a failed command: the refused
	// request returned no data and kubectl decided it did not need it, so exit 0
	// is reported as the success it is.
	case result.RefusedReason != "" && exitCode != 0:
		s.recordExecAudit(c, cluster, req, AuditStatusRefused, &exitCode, &durationMs, result.RefusedReason)
		respondError(c, http.StatusForbidden, KindRefused, result.RefusedReason)
	default:
		return false
	}
	return true
}

// checkCommand refuses arguments the connector must not run, and replaces a
// stdin manifest with the objects kbridge read from it, so the policy below
// checks exactly what kubectl receives.
func checkCommand(req *ExecRequest) error {
	check := kubeargs.Check
	switch {
	case req.portForward:
		check = kubeargs.CheckPortForward
	case req.interactive:
		check = kubeargs.CheckInteractive
	}
	if err := check(req.Command); err != nil {
		return err
	}
	return forwardManifest(req)
}

// authorizeExec checks the requesting user's RBAC permissions for the command.
// It writes the appropriate error response and returns false when the request
// must be rejected. When no authorizer is configured it allows the request.
// On success it sets req.User from the verified claims, so the connector runs the
// command as that user.
func (s *HTTPServer) authorizeExec(c *gin.Context, connector *ConnectorInfo, clusterName string, req *ExecRequest) bool {
	err := checkCommand(req)
	if err == nil {
		err = reservedNamespace(connector, accessRequests(clusterName, *req))
	}
	if err != nil {
		s.recordExecAudit(c, clusterName, *req, AuditStatusRefused, nil, nil, err.Error())
		respondError(c, http.StatusForbidden, KindRefused, err.Error())
		return false
	}
	claims := auth.GetUserFromContext(c)
	if s.policy != nil && !s.policyAllows(c, clusterName, req, claims) {
		return false
	}
	if claims != nil {
		req.User = claims.Email
	}
	return true
}

// reservedNamespace refuses a check in a namespace the connector refuses every
// command in, with the connector's own message: no role can unblock it, so the
// policy must not answer first and send the user to an admin.
func reservedNamespace(connector *ConnectorInfo, checks []AccessRequest) error {
	for _, access := range checks {
		if slices.Contains(connector.ProtectedNamespaces, access.Namespace) {
			return fmt.Errorf("namespace %q is reserved for the kbridge connector", access.Namespace)
		}
	}
	return nil
}

// policyAllows enforces role rules, then guardrails and grants, for every access
// the command needs, writing the 401/403 response and the audit entry when it
// refuses. An accepted justification is written back into req so the caller
// audits it alongside the command.
func (s *HTTPServer) policyAllows(c *gin.Context, clusterName string, req *ExecRequest, claims *auth.UserClaims) bool {
	if claims == nil {
		respondError(c, http.StatusUnauthorized, KindUnauthenticated, "not authenticated")
		return false
	}
	checks := accessRequests(clusterName, *req)
	if msg := s.denial(claims.Email, checks); msg != "" {
		s.recordExecAudit(c, clusterName, *req, AuditStatusDenied, nil, nil, msg)
		respondError(c, http.StatusForbidden, KindDenied, msg)
		return false
	}
	for _, access := range checks {
		decision := s.policy.Evaluate(claims.Email, access, req.Reason)
		req.Reason = decision.Reason
		if decision.Allowed() || s.admitByGrant(c, req, claims.Email, access, decision) {
			continue
		}
		s.rejectExec(c, clusterName, *req, claims.Email, access, decision)
		return false
	}
	return true
}

// denial is the message for the first check the command names that the policy
// refuses, else for every manifest object it refuses; "" when all are allowed.
func (s *HTTPServer) denial(email string, checks []AccessRequest) string {
	var objects []AccessRequest
	for _, access := range checks {
		if s.policy.Allows(email, access) {
			continue
		}
		log.Printf("RBAC denied: user=%s cluster=%s verb=%s resource=%s namespace=%s",
			email, access.Cluster, access.Verb, access.Resource, access.Namespace)
		if !access.FromManifest {
			return access.DenialMessage(email) + s.plainNameHint(email, access)
		}
		objects = append(objects, access)
	}
	if len(objects) > 0 {
		return policy.ManifestDenial(objects, email)
	}
	return ""
}

// plainNameHint points a denied group-qualified name (deployments.apps) at the
// built-in plain name the role allows: rules match a name as written.
func (s *HTTPServer) plainNameHint(email string, access AccessRequest) string {
	short, _, dotted := strings.Cut(access.Resource, ".")
	plain, builtin := policy.BuiltinResource(short)
	if !dotted || !builtin {
		return ""
	}
	if access.Resource = plain; !s.policy.Allows(email, access) {
		return ""
	}
	return fmt.Sprintf(" (a rule matches a resource name as written: try %q)", plain)
}

// admitByGrant lets an approved, unexpired grant satisfy a require-approval
// guardrail. Whether one exists is dynamic state the policy file cannot see, so
// it is checked here rather than in the policy engine. The grant's own reason is
// carried onto the command's audit entry when the caller supplied none, so the
// record always says why the access was granted.
func (s *HTTPServer) admitByGrant(c *gin.Context, req *ExecRequest, email string, access AccessRequest, d PolicyDecision) bool {
	if d.Outcome != policy.OutcomeApprovalRequired || s.grants == nil {
		return false
	}
	g := s.grants.Covering(c.Request.Context(), email, access)
	if g == nil {
		return false
	}
	req.GrantID = g.ID
	if req.Reason == "" {
		req.Reason = g.Reason
	}
	return true
}

// rejectExec logs, audits, and responds to a command the policy refused.
func (s *HTTPServer) rejectExec(c *gin.Context, clusterName string, req ExecRequest, email string, access AccessRequest, d PolicyDecision) {
	log.Printf("policy %s: user=%s cluster=%s verb=%s resource=%s namespace=%s guardrail=%s",
		d.Outcome, email, clusterName, access.Verb, access.Resource, access.Namespace, d.Guardrail)
	s.recordExecAudit(c, clusterName, req, auditStatusFor(d), nil, nil, d.Message)
	c.JSON(http.StatusForbidden, execRejection(d))
}

// execRejection renders a refused decision as a response body. A guardrail is
// the policy refusing, so its kind is denied; the extra fields let the CLI tell
// "you may not do this" apart from "say why you are doing this", which it can
// act on by prompting for a reason.
func execRejection(d PolicyDecision) gin.H {
	body := gin.H{"error": d.Message, "kind": KindDenied}
	if d.Guardrail != "" {
		body["guardrail"] = d.Guardrail
	}
	if d.Outcome == policy.OutcomeReasonRequired {
		body["reason_required"] = true
	}
	if d.Outcome == policy.OutcomeApprovalRequired {
		body["approval_required"] = true
	}
	return body
}

// auditStatusFor maps a policy decision to the audit status recorded for it.
func auditStatusFor(d PolicyDecision) string {
	if d.Outcome == policy.OutcomeDenied {
		return AuditStatusDenied
	}
	return AuditStatusBlocked
}

// recordExecAudit writes an audit entry for an exec attempt, attributing it to
// the authenticated user and client IP. A no-op when auditing is disabled.
func (s *HTTPServer) recordExecAudit(c *gin.Context, cluster string, req ExecRequest, status string, exitCode *int32, durationMs *int64, errMsg string) {
	if s.audit == nil {
		return
	}
	entry := &AuditLog{
		ClusterName:  cluster,
		Command:      strings.Join(req.Command, " "),
		Namespace:    parseAccessRequest(cluster, req.Command, req.Namespace).Namespace, // what was enforced, not the client's claim
		Status:       status,
		ExitCode:     exitCode,
		DurationMs:   durationMs,
		ErrorMessage: errMsg,
		ClientIP:     c.ClientIP(),
		Reason:       req.Reason,
		GrantID:      req.GrantID,
	}
	if claims := auth.GetUserFromContext(c); claims != nil {
		entry.UserID = claims.UserID
		entry.UserEmail = claims.Email
	}
	s.audit.Record(entry)
}

// recordExecResult audits a completed command, deriving success/failed from the
// exit code and any error message.
func (s *HTTPServer) recordExecResult(c *gin.Context, cluster string, req ExecRequest, result *CommandResult, durationMs int64) {
	status := AuditStatusSuccess
	if result.ExitCode != 0 || result.ErrorMessage != "" {
		status = AuditStatusFailed
	}
	exitCode := result.ExitCode
	s.recordExecAudit(c, cluster, req, status, &exitCode, &durationMs, result.ErrorMessage)
}

// handleStreamCommand streams a long-running kubectl command (logs -f, get -w)
// to the client over a chunked HTTP response.
func (s *HTTPServer) handleStreamCommand(c *gin.Context) {
	clusterName := c.Param("name")
	var req ExecRequest
	if !bindJSON(c, &req) {
		return
	}
	if len(req.Command) == 0 {
		respondError(c, http.StatusBadRequest, KindUsage, "command is required")
		return
	}
	req.Stdin = "" // a stream starts kubectl without stdin, so stdin must not shape the check
	connector, ok := s.connectedConnector(c, clusterName, req)
	if !ok {
		return
	}
	if !requireImpersonation(c, connector) || !s.authorizeExec(c, connector, clusterName, &req) {
		return
	}

	sess, err := s.sessions.Start(connector.ID, req.User, req.Command, req.Namespace)
	if err != nil {
		if err == ErrTooManyStreams {
			respondError(c, http.StatusTooManyRequests, KindUnavailable, "too many concurrent streams")
			return
		}
		respondError(c, http.StatusServiceUnavailable, KindClusterUnavailable, "streaming unavailable for this cluster")
		return
	}

	c.Header("Content-Type", "text/plain; charset=utf-8")
	c.Header("Trailer", exitCodeTrailer+", "+errorTrailer+", "+errorKindTrailer)
	c.Status(http.StatusOK)
	flusher, _ := c.Writer.(http.Flusher)
	start := time.Now()

	s.streamSessionToClient(c, sess, flusher)

	exitCode, errMsg := sess.Wait()
	c.Writer.Header().Set(exitCodeTrailer, strconv.Itoa(int(exitCode)))
	if errMsg != "" {
		c.Writer.Header().Set(errorTrailer, errMsg)
		c.Writer.Header().Set(errorKindTrailer, streamErrorKind(errMsg))
	}
	status := AuditStatusSuccess
	if c.Request.Context().Err() != nil {
		status = AuditStatusCanceled
	} else if exitCode != 0 || errMsg != "" {
		status = AuditStatusFailed
	}
	dur := time.Since(start).Milliseconds()
	ec := exitCode
	s.recordExecAudit(c, clusterName, req, status, &ec, &dur, errMsg)
}

// exitCodeTrailer reports the remote kubectl exit code once a stream ends.
const exitCodeTrailer = "X-Kbridge-Exit-Code"

// errorTrailer reports why a stream ended without a result (e.g. the connector
// went away), so the CLI can say so; older CLIs ignore it.
const errorTrailer = "X-Kbridge-Error"

// streamErrorKind classifies why a stream ended without a result.
func streamErrorKind(errMsg string) string {
	if errMsg == errConnectorDisconnected {
		return KindClusterUnavailable
	}
	return KindUnavailable
}

// streamSessionToClient copies session output to the response until the session
// ends or the client disconnects (which cancels the session).
func (s *HTTPServer) streamSessionToClient(c *gin.Context, sess *Session, flusher http.Flusher) {
	for {
		select {
		case <-c.Request.Context().Done():
			s.sessions.Cancel(sess.ID)
			return
		case chunk, ok := <-sess.Output:
			if !ok {
				return
			}
			c.Writer.Write(chunk.Data) //nolint:errcheck
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// accessLogMiddleware logs each HTTP request with method, path, status, latency,
// and client IP via slog.
func accessLogMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Skip kubelet liveness/readiness probes to avoid log spam.
		if c.Request.URL.Path == "/health" {
			c.Next()
			return
		}
		start := time.Now()
		c.Next()
		slog.Info("http request",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"latency_ms", time.Since(start).Milliseconds(),
			"client_ip", c.ClientIP(),
		)
	}
}

// bodyLimitMiddleware caps the request body size. /stream streams its response,
// but its request is one JSON command like /exec's.
// noStore keeps every response that may carry a session or a token out of
// browser and proxy caches, refusals included.
func noStore(c *gin.Context) { c.Header("Cache-Control", "no-store") }

func bodyLimitMiddleware(max int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, max)
		c.Next()
	}
}
