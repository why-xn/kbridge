package controlplane

import (
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/internal/auth"
)

// meView is what the caller may know about their own account.
type meView struct {
	Email          string           `json:"email"`
	Name           string           `json:"name"`
	SignIn         string           `json:"sign_in"`
	Roles          *[]string        `json:"roles,omitempty"` // omitted when RBAC is off
	DefaultRole    bool             `json:"default_role"`
	Access         *[]AccessSummary `json:"access,omitempty"` // omitted when RBAC is off
	TokenExpiresAt *time.Time       `json:"token_expires_at,omitempty"`
}

// HandleMe returns the caller's own account, roles and access. The account
// comes from the verified claims only, never from the request.
func (h *AdminHandlers) HandleMe(c *gin.Context) {
	claims := auth.GetUserFromContext(c)
	if claims == nil {
		respondError(c, http.StatusUnauthorized, KindUnauthenticated, "unauthorized")
		return
	}
	ctx := c.Request.Context()
	user, err := h.store.GetUserByID(ctx, claims.UserID)
	if err == nil && user == nil {
		respondError(c, http.StatusNotFound, KindUsage, "user not found")
		return
	}
	v, err := h.meView(c, user, err)
	// The token that signed this request in, not the newest: during a
	// rotation's grace the caller may still hold the retiring one.
	if !claims.TokenExpiresAt.IsZero() {
		v.TokenExpiresAt = &claims.TokenExpiresAt
	}
	if err != nil {
		log.Printf("me for user %s: %v", claims.UserID, err)
		respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
		return
	}
	c.JSON(http.StatusOK, v)
}

func (h *AdminHandlers) meView(c *gin.Context, u *User, err error) (meView, error) {
	if err != nil {
		return meView{}, err
	}
	names, err := h.clusterNames(c.Request.Context())
	if err != nil {
		return meView{}, err
	}
	uv := h.userView(u, UserActivity{}, names)
	return meView{Email: u.Email, Name: u.Name, SignIn: u.SignIn, Roles: uv.Roles, DefaultRole: uv.DefaultRole, Access: uv.Access}, nil
}
