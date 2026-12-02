package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

const userContextKey = "user"

// abort answers status with the control plane's error shape. The kind values
// match the control plane's; auth cannot import it.
func abort(c *gin.Context, status int, kind, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"error": msg, "kind": kind})
}

// TokenAuthenticator signs in a user by a token that is not a JWT, and
// checks a JWT's account on every request: a JWT outlives a deleted or
// disabled account until it expires. It lives here, not with the store, so
// auth does not import the control plane.
type TokenAuthenticator interface {
	AuthenticateToken(ctx context.Context, token string) (*UserClaims, error)
	// CheckSession returns the claims as the account stands now, or an
	// error when the account is gone or disabled.
	CheckSession(ctx context.Context, claims *UserClaims) (*UserClaims, error)
}

// ErrSessionUnavailable is a session whose account could not be read: the
// request fails as unavailable, not as a sign-in the user must redo.
var ErrSessionUnavailable = errors.New("cannot read the session's account")

// WrongTokenKindError is a real token of a kind that cannot sign in. Its
// message is shown to the caller, so it names the kind and nothing more.
type WrongTokenKindError struct{ Err error }

func (e *WrongTokenKindError) Error() string { return e.Err.Error() }
func (e *WrongTokenKindError) Unwrap() error { return e.Err }

// AuthMiddleware signs in the Bearer token from the Authorization header: a
// JWT, or, when ta is set, any value that is not a JWT, such as a user token.
func AuthMiddleware(jm *JWTManager, ta TokenAuthenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		if header == "" {
			abort(c, http.StatusUnauthorized, "unauthenticated", "missing authorization header")
			return
		}

		token := strings.TrimPrefix(header, "Bearer ")
		if token == header {
			abort(c, http.StatusUnauthorized, "unauthenticated", "invalid authorization format")
			return
		}

		claims, err := authenticate(c.Request.Context(), jm, ta, token)
		var wrongKind *WrongTokenKindError
		if errors.As(err, &wrongKind) {
			abort(c, http.StatusUnauthorized, "unauthenticated", wrongKind.Error())
			return
		}
		if errors.Is(err, ErrSessionUnavailable) {
			abort(c, http.StatusInternalServerError, "unavailable", "internal error")
			return
		}
		if err != nil {
			// One body for every other reason, so a caller cannot tell why.
			abort(c, http.StatusUnauthorized, "unauthenticated", "invalid or expired token")
			return
		}

		c.Set(userContextKey, claims)
		c.Next()
	}
}

// authenticate tries the token as a JWT, then offers a value that does not
// parse as one to ta. An expired or forged JWT is never offered.
func authenticate(ctx context.Context, jm *JWTManager, ta TokenAuthenticator, token string) (*UserClaims, error) {
	claims, err := jm.ValidateAccessToken(token)
	if err == nil && ta != nil {
		return ta.CheckSession(ctx, claims)
	}
	if err == nil || ta == nil || !errors.Is(err, jwt.ErrTokenMalformed) {
		return claims, err
	}
	return ta.AuthenticateToken(ctx, token)
}

// AdminRequired checks that the authenticated user has the admin flag set.
func AdminRequired() gin.HandlerFunc {
	return func(c *gin.Context) {
		claims := GetUserFromContext(c)
		if claims == nil {
			abort(c, http.StatusUnauthorized, "unauthenticated", "not authenticated")
			return
		}
		// Belt and braces: a token user is never admin, but never trust that here.
		if claims.TokenOnly || !claims.IsAdmin {
			abort(c, http.StatusForbidden, "denied", "only the kbridge admin account can do this: sign in as it (auth.admin_email) with its password")
			return
		}
		c.Next()
	}
}

// GetUserFromContext retrieves the UserClaims from the Gin context.
func GetUserFromContext(c *gin.Context) *UserClaims {
	val, exists := c.Get(userContextKey)
	if !exists {
		return nil
	}
	claims, ok := val.(*UserClaims)
	if !ok {
		return nil
	}
	return claims
}
