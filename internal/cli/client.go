package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
	return NewControlPlaneClientWithTimeout(baseURL, 10*time.Second)
}

// newTransport reaches the control plane within connectTimeout: without it a
// host that never answers holds kb for the whole request timeout.
func newTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: connectTimeout(), KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = connectTimeout()
	return tr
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
	tr := newTransport()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
	c.httpClient.Transport = tr
}

// send sets the bearer token header and executes the request.
func (c *ControlPlaneClient) send(req *http.Request) (*http.Response, error) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil && strings.Contains(err.Error(), "server gave HTTP response to HTTPS client") {
		return nil, final{&failure{kindUsage, fmt.Sprintf("the control plane at %s answers plain http, not https: use http://%s",
			currentURL(), strings.TrimPrefix(currentURL(), "https://"))}}
	}
	if err != nil {
		return nil, err
	}
	return resp, wrongURL(resp)
}

// wrongURL is the error for a web page served as a success, or a 404 no
// kbridge route answered (gin's plain "404 page not found", not a JSON error):
// the URL is not the control plane's. A proxy's error page is an outage, left
// as it was like any other response, its body readable again.
func wrongURL(resp *http.Response) error {
	if resp.StatusCode < 300 && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		resp.Body.Close()
		return errWrongURL("it answered with a web page")
	}
	if resp.StatusCode != http.StatusNotFound {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	if json.Valid(b) {
		return nil
	}
	return errWrongURL("404 page not found")
}

func errWrongURL(answer string) error {
	return final{&failure{kindUsage, fmt.Sprintf("the control plane URL %s is probably wrong: no kbridge API answered at it (%s); "+
		"set KBRIDGE_URL or control_plane_url to the control plane's base URL, as in https://kbridge.example.com", currentURL(), answer)}}
}

// clusterNotFound is the control plane's answer for a cluster nobody knows: a
// mistyped name, so not retryable; 'kb clusters list' shows the names.
func clusterNotFound(status int, body []byte, cluster string) error {
	if !json.Valid(body) {
		return errWrongURL("404 page not found")
	}
	return final{httpFailure(status, body, fmt.Sprintf("cluster %q not found: run 'kb clusters list' to see the clusters", cluster))}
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
			return nil, notSignedIn("authentication required: run 'kb login' first")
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
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, refusedAuth(b, "authentication required: run 'kb login' first")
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
	if err := wrongURL(resp); err != nil {
		return nil, err
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, &failure{kindUnauthenticated, "invalid email or password"}
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, &failure{kindDenied, "account is disabled"}
	}
	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, httpFailure(resp.StatusCode, respBody, fmt.Sprintf("login failed: %s", string(respBody)))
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
		return nil, serverError(resp.StatusCode, body)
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

	return nil, final{&failure{kindClusterUnavailable, fmt.Sprintf("cluster %q not found: run 'kb clusters list' to see the clusters", name)}}
}

// UserInfo represents a user returned by the admin API.
type UserInfo struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Name      string `json:"name"`
	IsActive  bool   `json:"is_active"`
	IsAdmin   bool   `json:"is_admin"`
	CreatedAt string `json:"created_at"`

	SignIn              string `json:"sign_in"`
	TokenExpiresAt      string `json:"token_expires_at"`
	TokenRevoked        bool   `json:"token_revoked"`
	RetiringTokenEndsAt string `json:"retiring_token_ends_at"`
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
		return nil, errAdminRequired
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, serverError(resp.StatusCode, body)
	}

	var out struct {
		Users []UserInfo `json:"users"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	return out.Users, nil
}

// CreateUser creates a user from payload and returns the response body, which
// carries the first token of a token user.
func (c *ControlPlaneClient) CreateUser(payload map[string]any) ([]byte, error) {
	status, body, err := c.doStatus(http.MethodPost, "/api/v1/admin/users", payload)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusCreated:
		return body, nil
	case status == http.StatusConflict:
		return nil, &failure{kindUsage, fmt.Sprintf("a user with email %q already exists", payload["email"])}
	case status == http.StatusForbidden:
		return nil, errAdminRequired
	}
	return nil, serverError(status, body)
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
	reqURL := c.baseURL + queryPath("/api/v1/admin/audit", filters)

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
		return nil, 0, errAdminRequired
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, 0, serverError(resp.StatusCode, body)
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
	if expiresInDays != 0 { // a negative value goes too, so the server refuses it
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
		return nil, errAdminRequired
	default:
		b, _ := io.ReadAll(resp.Body)
		return nil, serverError(resp.StatusCode, b)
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
		return nil, errAdminRequired
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, serverError(resp.StatusCode, b)
	}
	var out struct {
		Tokens []ConnectorTokenInfo `json:"tokens"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	return out.Tokens, nil
}

// errAdminRequired is the control plane's 403 for a caller who is not an admin.
var errAdminRequired = &failure{kindDenied, "only the kbridge admin account can do this: sign in as it (auth.admin_email) with its password"}

// serverError is a response the client has no better words for: the API's
// own message when the body has one, else the status and the raw body.
func serverError(status int, body []byte) error {
	if status == http.StatusNotFound && !json.Valid(body) {
		return errWrongURL("404 page not found")
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return httpFailure(status, body, e.Error)
	}
	return httpFailure(status, body, fmt.Sprintf("server returned %d: %s", status, string(body)))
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
		return errAdminRequired
	}
	if resp.StatusCode == http.StatusNotFound {
		return errTokenNotFound
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return serverError(resp.StatusCode, b)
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
		return httpFailure(resp.StatusCode, nil, fmt.Sprintf("health check returned status %d", resp.StatusCode))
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
	Output string `json:"output"` // kubectl's stdout; a control plane before v0.4.0 adds its stderr
	// OutputBytes is the stdout byte for byte when it is not UTF-8.
	OutputBytes []byte `json:"output_bytes,omitempty"`
	Stderr      string `json:"stderr,omitempty"` // kubectl's stderr
	ExitCode    int32  `json:"exit_code"`
	Error       string `json:"error,omitempty"`
	Kind        string `json:"kind,omitempty"` // set only when the command did not run to its own end
}

// ExecCommand executes a kubectl command on the specified cluster.
func (c *ControlPlaneClient) ExecCommand(clusterName string, command []string, namespace string, timeout int) (*ExecResponse, error) {
	url := fmt.Sprintf("%s/api/v1/clusters/%s/exec", c.baseURL, url.PathEscape(clusterName))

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
			Timeout:   timeout,
			Transport: newTransport(),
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

// newAuthenticatedClient creates a client with the session's auth token.
func newAuthenticatedClient(baseURL string) *ControlPlaneClient {
	return newAuthenticatedClientWithTimeout(baseURL, 10*time.Second)
}

// newAuthenticatedClientWithTimeout creates a client with auth token and custom timeout.
// A token from the environment is never refreshed, so it gets no refresh or persist hook.
func newAuthenticatedClientWithTimeout(baseURL string, timeout time.Duration) *ControlPlaneClient {
	c := NewControlPlaneClientWithTimeout(baseURL, timeout)
	c.SetToken(currentToken())
	if !active.FromEnvToken {
		c.setRefreshToken(storedRefreshToken())
		c.persist = defaultPersist()
	}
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
	url := fmt.Sprintf("%s/api/v1/clusters/%s/exec", c.baseURL, url.PathEscape(clusterName))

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

// errorKindTrailer carries the kind of a failure that ended a stream after its 200.
const errorKindTrailer = "X-Kbridge-Error-Kind"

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
		return 0, &failure{kindUnavailable, err.Error()}
	}
	code, _ := strconv.Atoi(resp.Trailer.Get(exitCodeTrailer))
	msg := resp.Trailer.Get(errorTrailer)
	if kind := resp.Trailer.Get(errorKindTrailer); kind != "" && msg != "" {
		return code, &failure{kindOr(kind, kindUnavailable), msg}
	}
	if code >= 0 {
		return code, nil
	}
	if msg != "" {
		return code, &failure{kindUnavailable, msg}
	}
	return code, &failure{kindUnavailable, "stream ended before the command finished; run it again"}
}

// openStream starts the stream request, refreshing the access token once on
// 401. A nil response with nil error means the user cancelled.
func (c *ControlPlaneClient) openStream(ctx context.Context, clusterName string, command []string, namespace string) (*http.Response, error) {
	reqBody, _ := json.Marshal(ExecRequest{Command: command, Namespace: namespace, Reason: c.reason})
	reqURL := fmt.Sprintf("%s/api/v1/clusters/%s/stream", c.baseURL, url.PathEscape(clusterName))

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
			return nil, notSignedIn("authentication required: run 'kb login' first")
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
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	b, _ := io.ReadAll(resp.Body)
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return refusedAuth(b, "authentication required: run 'kb login' first")
	case http.StatusForbidden:
		return httpFailure(resp.StatusCode, b, policyRejectionError(b).Error())
	case http.StatusNotFound:
		return clusterNotFound(resp.StatusCode, b, clusterName)
	case http.StatusServiceUnavailable:
		return httpFailure(resp.StatusCode, b, fmt.Sprintf("cluster %q cannot stream right now", clusterName))
	case http.StatusTooManyRequests:
		return httpFailure(resp.StatusCode, b, "too many concurrent streams; try again later")
	}
	return serverError(resp.StatusCode, b)
}

func (c *ControlPlaneClient) parseExecResponse(resp *http.Response, clusterName string) (*ExecResponse, error) {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode == http.StatusNotFound {
		return nil, clusterNotFound(resp.StatusCode, body, clusterName)
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, httpFailure(resp.StatusCode, body, fmt.Sprintf("cluster %q: connector is disconnected", clusterName))
	}
	if resp.StatusCode == http.StatusGatewayTimeout { // its message says when the cluster was busy
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) != nil || e.Error == "" {
			e.Error = "command execution timed out"
		}
		return nil, &failure{kindTimeout, e.Error}
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, httpFailure(resp.StatusCode, body, policyRejectionError(body).Error())
	}

	var execResp ExecResponse
	if err := json.Unmarshal(body, &execResp); err != nil {
		if resp.StatusCode != http.StatusOK {
			return nil, serverError(resp.StatusCode, body)
		}
		return nil, &failure{kindUnavailable, fmt.Sprintf("failed to decode response: %v", err)}
	}
	// A refusal (403 from the argument check or RBAC) must not look like success.
	if resp.StatusCode != http.StatusOK && execResp.Error != "" {
		return nil, httpFailure(resp.StatusCode, body, execResp.Error)
	}
	// The command did not run to its own end, so its output is not the answer.
	if execResp.Kind != "" {
		return nil, httpFailure(resp.StatusCode, body, execResp.Error)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, serverError(resp.StatusCode, body)
	}

	return &execResp, nil
}
