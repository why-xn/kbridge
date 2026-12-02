package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/spf13/viper"
)

// ControlPlaneClient is an HTTP client for the control plane API.
type ControlPlaneClient struct {
	baseURL      string
	httpClient   *http.Client
	token        string
	refreshToken string
	reason       string
	persist      func(access, refresh string) error
}

// LoginResponse is the response from POST /auth/login.
type LoginResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
}

// ClusterInfo represents a cluster returned by the API.
type ClusterInfo struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// ClustersResponse is the response from GET /api/v1/clusters.
type ClustersResponse struct {
	Clusters []ClusterInfo `json:"clusters"`
}

// NewControlPlaneClient creates a new client for the control plane.
func NewControlPlaneClient(baseURL string) *ControlPlaneClient {
	return &ControlPlaneClient{
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// SetReason sets the justification sent with command requests, which guardrails
// configured with the require-reason action demand. Empty when none was given.
func (c *ControlPlaneClient) SetReason(reason string) {
	c.reason = reason
}

// SetToken sets the auth token for authenticated requests.
func (c *ControlPlaneClient) SetToken(token string) {
	c.token = token
}

// setRefreshToken sets the refresh token used for transparent token renewal.
func (c *ControlPlaneClient) setRefreshToken(token string) {
	c.refreshToken = token
}

// Refresh exchanges the refresh token for a new access/refresh token pair,
// persists the new tokens, and updates the client state.
func (c *ControlPlaneClient) Refresh() error {
	body, _ := json.Marshal(map[string]string{"refresh_token": c.refreshToken})
	req, err := http.NewRequest(http.MethodPost, c.baseURL+"/auth/refresh", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("creating refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("refresh request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("refresh failed with status %d", resp.StatusCode)
	}

	var lr LoginResponse
	if err := json.NewDecoder(resp.Body).Decode(&lr); err != nil {
		return fmt.Errorf("decoding refresh response: %w", err)
	}

	c.token = lr.AccessToken
	c.refreshToken = lr.RefreshToken
	if c.persist != nil {
		return c.persist(lr.AccessToken, lr.RefreshToken)
	}
	return nil
}

// SetInsecureSkipVerify disables TLS certificate verification for HTTPS
// requests. Intended for development with self-signed certificates only.
func (c *ControlPlaneClient) SetInsecureSkipVerify(skip bool) {
	if !skip {
		return
	}
	c.httpClient.Transport = &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
}

// send sets the bearer token header and executes the request.
func (c *ControlPlaneClient) send(req *http.Request) (*http.Response, error) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return c.httpClient.Do(req)
}

// doRequest executes an HTTP request, transparently refreshing on a 401 if a
// refresh token is available. It retries the request exactly once after refresh.
func (c *ControlPlaneClient) doRequest(req *http.Request) (*http.Response, error) {
	resp, err := c.send(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.refreshToken != "" {
		resp.Body.Close()
		if rerr := c.Refresh(); rerr != nil {
			return nil, fmt.Errorf("authentication required: run 'kb login' first")
		}
		req2 := req.Clone(req.Context())
		if req.GetBody != nil {
			if b, berr := req.GetBody(); berr == nil {
				req2.Body = b
			}
		}
		resp, err = c.send(req2)
		if err != nil {
			return nil, err
		}
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, fmt.Errorf("authentication required: run 'kb login' first")
	}
	return resp, nil
}

// Login authenticates with the control plane and returns tokens.
func (c *ControlPlaneClient) Login(email, password string) (*LoginResponse, error) {
	body, _ := json.Marshal(map[string]string{
		"email":    email,
		"password": password,
	})

	req, err := http.NewRequest(http.MethodPost, c.baseURL+"/auth/login", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("invalid email or password")
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("account is disabled")
	}
	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("login failed: %s", string(respBody))
	}

	var loginResp LoginResponse
	if err := json.NewDecoder(resp.Body).Decode(&loginResp); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	return &loginResp, nil
}

// newJSONRequest builds a POST request with a buffered JSON body and sets
// GetBody so doRequest can replay the body on a 401-triggered retry.
func newJSONRequest(method, url string, bodyBytes []byte) (*http.Request, error) {
	req, err := http.NewRequest(method, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(bodyBytes)), nil
	}
	return req, nil
}

// Logout invalidates the refresh token on the server.
func (c *ControlPlaneClient) Logout(refreshToken string) error {
	body, _ := json.Marshal(map[string]string{
		"refresh_token": refreshToken,
	})

	req, err := newJSONRequest(http.MethodPost, c.baseURL+"/api/v1/auth/logout", body)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// ListClusters fetches the list of clusters from the control plane.
func (c *ControlPlaneClient) ListClusters() ([]ClusterInfo, error) {
	url := fmt.Sprintf("%s/api/v1/clusters", c.baseURL)

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode, string(body))
	}

	var clustersResp ClustersResponse
	if err := json.NewDecoder(resp.Body).Decode(&clustersResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return clustersResp.Clusters, nil
}

// GetCluster fetches a specific cluster by name.
func (c *ControlPlaneClient) GetCluster(name string) (*ClusterInfo, error) {
	clusters, err := c.ListClusters()
	if err != nil {
		return nil, err
	}

	for _, cluster := range clusters {
		if cluster.Name == name {
			return &cluster, nil
		}
	}

	return nil, fmt.Errorf("cluster %q not found", name)
}

// UserInfo represents a user returned by the admin API.
type UserInfo struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Name      string `json:"name"`
	IsActive  bool   `json:"is_active"`
	IsAdmin   bool   `json:"is_admin"`
	CreatedAt string `json:"created_at"`
}

// ListUsers fetches all users via the admin API.
func (c *ControlPlaneClient) ListUsers() ([]UserInfo, error) {
	req, err := http.NewRequest(http.MethodGet, c.baseURL+"/api/v1/admin/users", nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("admin role required")
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode, string(body))
	}

	var out struct {
		Users []UserInfo `json:"users"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	return out.Users, nil
}

// CreateUser creates a new user via the admin API.
func (c *ControlPlaneClient) CreateUser(email, name, password string) (*UserInfo, error) {
	body, _ := json.Marshal(map[string]string{
		"email": email, "name": name, "password": password,
	})
	req, err := newJSONRequest(http.MethodPost, c.baseURL+"/api/v1/admin/users", body)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusCreated:
		var u UserInfo
		if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
			return nil, fmt.Errorf("decoding response: %w", err)
		}
		return &u, nil
	case http.StatusConflict:
		return nil, fmt.Errorf("a user with email %q already exists", email)
	case http.StatusForbidden:
		return nil, fmt.Errorf("admin role required")
	default:
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode, string(b))
	}
}

// AuditLogInfo represents one audit record returned by the admin API.
type AuditLogInfo struct {
	UserEmail   string `json:"user_email"`
	ClusterName string `json:"cluster_name"`
	Command     string `json:"command"`
	Namespace   string `json:"namespace"`
	Status      string `json:"status"`
	ExitCode    *int32 `json:"exit_code"`
	Reason      string `json:"reason"`
	CreatedAt   string `json:"created_at"`
}

// ListAuditLogs fetches audit logs, applying the given query filters
// (user, cluster, status, per_page, ...).
func (c *ControlPlaneClient) ListAuditLogs(filters map[string]string) ([]AuditLogInfo, int, error) {
	q := url.Values{}
	for k, v := range filters {
		if v != "" {
			q.Set(k, v)
		}
	}
	reqURL := c.baseURL + "/api/v1/admin/audit"
	if encoded := q.Encode(); encoded != "" {
		reqURL += "?" + encoded
	}

	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("creating request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return nil, 0, fmt.Errorf("admin role required")
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, 0, fmt.Errorf("server returned %d: %s", resp.StatusCode, string(body))
	}

	var out struct {
		Logs  []AuditLogInfo `json:"logs"`
		Total int            `json:"total"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, 0, fmt.Errorf("decoding response: %w", err)
	}
	return out.Logs, out.Total, nil
}

// ConnectorTokenInfo represents a connector token returned by the admin API. The
// plaintext Token is only populated by CreateConnectorToken.
type ConnectorTokenInfo struct {
	ID          string `json:"id"`
	ClusterName string `json:"cluster_name"`
	TokenPrefix string `json:"token_prefix"`
	Description string `json:"description,omitempty"`
	IsRevoked   bool   `json:"is_revoked"`
	Token       string `json:"token,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// CreateConnectorToken generates a new connector token for a cluster. The returned
// Token is the plaintext secret, shown only once.
func (c *ControlPlaneClient) CreateConnectorToken(cluster, description string, expiresInDays int) (*ConnectorTokenInfo, error) {
	payload := map[string]any{"cluster_name": cluster}
	if description != "" {
		payload["description"] = description
	}
	if expiresInDays > 0 {
		payload["expires_in_days"] = expiresInDays
	}
	body, _ := json.Marshal(payload)

	req, err := newJSONRequest(http.MethodPost, c.baseURL+"/api/v1/admin/connector-tokens", body)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusCreated:
		var tok ConnectorTokenInfo
		if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
			return nil, fmt.Errorf("decoding response: %w", err)
		}
		return &tok, nil
	case http.StatusForbidden:
		return nil, fmt.Errorf("admin role required")
	default:
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode, string(b))
	}
}

// ListConnectorTokens lists connector tokens, optionally filtered by cluster.
func (c *ControlPlaneClient) ListConnectorTokens(cluster string) ([]ConnectorTokenInfo, error) {
	reqURL := c.baseURL + "/api/v1/admin/connector-tokens"
	if cluster != "" {
		reqURL += "?cluster=" + url.QueryEscape(cluster)
	}
	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("admin role required")
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode, string(b))
	}
	var out struct {
		Tokens []ConnectorTokenInfo `json:"tokens"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	return out.Tokens, nil
}

// errTokenNotFound is the control plane's 404 for revoking an unknown token id.
var errTokenNotFound = errors.New("token not found")

// RevokeConnectorToken revokes a connector token by ID.
func (c *ControlPlaneClient) RevokeConnectorToken(id string) error {
	req, err := http.NewRequest(http.MethodDelete, c.baseURL+"/api/v1/admin/connector-tokens/"+url.PathEscape(id), nil)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("admin role required")
	}
	if resp.StatusCode == http.StatusNotFound {
		return errTokenNotFound
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("server returned %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

// CheckHealth checks if the control plane is healthy.
func (c *ControlPlaneClient) CheckHealth() error {
	url := fmt.Sprintf("%s/health", c.baseURL)

	resp, err := c.httpClient.Get(url)
	if err != nil {
		return fmt.Errorf("health check failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check returned status %d", resp.StatusCode)
	}

	return nil
}

// ExecRequest represents a command execution request.
type ExecRequest struct {
	Command   []string `json:"command"`
	Namespace string   `json:"namespace,omitempty"`
	Timeout   int      `json:"timeout,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

// ExecResponse represents a command execution response.
type ExecResponse struct {
	Output   string `json:"output"`
	ExitCode int32  `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

// ExecCommand executes a kubectl command on the specified cluster.
func (c *ControlPlaneClient) ExecCommand(clusterName string, command []string, namespace string, timeout int) (*ExecResponse, error) {
	url := fmt.Sprintf("%s/api/v1/clusters/%s/exec", c.baseURL, clusterName)

	reqBody := ExecRequest{
		Command:   command,
		Namespace: namespace,
		Timeout:   timeout,
		Reason:    c.reason,
	}

	jsonBody, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := newJSONRequest(http.MethodPost, url, jsonBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	return c.parseExecResponse(resp, clusterName)
}

// NewControlPlaneClientWithTimeout creates a client with a custom timeout.
func NewControlPlaneClientWithTimeout(baseURL string, timeout time.Duration) *ControlPlaneClient {
	return &ControlPlaneClient{
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// defaultPersist returns the standard persist function that saves tokens to viper
// and writes the config file.
func defaultPersist() func(access, refresh string) error {
	return func(access, refresh string) error {
		viper.Set(ConfigKeyToken, access)
		viper.Set(ConfigKeyRefreshToken, refresh)
		return saveConfig()
	}
}

// newAuthenticatedClient creates a client with the stored auth token.
func newAuthenticatedClient(baseURL string) *ControlPlaneClient {
	c := NewControlPlaneClient(baseURL)
	if token := viper.GetString(ConfigKeyToken); token != "" {
		c.SetToken(token)
	}
	c.setRefreshToken(viper.GetString(ConfigKeyRefreshToken))
	c.persist = defaultPersist()
	c.SetInsecureSkipVerify(viper.GetBool(ConfigKeyInsecure))
	return c
}

// newAuthenticatedClientWithTimeout creates a client with auth token and custom timeout.
func newAuthenticatedClientWithTimeout(baseURL string, timeout time.Duration) *ControlPlaneClient {
	c := NewControlPlaneClientWithTimeout(baseURL, timeout)
	if token := viper.GetString(ConfigKeyToken); token != "" {
		c.SetToken(token)
	}
	c.setRefreshToken(viper.GetString(ConfigKeyRefreshToken))
	c.persist = defaultPersist()
	c.SetInsecureSkipVerify(viper.GetBool(ConfigKeyInsecure))
	return c
}

// ExecRequestWithStdin represents a command execution request with stdin input.
type ExecRequestWithStdin struct {
	Command   []string `json:"command"`
	Namespace string   `json:"namespace,omitempty"`
	Timeout   int      `json:"timeout,omitempty"`
	Stdin     string   `json:"stdin,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

// ExecCommandWithStdin executes a kubectl command with stdin input.
func (c *ControlPlaneClient) ExecCommandWithStdin(clusterName string, command []string, namespace string, timeout int, stdin string) (*ExecResponse, error) {
	url := fmt.Sprintf("%s/api/v1/clusters/%s/exec", c.baseURL, clusterName)

	reqBody := ExecRequestWithStdin{
		Command:   command,
		Namespace: namespace,
		Timeout:   timeout,
		Stdin:     stdin,
		Reason:    c.reason,
	}

	jsonBody, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := newJSONRequest(http.MethodPost, url, jsonBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	return c.parseExecResponse(resp, clusterName)
}

// exitCodeTrailer carries the remote kubectl exit code at the end of a stream.
const exitCodeTrailer = "X-Kbridge-Exit-Code"

// errorTrailer carries why a stream ended without a kubectl exit code, e.g.
// the connector went away.
const errorTrailer = "X-Kbridge-Error"

// StreamCommand runs a streaming kubectl command, copying the chunked response
// body to out until the stream ends or ctx is cancelled. It returns the remote
// exit code (0 when the user cancels or the server does not report one). A
// command that never finished (-1) also returns the control plane's reason as
// the error, so the user is told why the stream stopped.
func (c *ControlPlaneClient) StreamCommand(ctx context.Context, clusterName string, command []string, namespace string, out io.Writer) (int, error) {
	resp, err := c.openStream(ctx, clusterName, command, namespace)
	if err != nil || resp == nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := streamStatusError(resp, clusterName); err != nil {
		return 0, err
	}
	_, err = io.Copy(out, resp.Body)
	if ctx.Err() != nil {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	code, _ := strconv.Atoi(resp.Trailer.Get(exitCodeTrailer))
	if code >= 0 {
		return code, nil
	}
	if msg := resp.Trailer.Get(errorTrailer); msg != "" {
		return code, errors.New(msg)
	}
	return code, errors.New("stream ended before the command finished; run it again")
}

// openStream starts the stream request, refreshing the access token once on
// 401. A nil response with nil error means the user cancelled.
func (c *ControlPlaneClient) openStream(ctx context.Context, clusterName string, command []string, namespace string) (*http.Response, error) {
	reqBody, _ := json.Marshal(ExecRequest{Command: command, Namespace: namespace, Reason: c.reason})
	reqURL := fmt.Sprintf("%s/api/v1/clusters/%s/stream", c.baseURL, clusterName)

	// No client timeout for streaming: the request lives as long as the stream.
	streamClient := &http.Client{Transport: c.httpClient.Transport}

	doStream := func(token string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(reqBody))
		if err != nil {
			return nil, fmt.Errorf("creating request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return streamClient.Do(req)
	}

	resp, err := doStream(c.token)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil // user cancelled
		}
		return nil, fmt.Errorf("request failed: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized && c.refreshToken != "" {
		resp.Body.Close()
		if rerr := c.Refresh(); rerr != nil {
			return nil, fmt.Errorf("authentication required: run 'kb login' first")
		}
		resp, err = doStream(c.token)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil
			}
			return nil, fmt.Errorf("request failed: %w", err)
		}
	}
	return resp, nil
}

// streamStatusError maps a non-200 stream response to a user-facing error.
func streamStatusError(resp *http.Response, clusterName string) error {
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return fmt.Errorf("authentication required: run 'kb login' first")
	case http.StatusForbidden:
		b, _ := io.ReadAll(resp.Body)
		return policyRejectionError(b)
	case http.StatusNotFound:
		return fmt.Errorf("cluster %q not found", clusterName)
	case http.StatusServiceUnavailable:
		return fmt.Errorf("cluster %q cannot stream right now", clusterName)
	case http.StatusTooManyRequests:
		return fmt.Errorf("too many concurrent streams; try again later")
	default:
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("server returned %d: %s", resp.StatusCode, string(b))
	}
}

func (c *ControlPlaneClient) parseExecResponse(resp *http.Response, clusterName string) (*ExecResponse, error) {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("cluster %q not found", clusterName)
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, fmt.Errorf("cluster %q: connector is disconnected", clusterName)
	}
	if resp.StatusCode == http.StatusGatewayTimeout {
		return nil, fmt.Errorf("command execution timed out")
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, policyRejectionError(body)
	}

	var execResp ExecResponse
	if err := json.Unmarshal(body, &execResp); err != nil {
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode, string(body))
		}
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	// A refusal (403 from the argument check or RBAC) must not look like success.
	if resp.StatusCode != http.StatusOK && execResp.Error != "" {
		return nil, errors.New(execResp.Error)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode, string(body))
	}

	return &execResp, nil
}
