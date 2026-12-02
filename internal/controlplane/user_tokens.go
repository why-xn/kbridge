package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/why-xn/kbridge/internal/auth"
)

// User token limits.
const (
	UserTokenPrefix      = "kbu_"
	DefaultUserTokenDays = 30
	MaxUserTokenDays     = 365
	DefaultRotationGrace = 24 * time.Hour
	MaxRotationGrace     = 168 * time.Hour
)

// userTokenPrefixLen is how much of a token is stored and logged to identify it.
const userTokenPrefixLen = 8

var (
	// ErrUserTokenInvalid is the one error for every rejected user token, so a
	// caller learns nothing about why; the reason is logged instead.
	ErrUserTokenInvalid     = errors.New("invalid user token")
	ErrConnectorTokenAsUser = errors.New("this is a connector token: it connects a cluster and cannot be used to sign in")

	// ErrUserTokenRequest marks an issue, rotate or revoke the caller can fix;
	// ErrTokenUserNotFound one for a user that does not exist.
	ErrUserTokenRequest  = errors.New("invalid user token request")
	ErrTokenUserNotFound = errors.New("user not found")
)

// UserTokens issues, rotates, revokes and verifies the tokens that sign in
// user accounts whose SignIn is SignInToken.
type UserTokens struct {
	store  Store
	pepper string
	now    func() time.Time
}

// NewUserTokens creates UserTokens; pepper must match the one tokens were hashed with.
func NewUserTokens(store Store, pepper string) *UserTokens {
	return &UserTokens{store: store, pepper: pepper, now: time.Now}
}

// Issue creates a token for the user that expires in days (0 means the default).
func (t *UserTokens) Issue(ctx context.Context, userID string, days int) (string, *UserToken, error) {
	plaintext, tok, err := t.newToken(ctx, userID, days)
	if err != nil {
		return "", nil, err
	}
	if err := t.store.CreateUserToken(ctx, tok); err != nil {
		return "", nil, fmt.Errorf("issuing user token: %w", err)
	}
	return plaintext, tok, nil
}

// newToken checks the request and builds a token that is not yet stored.
func (t *UserTokens) newToken(ctx context.Context, userID string, days int) (string, *UserToken, error) {
	days, err := tokenDays(days)
	if err != nil {
		return "", nil, err
	}
	if err := t.checkTokenUser(ctx, userID); err != nil {
		return "", nil, err
	}
	plaintext, err := generateUserToken()
	if err != nil {
		return "", nil, err
	}
	return plaintext, &UserToken{
		UserID:      userID,
		TokenHash:   hashConnectorToken(t.pepper, plaintext),
		TokenPrefix: plaintext[:userTokenPrefixLen],
		// Whole seconds, as the store keeps it, so the response matches the list.
		ExpiresAt: t.now().UTC().Truncate(time.Second).AddDate(0, 0, days),
	}, nil
}

// Rotate issues a new token and keeps the current one valid for grace, never
// past its own expiry. Any older retiring token ends at once, so at most one
// token is retiring. The store does it in one transaction.
func (t *UserTokens) Rotate(ctx context.Context, userID string, days int, grace time.Duration) (string, *UserToken, error) {
	if grace < 0 || grace > MaxRotationGrace {
		return "", nil, fmt.Errorf("%w: rotation grace must be between 0 and %d hours, got %s", ErrUserTokenRequest, int(MaxRotationGrace/time.Hour), grace)
	}
	plaintext, tok, err := t.newToken(ctx, userID, days)
	if err != nil {
		return "", nil, err
	}
	ends := func(all []*UserToken) map[string]time.Time { return t.retire(t.live(all), grace) }
	if err := t.store.RotateUserToken(ctx, tok, ends); err != nil {
		return "", nil, fmt.Errorf("rotating user token: %w", err)
	}
	return plaintext, tok, nil
}

// retire gives the newest live token the grace and ends the rest now.
func (t *UserTokens) retire(live []*UserToken, grace time.Duration) map[string]time.Time {
	now := t.now().UTC()
	ends := map[string]time.Time{}
	for i, old := range live {
		end := now
		if i == 0 {
			if !now.Add(grace).Before(old.ExpiresAt) {
				continue // its own expiry comes first: rotation never extends a token
			}
			end = now.Add(grace)
		}
		ends[old.ID] = end
	}
	return ends
}

// Revoke ends every token of the user at once.
func (t *UserTokens) Revoke(ctx context.Context, userID string) error {
	if err := t.checkTokenUser(ctx, userID); err != nil {
		return err
	}
	if err := t.store.RevokeUserTokens(ctx, userID, t.now().UTC()); err != nil {
		return fmt.Errorf("revoking user tokens: %w", err)
	}
	return nil
}

// Current returns the newest live token and, during a rotation's grace, the
// one being retired. Either is nil when there is none.
func (t *UserTokens) Current(ctx context.Context, userID string) (current, retiring *UserToken, err error) {
	live, err := t.liveTokens(ctx, userID)
	if err != nil {
		return nil, nil, err
	}
	if len(live) > 0 {
		current = live[0]
	}
	if len(live) > 1 {
		retiring = live[1]
	}
	return current, retiring, nil
}

// Authenticate returns the user a token signs in. Every rejection is
// ErrUserTokenInvalid, except a connector token, which gets its own message
// so the person who pasted the wrong token learns which one they hold.
func (t *UserTokens) Authenticate(ctx context.Context, plaintext string) (*User, error) {
	user, _, err := t.authenticate(ctx, plaintext)
	return user, err
}

func (t *UserTokens) authenticate(ctx context.Context, plaintext string) (*User, *UserToken, error) {
	hash := hashConnectorToken(t.pepper, plaintext)
	tok, err := t.store.GetUserTokenByHash(ctx, hash)
	if errors.Is(err, ErrUserTokenNotFound) {
		return nil, nil, t.notAUserToken(ctx, hash, plaintext)
	}
	if err != nil {
		return nil, nil, t.reject(logPrefix(plaintext), err.Error())
	}
	user, reason := t.tokenUser(ctx, tok)
	if reason != "" {
		return nil, nil, t.reject(tok.TokenPrefix, reason)
	}
	// Best-effort: a failed touch must not deny an otherwise valid token. At
	// most once a minute, so a busy token does not write on every request.
	if now := t.now().UTC(); tok.LastUsedAt == nil || now.Sub(*tok.LastUsedAt) >= time.Minute {
		_ = t.store.TouchUserToken(ctx, tok.ID, now)
	}
	return user, tok, nil
}

// AuthenticateToken signs in a user token for the HTTP middleware. A
// connector token is marked so its message reaches the caller; every other
// rejection stays the one generic error.
func (t *UserTokens) AuthenticateToken(ctx context.Context, token string) (*auth.UserClaims, error) {
	user, tok, err := t.authenticate(ctx, token)
	if errors.Is(err, ErrConnectorTokenAsUser) {
		return nil, &auth.WrongTokenKindError{Err: err}
	}
	if err != nil {
		return nil, err
	}
	return &auth.UserClaims{UserID: user.ID, Email: user.Email, Name: user.Name, IsAdmin: user.IsAdmin, TokenOnly: true, TokenExpiresAt: tok.ExpiresAt}, nil
}

// CheckSession refuses a session JWT whose account was deleted, disabled or
// made a token user since it was issued (after a restore, an id may name
// nobody), and takes the email and admin flag from the account as it is now.
func (t *UserTokens) CheckSession(ctx context.Context, c *auth.UserClaims) (*auth.UserClaims, error) {
	user, err := t.store.GetUserByID(ctx, c.UserID)
	reason := ""
	switch {
	case err != nil:
		reason = "loading user: " + err.Error()
	case user == nil:
		reason = "user deleted"
	case !user.IsActive:
		reason = "user inactive"
	case user.SignIn == SignInToken:
		reason = "user signs in with a token"
	}
	if err != nil {
		log.Printf("session check: %s, user=%q", reason, c.Email)
		return nil, auth.ErrSessionUnavailable
	}
	if reason != "" {
		log.Printf("session rejected: %s, user=%q", reason, c.Email)
		return nil, errors.New("session refused: " + reason)
	}
	out := *c
	out.Email, out.Name, out.IsAdmin = user.Email, user.Name, user.IsAdmin
	return &out, nil
}

// tokenUser checks the token and its user, returning the reason it is refused.
func (t *UserTokens) tokenUser(ctx context.Context, tok *UserToken) (*User, string) {
	if !t.isLive(tok) {
		return nil, "token expired or revoked"
	}
	user, err := t.store.GetUserByID(ctx, tok.UserID)
	switch {
	case err != nil:
		return nil, "loading user: " + err.Error()
	case user == nil:
		return nil, "user deleted"
	case user.IsAdmin:
		return nil, "user is the admin account"
	case !user.IsActive:
		return nil, "user inactive"
	case user.SignIn != SignInToken:
		return nil, "user signs in with a password"
	}
	return user, ""
}

func (t *UserTokens) notAUserToken(ctx context.Context, hash, plaintext string) error {
	connector, err := t.store.GetConnectorTokenByHash(ctx, hash)
	if err == nil && connector != nil {
		logRejected("connector token used to sign in", logPrefix(plaintext))
		return ErrConnectorTokenAsUser
	}
	return t.reject(logPrefix(plaintext), "unknown token")
}

func (t *UserTokens) reject(prefix, reason string) error {
	logRejected(reason, prefix)
	return ErrUserTokenInvalid
}

func logRejected(reason, prefix string) {
	if prefix == "" {
		log.Printf("user token rejected: %s", reason)
		return
	}
	log.Printf("user token rejected: %s, prefix=%s", reason, prefix)
}

// logPrefix is the part of a presented value that is safe to log: the first
// characters of a kbridge token, whose rest is random. Anything else may be a
// free-text bootstrap token or a pasted password, so none of it is logged, nor
// a value no longer than the prefix, since that would be all of it.
func logPrefix(plaintext string) string {
	if len(plaintext) <= userTokenPrefixLen {
		return ""
	}
	for _, p := range []string{UserTokenPrefix, "kbat_", "kbc_"} {
		if strings.HasPrefix(plaintext, p) {
			return plaintext[:userTokenPrefixLen]
		}
	}
	return ""
}

// checkTokenUser refuses to issue for anyone but an existing token user.
func (t *UserTokens) checkTokenUser(ctx context.Context, userID string) error {
	user, err := t.store.GetUserByID(ctx, userID)
	switch {
	case err != nil:
		return fmt.Errorf("loading user: %w", err)
	case user == nil:
		return fmt.Errorf("%w: %s", ErrTokenUserNotFound, userID)
	case user.IsAdmin:
		return fmt.Errorf("%w: the admin account signs in with a password, not a token", ErrUserTokenRequest)
	case user.SignIn != SignInToken:
		return fmt.Errorf("%w: user %s signs in with a password: create a token user for tokens", ErrUserTokenRequest, user.Email)
	}
	return nil
}

// liveTokens lists the user's unexpired, unrevoked tokens, newest first.
func (t *UserTokens) liveTokens(ctx context.Context, userID string) ([]*UserToken, error) {
	all, err := t.store.ListUserTokens(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("listing user tokens: %w", err)
	}
	return t.live(all), nil
}

// live keeps the tokens that are unexpired and unrevoked, in order.
func (t *UserTokens) live(all []*UserToken) []*UserToken {
	var live []*UserToken
	for _, tok := range all {
		if t.isLive(tok) {
			live = append(live, tok)
		}
	}
	return live
}

// isLive is true until the expiry instant: a token is dead at ExpiresAt.
func (t *UserTokens) isLive(tok *UserToken) bool {
	return tok.RevokedAt == nil && t.now().Before(tok.ExpiresAt)
}

func tokenDays(days int) (int, error) {
	if days == 0 {
		return DefaultUserTokenDays, nil
	}
	if days < 1 || days > MaxUserTokenDays {
		return 0, fmt.Errorf("%w: token expiry must be between 1 and %d days, got %d", ErrUserTokenRequest, MaxUserTokenDays, days)
	}
	return days, nil
}

// generateUserToken returns kbu_ and 32 random bytes in unpadded base64url.
func generateUserToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating user token: %w", err)
	}
	return UserTokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}
