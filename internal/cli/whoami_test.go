package cli

import (
	"strings"
	"testing"
)

func TestWhoami(t *testing.T) {
	me := `{"email":"ci@corp.com","name":"CI","sign_in":"token","roles":["developer"],"default_role":true,"access":[{"cluster":"staging","namespaces":["*"],"level":"read-write"}],"token_expires_at":"2026-12-31T10:00:00Z"}`
	_, out, _, _ := kbRun(t, map[string][2]string{"GET /api/v1/me": {"200", me}}, "whoami")
	for _, w := range []string{"ci@corp.com (CI)", "Signs in with: token (expires 2026-12-31 10:00 UTC)", "Roles: developer (default role)", "Access: cluster staging, namespaces *, read-write"} {
		if !strings.Contains(out, w) {
			t.Errorf("output missing %q:\n%s", w, out)
		}
	}
	_, out, _, _ = kbRun(t, map[string][2]string{"GET /api/v1/me": {"200", `{"email":"a@corp.com","name":"A","sign_in":"password"}`}}, "whoami")
	if !strings.Contains(out, "Signs in with: password") || strings.Contains(out, "Roles") {
		t.Errorf("password user output:\n%s", out)
	}
}

func TestWhoamiNeedsSignIn(t *testing.T) {
	resetFlags(rootCmd)
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(withSettings(settings{URL: "http://127.0.0.1:1"}))
	err := whoamiCmd.RunE(whoamiCmd, nil)
	if f, ok := err.(*failure); !ok || f.Kind != kindUnauthenticated {
		t.Errorf("err = %v, want unauthenticated failure", err)
	}
}
