package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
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
	tokens     *UserTokens
	// seededAdmin is auth.admin_email: the account seeding creates, which
	// the API never deletes or disables.
	seededAdmin string
}

// SetPolicy gives the users list the RBAC policy; nil leaves roles out.
func (h *AdminHandlers) SetPolicy(p *PolicyEngine) { h.policy = p }

// SetSeededAdmin names the seeded admin account; "" when none is seeded.
func (h *AdminHandlers) SetSeededAdmin(email string) { h.seededAdmin = email }

// NewAdminHandlers creates a new AdminHandlers instance. pepper is the
// server-side secret used to HMAC connector tokens at rest; connectors is the live
// connector registry a token revocation drops connectors from.
func NewAdminHandlers(store Store, pepper string, connectors *ConnectorStore) *AdminHandlers {
	return &AdminHandlers{store: store, pepper: pepper, connectors: connectors, tokens: NewUserTokens(store, pepper)}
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

// MaxConnectorTokenDays caps a connector token's expiry well below where days in
// hours overflow a time.Duration.
const MaxConnectorTokenDays = 3650

// HandleCreateConnectorToken generates a new connector token for a cluster, creating
// the cluster record if it does not yet exist. The plaintext token is returned
// once and never stored.
func (h *AdminHandlers) HandleCreateConnectorToken(c *gin.Context) {
	var req createConnectorTokenRequest
	if !bindJSON(c, &req) {
		return
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > MaxConnectorTokenDays {
		respondError(c, http.StatusBadRequest, KindUsage, fmt.Sprintf("expires_in_days must be between 1 and %d days, or 0 or left out for a token that never expires", MaxConnectorTokenDays))
		return
	}

	ctx := c.Request.Context()
	cluster, err := h.findOrCreateCluster(ctx, req.ClusterName)
	if errors.Is(err, errClusterName) {
		respondError(c, http.StatusBadRequest, KindUsage, err.Error())
		return
	}
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}

	plaintext, prefix, err := generateConnectorToken()
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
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
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}

	log.Printf("connector token created: cluster=%q prefix=%s by=%q", cluster.Name, prefix, actor(c))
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
			respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
			return
		}
		if cluster == nil {
			c.JSON(http.StatusOK, gin.H{"tokens": []connectorTokenResponse{}})
			return
		}
		tokens, err := h.store.ListConnectorTokensByCluster(ctx, cluster.ID)
		if err != nil {
			respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
			return
		}
		c.JSON(http.StatusOK, gin.H{"tokens": toConnectorTokenResponses(tokens, cluster.Name)})
		return
	}

	clusters, err := h.store.ListClusters(ctx)
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	out := []connectorTokenResponse{}
	for _, cluster := range clusters {
		tokens, err := h.store.ListConnectorTokensByCluster(ctx, cluster.ID)
		if err != nil {
			respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
			return
		}
		out = append(out, toConnectorTokenResponses(tokens, cluster.Name)...)
	}
	c.JSON(http.StatusOK, gin.H{"tokens": out})
}

type createUserRequest struct {
	Email         string `json:"email"`
	Name          string `json:"name" binding:"required"`
	Password      string `json:"password"`
	IsActive      *bool  `json:"is_active"`
	Token         bool   `json:"token"`
	ExpiresInDays int    `json:"expires_in_days"`
}

// MinPasswordLength is the shortest password the API sets, on create, update
// and change-password.
const MinPasswordLength = 12

func checkPassword(password string) error {
	if len(password) < MinPasswordLength {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLength)
	}
	if strings.TrimSpace(password) == "" {
		return errors.New("password cannot be only spaces")
	}
	return nil
}

// normalEmail is the form an email is stored in: trimmed and lower-cased,
// so two spellings of one address are one account.
func normalEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// checkEmail accepts a bare address with a dotted domain, as name@example.com.
func checkEmail(email string) error {
	if len(email) > 254 { // the longest address mail allows; a longer one only breaks tables
		return errors.New("email must be at most 254 characters")
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email[strings.LastIndex(email, "@"):], ".") {
		return errors.New("email must look like name@example.com")
	}
	return nil
}

// unusablePasswordHash fills a token user's password column: it is not a
// bcrypt hash, so no password ever matches it.
const unusablePasswordHash = "!token-only"

// check refuses a bad email and a body that mixes the two ways of signing in.
func (r createUserRequest) check() error {
	if err := checkEmail(r.Email); err != nil {
		return err
	}
	switch {
	case r.Token && r.Password != "":
		return errors.New("a token user has no password: leave password out")
	case r.Token:
		_, err := tokenDays(r.ExpiresInDays)
		return err
	case r.ExpiresInDays != 0:
		return errors.New("expires_in_days applies only to a token user: add \"token\": true")
	}
	return checkPassword(r.Password)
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
	*tokenView
}

// tokenView is a token user's token state; it never carries the token.
type tokenView struct {
	TokenPrefix         string     `json:"token_prefix"`
	TokenExpiresAt      time.Time  `json:"token_expires_at"`
	TokenLastUsedAt     *time.Time `json:"token_last_used_at,omitempty"`
	TokenRevoked        bool       `json:"token_revoked"`
	RetiringTokenPrefix string     `json:"retiring_token_prefix,omitempty"`
	RetiringTokenEndsAt *time.Time `json:"retiring_token_ends_at,omitempty"`
}

// tokenViewFor describes the user's newest token and the retiring one, or
// nil for a password user or a token user with no token yet.
func (h *AdminHandlers) tokenViewFor(ctx context.Context, u *User) (*tokenView, error) {
	if u.SignIn != SignInToken {
		return nil, nil
	}
	all, err := h.store.ListUserTokens(ctx, u.ID)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	_, retiring, err := h.tokens.Current(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	newest := all[0]
	v := &tokenView{TokenPrefix: newest.TokenPrefix, TokenExpiresAt: newest.ExpiresAt,
		TokenLastUsedAt: newest.LastUsedAt, TokenRevoked: newest.RevokedAt != nil}
	if retiring != nil {
		v.RetiringTokenPrefix, v.RetiringTokenEndsAt = retiring.TokenPrefix, &retiring.ExpiresAt
	}
	return v, nil
}

// HandleListUsers lists all users with their policy roles and recent activity.
func (h *AdminHandlers) HandleListUsers(c *gin.Context) {
	ctx := c.Request.Context()
	users, err := h.store.ListUsers(ctx)
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	activity, err := h.store.UserActivity(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	names, err := h.clusterNames(ctx)
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	out, err := h.userViews(ctx, users, activity, names)
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"users": out})
}

func (h *AdminHandlers) userViews(ctx context.Context, users []*User, activity map[string]UserActivity, names []string) ([]userView, error) {
	out := make([]userView, 0, len(users))
	for _, u := range users {
		v := h.userView(u, activity[u.Email], names)
		tv, err := h.tokenViewFor(ctx, u)
		if err != nil {
			return nil, fmt.Errorf("reading tokens of %s: %w", u.Email, err)
		}
		v.tokenView = tv
		out = append(out, v)
	}
	return out, nil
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

// HandleCreateUser creates a password user, or a token user whose first
// token is returned once.
func (h *AdminHandlers) HandleCreateUser(c *gin.Context) {
	var req createUserRequest
	if !bindJSON(c, &req) {
		return
	}
	req.Email = normalEmail(req.Email)
	if err := req.check(); err != nil {
		respondError(c, http.StatusBadRequest, KindUsage, refusalText(err))
		return
	}
	ctx := c.Request.Context()
	if existing, _ := h.store.GetUserByEmail(ctx, req.Email); existing != nil {
		respondError(c, http.StatusConflict, KindUsage, "email already in use")
		return
	}
	user, err := h.newUser(req)
	if err == nil {
		err = h.store.CreateUser(ctx, user)
	}
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	log.Printf("user created: user=%q sign_in=%s by=%q", user.Email, user.SignIn, actor(c))
	if !req.Token {
		c.JSON(http.StatusCreated, user)
		return
	}
	h.issueFirstToken(c, user, req.ExpiresInDays)
}

func (h *AdminHandlers) newUser(req createUserRequest) (*User, error) {
	user := &User{Email: req.Email, Name: req.Name, IsActive: req.IsActive == nil || *req.IsActive,
		SignIn: SignInPassword, PasswordHash: unusablePasswordHash}
	if req.Token {
		user.SignIn = SignInToken
		return user, nil
	}
	hash, err := auth.HashPassword(req.Password)
	user.PasswordHash = hash
	return user, err
}

// createdTokenUser is the create response for a token user: the only time
// its first token is shown.
type createdTokenUser struct {
	*User
	Token          string    `json:"token"`
	TokenPrefix    string    `json:"token_prefix"`
	TokenExpiresAt time.Time `json:"token_expires_at"`
}

// issueFirstToken issues the new token user's token; on failure it removes
// the user, so a create either fully succeeds or leaves nothing.
func (h *AdminHandlers) issueFirstToken(c *gin.Context, user *User, days int) {
	ctx := c.Request.Context()
	plaintext, tok, err := h.tokens.Issue(ctx, user.ID, days)
	if err != nil {
		log.Printf("issuing first token for %s: %v", user.Email, err)
		_ = h.store.DeleteUser(ctx, user.ID)
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	log.Printf("user token created: user=%q prefix=%s by=%q", user.Email, tok.TokenPrefix, actor(c))
	c.JSON(http.StatusCreated, createdTokenUser{User: user, Token: plaintext, TokenPrefix: tok.TokenPrefix, TokenExpiresAt: tok.ExpiresAt})
}

type rotateUserTokenRequest struct {
	ExpiresInDays int  `json:"expires_in_days"`
	GraceHours    *int `json:"grace_hours"`
}

// grace converts grace_hours, checking the range before multiplying so a
// huge value cannot overflow into an allowed one.
func (r rotateUserTokenRequest) grace() (time.Duration, error) {
	if r.GraceHours == nil {
		return DefaultRotationGrace, nil
	}
	maxHours := int(MaxRotationGrace / time.Hour)
	if h := *r.GraceHours; h < 0 || h > maxHours {
		return 0, fmt.Errorf("grace_hours must be between 0 and %d, got %d", maxHours, h)
	}
	return time.Duration(*r.GraceHours) * time.Hour, nil
}

type rotatedUserToken struct {
	Token               string     `json:"token"`
	TokenPrefix         string     `json:"token_prefix"`
	ExpiresAt           time.Time  `json:"expires_at"`
	RetiringTokenPrefix string     `json:"retiring_token_prefix,omitempty"`
	RetiringTokenEndsAt *time.Time `json:"retiring_token_ends_at,omitempty"`
}

// HandleRotateUserToken issues a token user a new token; the current one
// keeps working for grace_hours. The new token is returned once.
func (h *AdminHandlers) HandleRotateUserToken(c *gin.Context) {
	var req rotateUserTokenRequest
	// Both fields are optional, so no body at all is {}: the defaults.
	if c.Request.ContentLength != 0 && !bindJSON(c, &req) {
		return
	}
	grace, err := req.grace()
	if err != nil {
		respondError(c, http.StatusBadRequest, KindUsage, err.Error())
		return
	}
	ctx := c.Request.Context()
	plaintext, tok, err := h.tokens.Rotate(ctx, c.Param("id"), req.ExpiresInDays, grace)
	var retiring *UserToken
	if err == nil {
		_, retiring, err = h.tokens.Current(ctx, c.Param("id"))
	}
	if err != nil {
		tokenRefusal(c, err)
		return
	}
	logRotated(c, h.userLabel(ctx, c.Param("id")), tok, retiring)
	c.JSON(http.StatusOK, rotatedResponse(plaintext, tok, retiring))
}

func logRotated(c *gin.Context, user string, tok, retiring *UserToken) {
	old := "retiring=none"
	if retiring != nil {
		old = fmt.Sprintf("retiring=%s retiring_ends=%s", retiring.TokenPrefix, retiring.ExpiresAt.UTC().Format(time.RFC3339))
	}
	log.Printf("user token rotated: user=%q prefix=%s %s by=%q", user, tok.TokenPrefix, old, actor(c))
}

// actor is the signed-in admin's email for the action log. Every value an
// admin supplies goes into a log line with %q, so a newline cannot forge one.
func actor(c *gin.Context) string {
	if claims := auth.GetUserFromContext(c); claims != nil {
		return claims.Email
	}
	return "unknown"
}

// userLabel names a user in the action log by email, or by id when the
// lookup fails.
func (h *AdminHandlers) userLabel(ctx context.Context, id string) string {
	if u, err := h.store.GetUserByID(ctx, id); err == nil && u != nil {
		return u.Email
	}
	return id
}

func rotatedResponse(plaintext string, tok, retiring *UserToken) rotatedUserToken {
	out := rotatedUserToken{Token: plaintext, TokenPrefix: tok.TokenPrefix, ExpiresAt: tok.ExpiresAt}
	if retiring != nil {
		out.RetiringTokenPrefix, out.RetiringTokenEndsAt = retiring.TokenPrefix, &retiring.ExpiresAt
	}
	return out
}

// HandleRevokeUserToken ends every token of a token user at once.
func (h *AdminHandlers) HandleRevokeUserToken(c *gin.Context) {
	ctx := c.Request.Context()
	if err := h.tokens.Revoke(ctx, c.Param("id")); err != nil {
		tokenRefusal(c, err)
		return
	}
	log.Printf("user token revoked: user=%q by=%q", h.userLabel(ctx, c.Param("id")), actor(c))
	c.Status(http.StatusNoContent)
}

// refusalText is a refusal's message without the sentinel's own words.
func refusalText(err error) string {
	return strings.TrimPrefix(err.Error(), ErrUserTokenRequest.Error()+": ")
}

// tokenRefusal maps a UserTokens error to its status.
func tokenRefusal(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrTokenUserNotFound):
		respondError(c, http.StatusNotFound, KindUsage, "user not found")
	case errors.Is(err, ErrUserTokenRequest):
		respondError(c, http.StatusBadRequest, KindUsage, refusalText(err))
	default:
		log.Printf("user token for user %s: %v", c.Param("id"), err)
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
	}
}

// HandleUpdateUser updates a user's name, active state, and/or password.
func (h *AdminHandlers) HandleUpdateUser(c *gin.Context) {
	var req updateUserRequest
	if !bindJSON(c, &req) {
		return
	}

	ctx := c.Request.Context()
	user, err := h.store.GetUserByID(ctx, c.Param("id"))
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	if user == nil {
		respondError(c, http.StatusNotFound, KindUsage, "user not found")
		return
	}

	if req.Name != nil {
		user.Name = *req.Name
	}
	if req.IsActive != nil && !*req.IsActive && h.refuseAdminRemoval(c, user) {
		return
	}
	if req.IsActive != nil {
		user.IsActive = *req.IsActive
	}
	if req.Password != nil && user.SignIn == SignInToken {
		respondError(c, http.StatusBadRequest, KindUsage, "a token-only user has no password; delete and recreate the user to change how it signs in")
		return
	}
	if req.Password != nil {
		if err := checkPassword(*req.Password); err != nil {
			respondError(c, http.StatusBadRequest, KindUsage, err.Error())
			return
		}
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
			return
		}
		user.PasswordHash = hash
	}

	if err := h.store.UpdateUser(ctx, user); err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	c.JSON(http.StatusOK, user)
}

// HandleDeleteUser deletes a user by ID.
func (h *AdminHandlers) HandleDeleteUser(c *gin.Context) {
	ctx := c.Request.Context()
	target, err := h.store.GetUserByID(ctx, c.Param("id"))
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	if target != nil && h.refuseAdminRemoval(c, target) {
		return
	}
	user := h.userLabel(ctx, c.Param("id"))
	if err := h.store.DeleteUser(ctx, c.Param("id")); err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	log.Printf("user deleted: user=%q by=%q", user, actor(c))
	c.JSON(http.StatusOK, gin.H{"message": "user deleted"})
}

// refuseAdminRemoval answers 409 when deleting or disabling u would lock
// admins out: u is the seeded admin, or the last active admin.
// shortcut: check-then-act, so two admins removing each other at the same
// instant can both pass; add a transaction if admins are ever created by API.
func (h *AdminHandlers) refuseAdminRemoval(c *gin.Context, u *User) bool {
	msg, err := h.adminRemovalRefusal(c.Request.Context(), u)
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return true
	}
	if msg != "" {
		respondError(c, http.StatusConflict, KindUsage, msg)
	}
	return msg != ""
}

func (h *AdminHandlers) adminRemovalRefusal(ctx context.Context, u *User) (string, error) {
	if h.seededAdmin != "" && strings.EqualFold(u.Email, h.seededAdmin) {
		return u.Email + " is the seeded admin account and cannot be deleted or disabled; change its password instead", nil
	}
	if !u.IsAdmin || !u.IsActive {
		return "", nil
	}
	users, err := h.store.ListUsers(ctx)
	if err != nil {
		return "", err
	}
	for _, o := range users {
		if o.ID != u.ID && o.IsAdmin && o.IsActive {
			return "", nil
		}
	}
	return u.Email + " is the last active admin account; deleting or disabling it would lock every admin out", nil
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
	if !auditStatuses[filter.Status] {
		respondError(c, http.StatusBadRequest, KindUsage, "status must be one of success, failed, denied, refused, blocked, timeout, canceled, grant-requested, grant-approved, grant-denied, grant-revoked")
		return
	}

	from, err := parseTimeParam(c.Query("from"))
	if err != nil {
		respondError(c, http.StatusBadRequest, KindUsage, "invalid 'from' timestamp (use RFC3339)")
		return
	}
	to, err := parseTimeParam(c.Query("to"))
	if err != nil {
		respondError(c, http.StatusBadRequest, KindUsage, "invalid 'to' timestamp (use RFC3339)")
		return
	}
	filter.From, filter.To = from, to

	logs, total, err := h.store.ListAuditLogs(c.Request.Context(), filter)
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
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
	ctx := c.Request.Context()
	what := h.connectorTokenLabel(ctx, id)
	err := h.store.RevokeConnectorToken(ctx, id)
	if errors.Is(err, ErrConnectorTokenNotFound) {
		respondError(c, http.StatusNotFound, KindUsage, "token not found")
		return
	}
	if err != nil {
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	dropped := h.connectors.DropByToken(id)
	log.Printf("connector token revoked: %s by=%q, %d connected connector(s) dropped", what, actor(c), len(dropped))
	c.JSON(http.StatusOK, gin.H{"message": "token revoked"})
}

// connectorTokenLabel names a connector token in the action log by cluster
// and prefix, or by id when it is not found.
// shortcut: scans every cluster's tokens, fine for an admin action; add a
// store lookup by id if clusters reach the thousands.
func (h *AdminHandlers) connectorTokenLabel(ctx context.Context, id string) string {
	clusters, _ := h.store.ListClusters(ctx)
	for _, cl := range clusters {
		tokens, _ := h.store.ListConnectorTokensByCluster(ctx, cl.ID)
		for _, t := range tokens {
			if t.ID == id {
				return fmt.Sprintf("cluster=%q prefix=%s", cl.Name, t.TokenPrefix)
			}
		}
	}
	return fmt.Sprintf("id=%q", id)
}

func (h *AdminHandlers) findOrCreateCluster(ctx context.Context, name string) (*Cluster, error) {
	cluster, err := h.store.GetClusterByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if cluster != nil {
		return cluster, nil
	}
	if !clusterNameRE.MatchString(name) {
		return nil, errClusterName
	}
	cluster = &Cluster{Name: name, Status: ClusterStatusPending}
	if err := h.store.CreateCluster(ctx, cluster); err != nil {
		return nil, err
	}
	return cluster, nil
}

// clusterNameRE is a DNS label: it goes into chart values, kubectl contexts
// and shell commands unquoted.
var clusterNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

var errClusterName = errors.New("cluster name must be 1-63 lowercase letters, digits and '-', starting and ending with a letter or digit, such as prod-us-east")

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
