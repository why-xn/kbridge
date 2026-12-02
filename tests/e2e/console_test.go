//go:build e2e
// +build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestConsole covers the admin console and the API calls it makes, against the
// real control plane and connector.
func TestConsole(t *testing.T) {
	base := *controlPlaneURL

	t.Run("serves / with a strict CSP", func(t *testing.T) {
		resp, err := http.Get(base + "/")
		if err != nil {
			t.Fatalf("GET /: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("want 200, got %d", resp.StatusCode)
		}
		if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
			t.Errorf("missing CSP, got %q", csp)
		}
	})

	t.Run("serves an asset", func(t *testing.T) {
		resp, err := http.Get(base + "/assets/app.js")
		if err != nil {
			t.Fatalf("GET /assets/app.js: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("want 200, got %d", resp.StatusCode)
		}
	})

	t.Run("clusters lists the connected e2e cluster", func(t *testing.T) {
		body, code := httpGetAuth(t, base+"/api/v1/admin/clusters", authToken)
		if code != http.StatusOK {
			t.Fatalf("want 200, got %d: %s", code, body)
		}
		var resp struct {
			Clusters []struct {
				Name          string  `json:"name"`
				Status        string  `json:"status"`
				LastHeartbeat *string `json:"last_heartbeat"`
				EverConnected bool    `json:"ever_connected"`
			} `json:"clusters"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("parse: %v", err)
		}
		for _, c := range resp.Clusters {
			if c.Name != *clusterName {
				continue
			}
			if c.Status != "connected" || !c.EverConnected || c.LastHeartbeat == nil {
				t.Errorf("want connected, ever_connected, heartbeat set; got %+v", c)
			}
			return
		}
		t.Fatalf("cluster %q not listed: %s", *clusterName, body)
	})

	t.Run("users carries roles", func(t *testing.T) {
		body, code := httpGetAuth(t, base+"/api/v1/admin/users", authToken)
		if code != http.StatusOK {
			t.Fatalf("want 200, got %d: %s", code, body)
		}
		var resp struct {
			Users []struct {
				Email string   `json:"email"`
				Roles []string `json:"roles"`
			} `json:"users"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("parse: %v", err)
		}
		for _, u := range resp.Users {
			if u.Email == "admin@e2e.test" {
				if len(u.Roles) != 1 || u.Roles[0] != "admin" {
					t.Errorf("want roles [admin], got %v", u.Roles)
				}
				return
			}
		}
		t.Fatalf("admin@e2e.test not listed: %s", body)
	})

	t.Run("audit filters by namespace and command", func(t *testing.T) {
		_, code := httpPostAuth(t, fmt.Sprintf("%s/api/v1/clusters/%s/exec", base, *clusterName), authToken,
			map[string]any{"command": []string{"get", "pods"}}) // no -n: recorded as the enforced default
		if code != http.StatusOK {
			t.Fatalf("exec: want 200, got %d", code)
		}
		body, code := httpGetAuth(t, base+"/api/v1/admin/audit?namespace=default&command=GET", authToken)
		if code != http.StatusOK {
			t.Fatalf("want 200, got %d: %s", code, body)
		}
		var resp struct {
			Logs []struct {
				Namespace string `json:"namespace"`
				Command   string `json:"command"`
			} `json:"logs"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("parse: %v", err)
		}
		if len(resp.Logs) == 0 {
			t.Fatal("want at least one matching entry")
		}
		for _, l := range resp.Logs {
			if l.Namespace != "default" || !strings.Contains(strings.ToLower(l.Command), "get") {
				t.Errorf("row does not match both filters: %+v", l)
			}
		}
	})

	t.Run("token user: create, rotate, revoke", consoleTokenUser)
	t.Run("connector token: create and revoke", consoleConnectorToken)
	t.Run("roles lists the policy", consoleRoles)
	t.Run("a non-admin cannot use the console", consoleNonAdmin)
}

// consoleTokenUser makes the calls the Users screen makes for a token user.
func consoleTokenUser(t *testing.T) {
	usersURL := *controlPlaneURL + "/api/v1/admin/users"
	email := fmt.Sprintf("console-bot-%d@e2e.test", time.Now().UnixNano())
	body, code := doJSON(t, http.MethodPost, usersURL, authToken,
		map[string]any{"email": email, "name": "Console bot", "token": true, "expires_in_days": 7})
	if code != http.StatusCreated {
		t.Fatalf("create: want 201, got %d %s", code, body)
	}
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &created); err != nil || !strings.HasPrefix(created.Token, "kbu_") {
		t.Fatalf("create: want a kbu_ token, got %v %s", err, body)
	}
	defer doJSON(t, http.MethodDelete, usersURL+"/"+created.ID, authToken, nil)
	// The cluster grants a new user nothing until the connector's next binding sync.
	if !poll(syncWait, func() bool { return tokenRunsGetPods(t, created.Token) }) {
		t.Fatalf("the new token cannot run kb get pods after %s", syncWait)
	}
	tokenURL := usersURL + "/" + created.ID + "/token"
	body, code = doJSON(t, http.MethodPost, tokenURL, authToken, map[string]any{"expires_in_days": 30, "grace_hours": 24})
	var rotated struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &rotated); code != http.StatusOK || err != nil || !strings.HasPrefix(rotated.Token, "kbu_") {
		t.Fatalf("rotate: want 200 and a kbu_ token, got %d %s", code, body)
	}
	if !tokenRunsGetPods(t, created.Token) || !tokenRunsGetPods(t, rotated.Token) {
		t.Fatal("after rotate both tokens must work")
	}
	if body, code = doJSON(t, http.MethodDelete, tokenURL, authToken, nil); code != http.StatusNoContent {
		t.Fatalf("revoke: want 204, got %d %s", code, body)
	}
	if tokenRunsGetPods(t, created.Token) || tokenRunsGetPods(t, rotated.Token) {
		t.Fatal("after revoke neither token may work")
	}
}

// tokenRunsGetPods runs kb get pods with token the way the token dialog
// tells the user to: from the environment.
func tokenRunsGetPods(t *testing.T, token string) bool {
	t.Helper()
	_, _, code := runCLIWithEnv(t, map[string]string{
		"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": token, "KBRIDGE_CLUSTER": *clusterName,
	}, "get", "pods")
	return code == 0
}

// consoleConnectorToken makes the calls the Connector Tokens screen makes.
func consoleConnectorToken(t *testing.T) {
	tokensURL := *controlPlaneURL + "/api/v1/admin/connector-tokens"
	cluster := fmt.Sprintf("e2e-console-%d", time.Now().Unix())
	body, code := doJSON(t, http.MethodPost, tokensURL, authToken,
		map[string]any{"cluster_name": cluster, "description": "console e2e", "expires_in_days": 90})
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &created); code != http.StatusCreated || err != nil || created.Token == "" {
		t.Fatalf("create: want 201 and a token, got %d %s", code, body)
	}
	if body, code = doJSON(t, http.MethodDelete, tokensURL+"/"+created.ID, authToken, nil); code != http.StatusOK {
		t.Fatalf("revoke: want 200, got %d %s", code, body)
	}
	body, _ = httpGetAuth(t, tokensURL+"?cluster="+cluster, authToken)
	if !strings.Contains(string(body), `"is_revoked":true`) {
		t.Errorf("want the token listed as revoked, got %s", body)
	}
}

// consoleRoles reads the policy as the Roles screen does.
func consoleRoles(t *testing.T) {
	body, code := httpGetAuth(t, *controlPlaneURL+"/api/v1/admin/policy", authToken)
	if code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", code, body)
	}
	var p struct {
		Default string `json:"default"`
		Roles   []struct {
			Name  string           `json:"name"`
			Rules []map[string]any `json:"rules"`
		} `json:"roles"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("parse: %v", err)
	}
	found := map[string]bool{}
	for _, r := range p.Roles {
		found[r.Name] = len(r.Rules) > 0
	}
	if !found["admin"] || !found["viewer"] || p.Default != "viewer" {
		t.Errorf("want admin and viewer with rules, default viewer; got %s", body)
	}
}

// consoleNonAdmin checks what the sign-in screen relies on: a non-admin's
// token carries no admin claim, and the admin API refuses it.
func consoleNonAdmin(t *testing.T) {
	usersURL := *controlPlaneURL + "/api/v1/admin/users"
	email := fmt.Sprintf("console-person-%d@e2e.test", time.Now().UnixNano())
	body, code := doJSON(t, http.MethodPost, usersURL, authToken,
		map[string]any{"email": email, "name": "Person", "password": "console-password"})
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); code != http.StatusCreated || err != nil {
		t.Fatalf("create: want 201, got %d %s", code, body)
	}
	defer doJSON(t, http.MethodDelete, usersURL+"/"+created.ID, authToken, nil)
	token := loginAs(t, email, "console-password")
	if _, code = httpGetAuth(t, usersURL, token); code != http.StatusForbidden {
		t.Errorf("admin API for a non-admin: want 403, got %d", code)
	}
}
