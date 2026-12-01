package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// doStatus sends one request with an optional JSON payload and returns the
// status and body as they came, for callers that read the body as it is.
func (c *ControlPlaneClient) doStatus(method, path string, payload any) (int, []byte, error) {
	var body []byte
	if payload != nil {
		body, _ = json.Marshal(payload)
	}
	req, err := newJSONRequest(method, c.baseURL+path, body)
	if err != nil {
		return 0, nil, fmt.Errorf("creating request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

// do is doStatus for a request that must answer ok: any other status is a failure.
func (c *ControlPlaneClient) do(method, path string, payload any, ok int) ([]byte, error) {
	status, body, err := c.doStatus(method, path, payload)
	switch {
	case err != nil:
		return nil, err
	case status == ok:
		return body, nil
	case status == http.StatusForbidden && strings.HasPrefix(path, "/api/v1/admin/"):
		return nil, errAdminRequired
	}
	return nil, serverError(status, body)
}
