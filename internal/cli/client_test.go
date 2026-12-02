package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestControlPlaneClient_ListClusters(t *testing.T) {
	// Create test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/clusters" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}

		resp := ClustersResponse{
			Clusters: []ClusterInfo{
				{
					Name:   "prod",
					Status: "connected",
				},
				{
					Name:   "staging",
					Status: "connected",
				},
			},
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	clusters, err := client.ListClusters()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(clusters) != 2 {
		t.Fatalf("expected 2 clusters, got %d", len(clusters))
	}

	if clusters[0].Name != "prod" {
		t.Errorf("expected first cluster name 'prod', got %q", clusters[0].Name)
	}

}

func TestControlPlaneClient_ListClusters_Empty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := ClustersResponse{Clusters: []ClusterInfo{}}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	clusters, err := client.ListClusters()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(clusters) != 0 {
		t.Errorf("expected 0 clusters, got %d", len(clusters))
	}
}

func TestControlPlaneClient_ListClusters_ServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("internal error"))
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	_, err := client.ListClusters()
	if err == nil {
		t.Fatal("expected error for server error")
	}
}

func TestControlPlaneClient_GetCluster(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := ClustersResponse{
			Clusters: []ClusterInfo{
				{Name: "prod", Status: "connected"},
				{Name: "staging", Status: "disconnected"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)

	// Get existing cluster
	cluster, err := client.GetCluster("prod")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cluster.Name != "prod" {
		t.Errorf("expected name 'prod', got %q", cluster.Name)
	}

	if cluster.Status != "connected" {
		t.Errorf("expected status 'connected', got %q", cluster.Status)
	}

	// Get non-existent cluster
	_, err = client.GetCluster("nonexistent")
	if err == nil {
		t.Error("expected error for non-existent cluster")
	}
}

func TestControlPlaneClient_CheckHealth(t *testing.T) {
	// Healthy server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"healthy"}`))
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	err := client.CheckHealth()
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestControlPlaneClient_CheckHealth_Unhealthy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	err := client.CheckHealth()
	if err == nil {
		t.Error("expected error for unhealthy server")
	}
}

func TestControlPlaneClient_ConnectionError(t *testing.T) {
	// Use a non-existent server
	client := NewControlPlaneClient("http://localhost:59999")

	_, err := client.ListClusters()
	if err == nil {
		t.Error("expected error for connection failure")
	}
}

func TestNewControlPlaneClient(t *testing.T) {
	client := NewControlPlaneClient("http://example.com")

	if client.baseURL != "http://example.com" {
		t.Errorf("expected baseURL 'http://example.com', got %q", client.baseURL)
	}

	if client.httpClient == nil {
		t.Error("expected httpClient to be initialized")
	}
}

func TestControlPlaneClient_ExecCommand_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/clusters/prod/exec" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}

		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}

		// Verify request body
		var req ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("failed to decode request: %v", err)
		}

		if len(req.Command) != 2 || req.Command[0] != "get" || req.Command[1] != "pods" {
			t.Errorf("unexpected command: %v", req.Command)
		}

		resp := ExecResponse{
			Output:   "pod-1\npod-2\n",
			ExitCode: 0,
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	resp, err := client.ExecCommand("prod", []string{"get", "pods"}, "", 30)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.Output != "pod-1\npod-2\n" {
		t.Errorf("expected output 'pod-1\\npod-2\\n', got %q", resp.Output)
	}

	if resp.ExitCode != 0 {
		t.Errorf("expected exit code 0, got %d", resp.ExitCode)
	}
}

func TestControlPlaneClient_ExecCommand_NonZeroExit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := ExecResponse{
			Output:   "Error: pods not found\n",
			ExitCode: 1,
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	resp, err := client.ExecCommand("prod", []string{"get", "pods"}, "", 30)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ExitCode != 1 {
		t.Errorf("expected exit code 1, got %d", resp.ExitCode)
	}
}

func TestControlPlaneClient_ExecCommand_ClusterNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"cluster not found"}`))
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	_, err := client.ExecCommand("nonexistent", []string{"get", "pods"}, "", 30)
	if err == nil {
		t.Fatal("expected error for cluster not found")
	}
}

func TestControlPlaneClient_ExecCommand_Disconnected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":"cluster connector is disconnected"}`))
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	_, err := client.ExecCommand("prod", []string{"get", "pods"}, "", 30)
	if err == nil || err.Error() != `cluster "prod": connector is disconnected` {
		t.Fatalf("err = %v, want the disconnected message", err)
	}
}

func TestControlPlaneClient_ExecCommand_Timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
		w.Write([]byte(`{"error":"command execution timed out"}`))
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	_, err := client.ExecCommand("prod", []string{"get", "pods"}, "", 30)
	if err == nil {
		t.Fatal("expected error for timeout")
	}
}

func TestControlPlaneClient_ExecCommand_Refused(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"argument check", http.StatusForbidden, `{"error":"kubectl cp is not supported through kbridge"}`, "kubectl cp is not supported through kbridge"},
		{"rbac", http.StatusForbidden, `{"error":"permission denied"}`, "permission denied"},
		{"bad request without message", http.StatusBadRequest, `{}`, "server returned 400"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			}))
			defer server.Close()

			_, err := NewControlPlaneClient(server.URL).ExecCommand("prod", []string{"get", "pods"}, "", 30)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestControlPlaneClient_ExecCommand_WithNamespace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ExecRequest
		json.NewDecoder(r.Body).Decode(&req)

		if req.Namespace != "kube-system" {
			t.Errorf("expected namespace 'kube-system', got %q", req.Namespace)
		}

		resp := ExecResponse{Output: "output", ExitCode: 0}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	client := NewControlPlaneClient(server.URL)
	_, err := client.ExecCommand("prod", []string{"get", "pods"}, "kube-system", 30)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestControlPlaneClient_CreateConnectorToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/connector-tokens" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"id": "tok-1", "cluster_name": "prod", "token_prefix": "kbat_abc12",
			"token": "kbat_abc1234567890", "created_at": "now",
		})
	}))
	defer server.Close()

	tok, err := NewControlPlaneClient(server.URL).CreateConnectorToken("prod", "ci token", 90)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tok.Token != "kbat_abc1234567890" || tok.ID != "tok-1" || tok.ClusterName != "prod" {
		t.Errorf("unexpected token: %+v", tok)
	}
}

func TestControlPlaneClient_ListConnectorTokens(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cluster") != "prod" {
			t.Errorf("expected cluster filter, got %q", r.URL.RawQuery)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"tokens": []map[string]any{{"id": "tok-1", "cluster_name": "prod", "token_prefix": "kbat_abc12", "is_revoked": false}},
		})
	}))
	defer server.Close()

	tokens, err := NewControlPlaneClient(server.URL).ListConnectorTokens("prod")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(tokens) != 1 || tokens[0].ID != "tok-1" {
		t.Errorf("unexpected tokens: %+v", tokens)
	}
}

func TestControlPlaneClient_RevokeConnectorToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/admin/connector-tokens/tok-1" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if err := NewControlPlaneClient(server.URL).RevokeConnectorToken("tok-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// kb admin connector-tokens revoke <unknown id> prints "Error: token not found".
func TestRunAdminTokensRevoke_NotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"token not found"}`)) //nolint:errcheck
	}))
	defer server.Close()
	viper.Set(ConfigKeyControlPlaneURL, server.URL)
	t.Cleanup(func() { viper.Set(ConfigKeyControlPlaneURL, "") })

	err := runAdminTokensRevoke(nil, []string{"not-a-uuid"})
	if err == nil || err.Error() != "token not found" {
		t.Fatalf("want error %q, got %v", "token not found", err)
	}
}

func TestTransparentRefresh(t *testing.T) {
	var refreshed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/clusters":
			if r.Header.Get("Authorization") == "Bearer new-access" {
				w.WriteHeader(200)
				w.Write([]byte(`{"clusters":[]}`)) //nolint:errcheck
				return
			}
			w.WriteHeader(401)
		case "/auth/refresh":
			refreshed = true
			w.WriteHeader(200)
			w.Write([]byte(`{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`)) //nolint:errcheck
		}
	}))
	defer srv.Close()

	c := NewControlPlaneClient(srv.URL)
	c.SetToken("old-access")
	c.setRefreshToken("old-refresh")
	c.persist = func(access, refresh string) error { return nil }

	clusters, err := c.ListClusters()
	if err != nil {
		t.Fatalf("expected transparent refresh to succeed: %v", err)
	}
	if len(clusters) != 0 {
		t.Fatalf("expected empty cluster list, got %d", len(clusters))
	}
	if !refreshed {
		t.Fatal("expected a refresh call")
	}
}

func TestTransparentRefresh_FailedRefresh(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/clusters":
			w.WriteHeader(401)
		case "/auth/refresh":
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()

	c := NewControlPlaneClient(srv.URL)
	c.SetToken("old-access")
	c.setRefreshToken("old-refresh")
	c.persist = func(access, refresh string) error { return nil }

	_, err := c.ListClusters()
	if err == nil {
		t.Fatal("expected error after failed refresh")
	}
	if !strings.Contains(err.Error(), "run 'kb login' first") {
		t.Fatalf("expected 'run kb login' error, got: %v", err)
	}
}

func TestTransparentRefresh_NoRefreshToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
	}))
	defer srv.Close()

	c := NewControlPlaneClient(srv.URL)
	c.SetToken("old-access")
	// no refresh token set

	_, err := c.ListClusters()
	if err == nil {
		t.Fatal("expected error without refresh token")
	}
	if !strings.Contains(err.Error(), "run 'kb login' first") {
		t.Fatalf("expected 'run kb login' error, got: %v", err)
	}
}

func TestHTTPStatusError_UsesBody(t *testing.T) {
	const msg = `permission denied: get pods in namespace "x" on cluster "c" is not allowed for a@b.c; ask a kbridge admin to extend your role`
	tests := []struct {
		name, body, want string
	}{
		{"json error field", `{"error":"` + strings.ReplaceAll(msg, `"`, `\"`) + `"}`, msg},
		{"no body", "", "permission denied"},
		{"not json", "nope", "permission denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := func() *http.Response {
				return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(tt.body))}
			}
			if got := httpStatusError(resp()).Error(); got != tt.want {
				t.Errorf("httpStatusError = %q, want %q", got, tt.want)
			}
			if got := streamStatusError(resp(), "c").Error(); got != tt.want {
				t.Errorf("streamStatusError = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestServerErrorUsesTheBodysMessage(t *testing.T) {
	tests := []struct {
		name, body, want string
	}{
		{"error field", `{"error":"token expiry must be between 1 and 365 days, got 400"}`, "token expiry must be between 1 and 365 days, got 400"},
		{"no error field", `{}`, "server returned 400: {}"},
		{"not json", "bad gateway", "server returned 400: bad gateway"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serverError(400, []byte(tt.body)).Error(); got != tt.want {
				t.Errorf("serverError = %q, want %q", got, tt.want)
			}
		})
	}
}
