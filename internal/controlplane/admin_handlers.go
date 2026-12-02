package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/internal/auth"
)

// connectorTokenPrefixLen is how many leading characters of a token are stored
// in plaintext for identification in listings.
const connectorTokenPrefixLen = 13

// ClusterStatusPending marks a cluster that has been provisioned (e.g. via an
// connector token) but whose connector has not yet registered.
const ClusterStatusPending = "pending"

// AdminHandlers provides HTTP handlers for admin operations.
type AdminHandlers struct {
	store      Store
	pepper     string
	connectors *ConnectorStore
	policy     *PolicyEngine
}

// SetPolicy gives the users list the RBAC policy; nil leaves roles out.
func (h *AdminHandlers) SetPolicy(p *PolicyEngine) { h.policy = p }

// NewAdminHandlers creates a new AdminHandlers instance. pepper is the
// server-side secret used to HMAC connector tokens at rest; connectors is the live
// connector registry a token revocation drops connectors from.
func NewAdminHandlers(store Store, pepper string, connectors *ConnectorStore) *AdminHandlers {
	return &AdminHandlers{store: store, pepper: pepper, connectors: connectors}
}

type createConnectorTokenRequest struct {
	ClusterName   string `json:"cluster_name" binding:"required"`
	Description   string `json:"description,omitempty"`
	ExpiresInDays int    `json:"expires_in_days,omitempty"`
}

// connectorTokenResponse is the metadata view of a token (never includes the secret).
type connectorTokenResponse struct {
	ID          string     `json:"id"`
	ClusterName string     `json:"cluster_name"`
	TokenPrefix string     `json:"token_prefix"`
	Description string     `json:"description,omitempty"`
	IsRevoked   bool       `json:"is_revoked"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// createConnectorTokenResponse includes the plaintext token, shown only once at creation.
type createConnectorTokenResponse struct {
	connectorTokenResponse
	Token string `json:"token"`
}

// HandleCreateConnectorToken generates a new connector token for a cluster, creating
// the cluster record if it does not yet exist. The plaintext token is returned
// once and never stored.
func (h *AdminHandlers) HandleCreateConnectorToken(c *gin.Context) {
	var req createConnectorTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	ctx := c.Request.Context()
	cluster, err := h.findOrCreateCluster(ctx, req.ClusterName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}

	plaintext, prefix, err := generateConnectorToken()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}

	var expiresAt *time.Time
	if req.ExpiresInDays > 0 {
		exp := time.Now().UTC().Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
		expiresAt = &exp
	}

	token := &ConnectorToken{
		ClusterID:   cluster.ID,
		TokenHash:   hashConnectorToken(h.pepper, plaintext),
		TokenPrefix: prefix,
		Description: req.Description,
		ExpiresAt:   expiresAt,
	}
	if err := h.store.CreateConnectorToken(ctx, token); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}

	c.JSON(http.StatusCreated, createConnectorTokenResponse{
		connectorTokenResponse: toConnectorTokenResponse(token, cluster.Name),
		Token:                  plaintext,
	})
}

// HandleListConnectorTokens lists connector tokens, optionally filtered by ?cluster=<name>.
func (h *AdminHandlers) HandleListConnectorTokens(c *gin.Context) {
	ctx := c.Request.Context()

	if name := c.Query("cluster"); name != "" {
		cluster, err := h.store.GetClusterByName(ctx, name)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}
		if cluster == nil {
			c.JSON(http.StatusOK, gin.H{"tokens": []connectorTokenResponse{}})
			return
		}
		tokens, err := h.store.ListConnectorTokensByCluster(ctx, cluster.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"tokens": toConnectorTokenResponses(tokens, cluster.Name)})
		return
	}

	clusters, err := h.store.ListClusters(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	out := []connectorTokenResponse{}
	for _, cluster := range clusters {
		tokens, err := h.store.ListConnectorTokensByCluster(ctx, cluster.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}
		out = append(out, toConnectorTokenResponses(tokens, cluster.Name)...)
	}
	c.JSON(http.StatusOK, gin.H{"tokens": out})
}

type createUserRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Name     string `json:"name" binding:"required"`
	Password string `json:"password" binding:"required"`
	IsActive *bool  `json:"is_active"`
}

type updateUserRequest struct {
	Name     *string `json:"name"`
	IsActive *bool   `json:"is_active"`
	Password *string `json:"password"`
}

type userView struct {
	*User
	Roles         *[]string        `json:"roles,omitempty"`  // nil (omitted) when RBAC is off
	Access        *[]AccessSummary `json:"access,omitempty"` // empty list when RBAC is on but nothing matches
	DefaultRole   bool             `json:"default_role"`
	LastCommand   string           `json:"last_command,omitempty"`
	LastCluster   string           `json:"last_cluster,omitempty"`
	LastCommandAt *time.Time       `json:"last_command_at,omitempty"`
	Denied7d      int              `json:"denied_7d"`
}

// HandleListUsers lists all users with their policy roles and recent activity.
func (h *AdminHandlers) HandleListUsers(c *gin.Context) {
	ctx := c.Request.Context()
	users, err := h.store.ListUsers(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	activity, err := h.store.UserActivity(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	names, err := h.clusterNames(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	out := make([]userView, 0, len(users))
	for _, u := range users {
		out = append(out, h.userView(u, activity[u.Email], names))
	}
	c.JSON(http.StatusOK, gin.H{"users": out})
}

func (h *AdminHandlers) clusterNames(ctx context.Context) ([]string, error) {
	clusters, err := h.store.ListClusters(ctx)
	names := make([]string, 0, len(clusters))
	for _, cl := range clusters {
		names = append(names, cl.Name)
	}
	return names, err
}

func (h *AdminHandlers) userView(u *User, a UserActivity, clusters []string) userView {
	v := userView{User: u, LastCommand: a.LastCommand, LastCluster: a.LastCluster, Denied7d: a.DeniedSince}
	if !a.LastCommandAt.IsZero() {
		v.LastCommandAt = &a.LastCommandAt
	}
	if h.policy == nil {
		return v
	}
	roles, isDefault := h.policy.RolesFor(u.Email)
	if roles == nil {
		roles = []string{}
	}
	access := h.policy.AccessFor(u.Email, clusters)
	v.Roles, v.Access, v.DefaultRole = &roles, &access, isDefault
	return v
}

// HandleCreateUser creates a new user with a hashed password.
func (h *AdminHandlers) HandleCreateUser(c *gin.Context) {
	var req createUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	ctx := c.Request.Context()
	if existing, _ := h.store.GetUserByEmail(ctx, req.Email); existing != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "email already in use"})
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}

	user := &User{
		Email:        req.Email,
		Name:         req.Name,
		PasswordHash: hash,
		IsActive:     req.IsActive == nil || *req.IsActive,
	}
	if err := h.store.CreateUser(ctx, user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	c.JSON(http.StatusCreated, user)
}

// HandleUpdateUser updates a user's name, active state, and/or password.
func (h *AdminHandlers) HandleUpdateUser(c *gin.Context) {
	var req updateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}

	ctx := c.Request.Context()
	user, err := h.store.GetUserByID(ctx, c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	if user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}

	if req.Name != nil {
		user.Name = *req.Name
	}
	if req.IsActive != nil {
		user.IsActive = *req.IsActive
	}
	if req.Password != nil {
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}
		user.PasswordHash = hash
	}

	if err := h.store.UpdateUser(ctx, user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	c.JSON(http.StatusOK, user)
}

// HandleDeleteUser deletes a user by ID.
func (h *AdminHandlers) HandleDeleteUser(c *gin.Context) {
	if err := h.store.DeleteUser(c.Request.Context(), c.Param("id")); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "user deleted"})
}

// defaultAuditPerPage and maxAuditPerPage bound audit query page sizes.
const (
	defaultAuditPerPage = 50
	maxAuditPerPage     = 200
)

// HandleListAuditLogs returns audit logs filtered by query parameters:
// user, cluster, status, from, to (RFC3339), page, per_page.
func (h *AdminHandlers) HandleListAuditLogs(c *gin.Context) {
	filter := AuditLogFilter{
		UserEmail:   c.Query("user"),
		ClusterName: c.Query("cluster"),
		Status:      c.Query("status"),
		Namespace:   c.Query("namespace"),
		Command:     c.Query("command"),
		Page:        atoiDefault(c.Query("page"), 1),
		PerPage:     clampPerPage(atoiDefault(c.Query("per_page"), defaultAuditPerPage)),
	}

	from, err := parseTimeParam(c.Query("from"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid 'from' timestamp (use RFC3339)"})
		return
	}
	to, err := parseTimeParam(c.Query("to"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid 'to' timestamp (use RFC3339)"})
		return
	}
	filter.From, filter.To = from, to

	logs, total, err := h.store.ListAuditLogs(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"logs":     logs,
		"total":    total,
		"page":     filter.Page,
		"per_page": filter.PerPage,
	})
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return def
	}
	return n
}

func clampPerPage(n int) int {
	if n > maxAuditPerPage {
		return maxAuditPerPage
	}
	return n
}

func parseTimeParam(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// HandleRevokeConnectorToken revokes a connector token by ID. Revocation is
// idempotent; an unknown ID is 404 so a mistyped one is not reported revoked.
func (h *AdminHandlers) HandleRevokeConnectorToken(c *gin.Context) {
	id := c.Param("id")
	err := h.store.RevokeConnectorToken(c.Request.Context(), id)
	if errors.Is(err, ErrConnectorTokenNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "token not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return
	}
	dropped := h.connectors.DropByToken(id)
	log.Printf("Connector token %s revoked: %d connected connector(s) dropped", id, len(dropped))
	c.JSON(http.StatusOK, gin.H{"message": "token revoked"})
}

func (h *AdminHandlers) findOrCreateCluster(ctx context.Context, name string) (*Cluster, error) {
	cluster, err := h.store.GetClusterByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if cluster != nil {
		return cluster, nil
	}
	cluster = &Cluster{Name: name, Status: ClusterStatusPending}
	if err := h.store.CreateCluster(ctx, cluster); err != nil {
		return nil, err
	}
	return cluster, nil
}

// generateConnectorToken returns a new plaintext token and its display prefix.
func generateConnectorToken() (plaintext, prefix string, err error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("generating token: %w", err)
	}
	plaintext = "kbc_" + hex.EncodeToString(b)
	return plaintext, plaintext[:connectorTokenPrefixLen], nil
}

func toConnectorTokenResponse(t *ConnectorToken, clusterName string) connectorTokenResponse {
	return connectorTokenResponse{
		ID:          t.ID,
		ClusterName: clusterName,
		TokenPrefix: t.TokenPrefix,
		Description: t.Description,
		IsRevoked:   t.IsRevoked,
		LastUsedAt:  t.LastUsedAt,
		ExpiresAt:   t.ExpiresAt,
		CreatedAt:   t.CreatedAt,
	}
}

func toConnectorTokenResponses(tokens []*ConnectorToken, clusterName string) []connectorTokenResponse {
	out := make([]connectorTokenResponse, 0, len(tokens))
	for _, t := range tokens {
		out = append(out, toConnectorTokenResponse(t, clusterName))
	}
	return out
}
