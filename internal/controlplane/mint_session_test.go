package controlplane

import (
	"context"
	"testing"

	"github.com/why-xn/kbridge/internal/auth"
)

// mintSession issues a session JWT for c, first creating its account when
// none has c.UserID: every request checks that the account still exists.
func mintSession(t testing.TB, s Store, jm *auth.JWTManager, c *auth.UserClaims) (string, error) {
	t.Helper()
	if u, _ := s.GetUserByID(context.Background(), c.UserID); u == nil {
		u = &User{ID: c.UserID, Email: c.Email, Name: c.Email, PasswordHash: "h", IsActive: true, IsAdmin: c.IsAdmin}
		if err := s.CreateUser(context.Background(), u); err != nil {
			t.Fatalf("seeding session user %s: %v", c.Email, err)
		}
	}
	return jm.GenerateAccessToken(c)
}
