package controlplane

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"
)

// tokenFixture is a store with one token user, a clock the test moves, and
// the UserTokens under test.
type tokenFixture struct {
	store *SQLiteStore
	ut    *UserTokens
	user  *User
	clock time.Time
}

func newTokenFixture(t *testing.T) *tokenFixture {
	t.Helper()
	f := &tokenFixture{store: newTestStore(t), clock: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	f.ut = NewUserTokens(f.store, testPepper)
	f.ut.now = func() time.Time { return f.clock }
	f.user = f.addUser(t, "bot@x.io", SignInToken, false)
	return f
}

func (f *tokenFixture) addUser(t *testing.T, email, signIn string, admin bool) *User {
	t.Helper()
	u := &User{Email: email, Name: "n", PasswordHash: "x", IsActive: true, IsAdmin: admin, SignIn: signIn}
	if err := f.store.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	return u
}

func (f *tokenFixture) issue(t *testing.T) string {
	t.Helper()
	pt, _, err := f.ut.Issue(context.Background(), f.user.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	return pt
}

func (f *tokenFixture) rotate(t *testing.T, grace time.Duration) string {
	t.Helper()
	pt, _, err := f.ut.Rotate(context.Background(), f.user.ID, 0, grace)
	if err != nil {
		t.Fatal(err)
	}
	return pt
}

func (f *tokenFixture) valid(pt string) bool {
	_, err := f.ut.Authenticate(context.Background(), pt)
	return err == nil
}

func TestIssue(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name     string
		user     func(f *tokenFixture, t *testing.T) *User
		days     int
		wantErr  bool
		wantDays int
	}{
		{"days 0 is 30", nil, 0, false, 30},
		{"days 365", nil, 365, false, 365},
		{"days 366 refused", nil, 366, true, 0},
		{"days -1 refused", nil, -1, true, 0},
		{"password user refused", func(f *tokenFixture, t *testing.T) *User {
			return f.addUser(t, "p@x.io", SignInPassword, false)
		}, 0, true, 0},
		{"admin account refused", func(f *tokenFixture, t *testing.T) *User {
			return f.addUser(t, "a@x.io", SignInToken, true)
		}, 0, true, 0},
		{"unknown user refused", func(f *tokenFixture, t *testing.T) *User {
			return &User{ID: "nope"}
		}, 0, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTokenFixture(t)
			u := f.user
			if tt.user != nil {
				u = tt.user(f, t)
			}
			pt, tok, err := f.ut.Issue(ctx, u.ID, tt.days)
			if tt.wantErr {
				if err == nil {
					t.Fatal("want error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(pt, UserTokenPrefix) || len(pt) != len(UserTokenPrefix)+43 {
				t.Errorf("plaintext %q: want kbu_ and 43 characters", pt)
			}
			stored, err := f.store.GetUserTokenByHash(ctx, hashConnectorToken(testPepper, pt))
			if err != nil || stored.ID != tok.ID {
				t.Fatalf("stored by hash: %+v, %v", stored, err)
			}
			if stored.TokenPrefix != pt[:8] || strings.Contains(stored.TokenHash, pt) {
				t.Errorf("stored prefix %q hash %q", stored.TokenPrefix, stored.TokenHash)
			}
			if want := f.clock.AddDate(0, 0, tt.wantDays); !stored.ExpiresAt.Equal(want) {
				t.Errorf("expires %v, want %v", stored.ExpiresAt, want)
			}
		})
	}
}

func TestRotate(t *testing.T) {
	ctx := context.Background()
	const grace = 24 * time.Hour
	tests := []struct {
		name string
		fn   func(t *testing.T, f *tokenFixture)
	}{
		{"old valid inside grace, invalid after", func(t *testing.T, f *tokenFixture) {
			old := f.issue(t)
			start := f.clock
			nw := f.rotate(t, grace)
			f.clock = start.Add(grace - time.Second)
			if !f.valid(old) || !f.valid(nw) {
				t.Fatal("old and new must both be valid inside the grace")
			}
			f.clock = start.Add(grace + time.Second)
			if f.valid(old) || !f.valid(nw) {
				t.Fatal("old must end after the grace, new must stay")
			}
		}},
		{"never outlives its own expiry", func(t *testing.T, f *tokenFixture) {
			old := f.issue(t)
			tok, _ := f.store.GetUserTokenByHash(ctx, hashConnectorToken(testPepper, old))
			_ = setUserTokenExpiry(ctx, f.store.db, tok.ID, f.clock.Add(time.Hour))
			start := f.clock
			f.rotate(t, grace)
			f.clock = start.Add(time.Hour + time.Second)
			if f.valid(old) {
				t.Fatal("old token outlived its own expiry")
			}
		}},
		{"rotating again inside the grace ends the first old token", func(t *testing.T, f *tokenFixture) {
			first := f.issue(t)
			second := f.rotate(t, grace)
			f.clock = f.clock.Add(time.Hour)
			third := f.rotate(t, grace)
			if f.valid(first) || !f.valid(second) || !f.valid(third) {
				t.Fatal("want first ended, second retiring, third current")
			}
			cur, ret, err := f.ut.Current(ctx, f.user.ID)
			if err != nil || cur.TokenPrefix != third[:8] || ret == nil || ret.TokenPrefix != second[:8] {
				t.Fatalf("current %+v retiring %+v, %v", cur, ret, err)
			}
		}},
		{"grace 0 ends the old token at once", func(t *testing.T, f *tokenFixture) {
			old := f.issue(t)
			f.rotate(t, 0)
			if f.valid(old) {
				t.Fatal("old token valid after grace 0")
			}
			if _, ret, _ := f.ut.Current(ctx, f.user.ID); ret != nil {
				t.Fatal("no retiring token after grace 0")
			}
		}},
		{"grace 169h refused", func(t *testing.T, f *tokenFixture) {
			old := f.issue(t)
			if _, _, err := f.ut.Rotate(ctx, f.user.ID, 0, 169*time.Hour); err == nil {
				t.Fatal("want error")
			}
			if !f.valid(old) {
				t.Fatal("a refused rotation must leave the token alone")
			}
		}},
		{"negative grace refused", func(t *testing.T, f *tokenFixture) {
			if _, _, err := f.ut.Rotate(ctx, f.user.ID, 0, -time.Second); err == nil {
				t.Fatal("want error")
			}
		}},
		{"expired token: rotate issues a new one, no retiring", func(t *testing.T, f *tokenFixture) {
			f.issue(t)
			f.clock = f.clock.AddDate(0, 0, 31)
			nw := f.rotate(t, grace)
			cur, ret, err := f.ut.Current(ctx, f.user.ID)
			if err != nil || cur == nil || cur.TokenPrefix != nw[:8] || ret != nil {
				t.Fatalf("current %+v retiring %+v, %v", cur, ret, err)
			}
		}},
		{"revoked token: rotate issues a new one, no retiring", func(t *testing.T, f *tokenFixture) {
			f.issue(t)
			if err := f.ut.Revoke(ctx, f.user.ID); err != nil {
				t.Fatal(err)
			}
			nw := f.rotate(t, grace)
			cur, ret, err := f.ut.Current(ctx, f.user.ID)
			if err != nil || cur == nil || cur.TokenPrefix != nw[:8] || ret != nil {
				t.Fatalf("current %+v retiring %+v, %v", cur, ret, err)
			}
		}},
		{"revoke ends every token at once", func(t *testing.T, f *tokenFixture) {
			old := f.issue(t)
			nw := f.rotate(t, grace)
			if err := f.ut.Revoke(ctx, f.user.ID); err != nil {
				t.Fatal(err)
			}
			if f.valid(old) || f.valid(nw) {
				t.Fatal("revoked tokens still valid")
			}
			if cur, ret, _ := f.ut.Current(ctx, f.user.ID); cur != nil || ret != nil {
				t.Fatal("revoked tokens reported by Current")
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.fn(t, newTokenFixture(t)) })
	}
}

func TestAuthenticate(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		setup   func(t *testing.T, f *tokenFixture) string
		wantErr error
	}{
		{"valid", func(t *testing.T, f *tokenFixture) string { return f.issue(t) }, nil},
		{"unknown", func(t *testing.T, f *tokenFixture) string { return "kbu_unknown" }, ErrUserTokenInvalid},
		{"expired", func(t *testing.T, f *tokenFixture) string {
			pt := f.issue(t)
			f.clock = f.clock.AddDate(0, 0, 31)
			return pt
		}, ErrUserTokenInvalid},
		{"one second past expiry", func(t *testing.T, f *tokenFixture) string {
			pt := f.issue(t)
			f.clock = f.clock.AddDate(0, 0, 30).Add(time.Second)
			return pt
		}, ErrUserTokenInvalid},
		{"revoked", func(t *testing.T, f *tokenFixture) string {
			pt := f.issue(t)
			_ = f.ut.Revoke(ctx, f.user.ID)
			return pt
		}, ErrUserTokenInvalid},
		{"user deleted", func(t *testing.T, f *tokenFixture) string {
			pt := f.issue(t)
			// Keep the token row so the missing user, not the missing row, is tested.
			_, _ = f.store.db.Exec(`PRAGMA foreign_keys = OFF; DELETE FROM users WHERE id = ?`, f.user.ID)
			return pt
		}, ErrUserTokenInvalid},
		{"user is admin", func(t *testing.T, f *tokenFixture) string {
			pt := f.issue(t)
			f.user.IsAdmin = true
			_ = f.store.UpdateUser(ctx, f.user)
			return pt
		}, ErrUserTokenInvalid},
		{"user inactive", func(t *testing.T, f *tokenFixture) string {
			pt := f.issue(t)
			f.user.IsActive = false
			_ = f.store.UpdateUser(ctx, f.user)
			return pt
		}, ErrUserTokenInvalid},
		{"kbat_ connector token", func(t *testing.T, f *tokenFixture) string {
			seedClusterToken(t, f.store, "prod", "kbat_0123456789abcdef", nil)
			return "kbat_0123456789abcdef"
		}, ErrConnectorTokenAsUser},
		{"connector token with any prefix", func(t *testing.T, f *tokenFixture) string {
			seedClusterToken(t, f.store, "prod", "kbu_looks-like-a-user-token", nil)
			return "kbu_looks-like-a-user-token"
		}, ErrConnectorTokenAsUser},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTokenFixture(t)
			pt := tt.setup(t, f)
			got, err := f.ut.Authenticate(ctx, pt)
			if err != tt.wantErr {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if got == nil || got.ID != f.user.ID {
				t.Fatalf("user = %+v", got)
			}
			tok, _ := f.store.GetUserTokenByHash(ctx, hashConnectorToken(testPepper, pt))
			if tok.LastUsedAt == nil || !tok.LastUsedAt.Equal(f.clock) {
				t.Errorf("last used = %v, want %v", tok.LastUsedAt, f.clock)
			}
		})
	}
}

// liveCount counts the user's tokens that would sign in now.
func (f *tokenFixture) liveCount(t *testing.T) int {
	t.Helper()
	all, err := f.store.ListUserTokens(context.Background(), f.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, tok := range all {
		if f.ut.isLive(tok) {
			n++
		}
	}
	return n
}

func TestRotate_FailureLeavesTokensUntouched(t *testing.T) {
	ctx := context.Background()
	f := newTokenFixture(t)
	held := f.issue(t)
	// Fail every expiry update, so the rotation fails after its insert.
	if _, err := f.store.db.Exec(`CREATE TRIGGER fail_retire BEFORE UPDATE OF expires_at ON user_tokens
		BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.ut.Rotate(ctx, f.user.ID, 0, 24*time.Hour); err == nil {
		t.Fatal("want the injected failure")
	}
	if all, _ := f.store.ListUserTokens(ctx, f.user.ID); len(all) != 1 {
		t.Fatalf("failed rotation left %d tokens, want the 1 held", len(all))
	}
	if _, err := f.store.db.Exec(`DROP TRIGGER fail_retire`); err != nil {
		t.Fatal(err)
	}
	nw := f.rotate(t, 24*time.Hour)
	f.clock = f.clock.Add(time.Hour)
	if !f.valid(held) || !f.valid(nw) {
		t.Fatal("retry must keep the held token for its grace, like a first rotation")
	}
	if n := f.liveCount(t); n != 2 {
		t.Fatalf("%d live tokens, want 2", n)
	}
}

// barrierStore makes the first two token listings wait for each other after reading,
// so two rotations that read outside one transaction read the same tokens.
type barrierStore struct {
	*SQLiteStore
	arrived chan struct{}
}

func (b *barrierStore) ListUserTokens(ctx context.Context, userID string) ([]*UserToken, error) {
	tokens, err := b.SQLiteStore.ListUserTokens(ctx, userID)
	select {
	case b.arrived <- struct{}{}:
		for len(b.arrived) < cap(b.arrived) {
			time.Sleep(time.Millisecond)
		}
	default:
	}
	return tokens, err
}

func TestRotate_ConcurrentLeavesAtMostTwoLive(t *testing.T) {
	ctx := context.Background()
	f := newTokenFixture(t)
	f.issue(t)
	f.ut.store = &barrierStore{SQLiteStore: f.store, arrived: make(chan struct{}, 2)}
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, _, err := f.ut.Rotate(ctx, f.user.ID, 0, 24*time.Hour)
			errs <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := f.liveCount(t); n > 2 {
		t.Fatalf("%d live tokens after two rotations, want at most 2", n)
	}
}

func TestRejectLogsOnlyASafePrefix(t *testing.T) {
	tests := []struct {
		name, want, never string
		setup             func(t *testing.T, f *tokenFixture) string
	}{
		{"free-text connector token", "", "dev-tok", func(t *testing.T, f *tokenFixture) string {
			seedClusterToken(t, f.store, "prod", "dev-token", nil)
			return "dev-token"
		}},
		{"pasted password", "", "hunter2h", func(t *testing.T, f *tokenFixture) string { return "hunter2hunter2" }},
		{"unknown kbu_ value", "prefix=kbu_unkn", "", func(t *testing.T, f *tokenFixture) string { return "kbu_unknown-value" }},
		{"kbat_ connector token", "prefix=kbat_012", "", func(t *testing.T, f *tokenFixture) string {
			seedClusterToken(t, f.store, "prod", "kbat_0123456789abcdef", nil)
			return "kbat_0123456789abcdef"
		}},
		{"found but expired: the stored prefix", "prefix=kbu_STOR", "", func(t *testing.T, f *tokenFixture) string {
			pt := f.issue(t)
			if _, err := f.store.db.Exec(`UPDATE user_tokens SET token_prefix = 'kbu_STOR'`); err != nil {
				t.Fatal(err)
			}
			f.clock = f.clock.AddDate(0, 0, 31)
			return pt
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTokenFixture(t)
			pt := tt.setup(t, f)
			var buf bytes.Buffer
			log.SetOutput(&buf)
			defer log.SetOutput(os.Stderr)
			_, _ = f.ut.Authenticate(context.Background(), pt)
			got := buf.String()
			if tt.want != "" && !strings.Contains(got, tt.want) {
				t.Errorf("log %q, want %q", got, tt.want)
			}
			if tt.want == "" && strings.Contains(got, "prefix=") {
				t.Errorf("log %q, want no prefix", got)
			}
			if tt.never != "" && strings.Contains(got, tt.never) {
				t.Errorf("log %q contains part of the presented value %q", got, tt.never)
			}
		})
	}
}

func TestAuthenticateTouchesAtMostOncePerMinute(t *testing.T) {
	ctx := context.Background()
	f := newTokenFixture(t)
	pt := f.issue(t)
	start := f.clock
	steps := []struct {
		after time.Duration
		want  time.Time
	}{
		{0, start},
		{30 * time.Second, start},
		{59 * time.Second, start},
		{61 * time.Second, start.Add(61 * time.Second)},
	}
	for _, s := range steps {
		f.clock = start.Add(s.after)
		if !f.valid(pt) {
			t.Fatal("token refused")
		}
		tok, _ := f.store.GetUserTokenByHash(ctx, hashConnectorToken(testPepper, pt))
		if tok.LastUsedAt == nil || !tok.LastUsedAt.Equal(s.want) {
			t.Errorf("after %s: last used %v, want %v", s.after, tok.LastUsedAt, s.want)
		}
	}
}

// TestNewTokenExpiryIsWholeSeconds: the create and rotate responses show the
// same expiry the store keeps and the list shows, not a nanosecond one.
func TestNewTokenExpiryIsWholeSeconds(t *testing.T) {
	f := newTokenFixture(t)
	f.clock = f.clock.Add(123456789 * time.Nanosecond)
	ctx := context.Background()
	_, issued, err := f.ut.Issue(ctx, f.user.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, rotated, err := f.ut.Rotate(ctx, f.user.ID, 0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := f.store.ListUserTokens(ctx, f.user.ID)
	for name, tok := range map[string]*UserToken{"issued": issued, "rotated": rotated} {
		if tok.ExpiresAt.Nanosecond() != 0 {
			t.Errorf("%s ExpiresAt %v has a fraction of a second", name, tok.ExpiresAt)
		}
	}
	if !stored[0].ExpiresAt.Equal(rotated.ExpiresAt) {
		t.Errorf("stored %v, returned %v", stored[0].ExpiresAt, rotated.ExpiresAt)
	}
}
