# HTTP API Reference

Base URL: the URL you give `kb login` (`https://control-plane.example.com` in
the production install, `http://localhost:8080` in the quick start). All `/api/v1/*` routes
require a `Authorization: Bearer <access_token>` header; `/api/v1/admin/*` also
requires the kbridge admin account (`is_admin`, the account seeded from
`auth.admin_*`); the policy's `admin` role does not open it, and anyone else
gets `403` `{"error":"admin role required"}`. Tokens come from `POST /auth/login`.

## Health

### `GET /health`
Unauthenticated. Returns `{"status":"healthy","version":"v0.3.1-alpha.1"}`;
`version` is the release tag, or `dev` for an unstamped build.

## Auth

### `POST /auth/login`
Body: `{"email","password"}`. Returns `{access_token, refresh_token, expires_in}`.
`expires_in` is the refresh token's lifetime in seconds (`auth.refresh_token_expiry`,
604800 by default); the access token itself lasts `auth.access_token_expiry`
(1h), after which clients refresh. `401` on bad credentials, `403` if the
account is disabled.

### `POST /auth/refresh`
Body: `{"refresh_token"}`. Returns a new token pair (the old refresh token is
rotated out). `401` if invalid/expired.

### `POST /api/v1/auth/logout`
Body: `{"refresh_token"}`. Invalidates the refresh token.

### `POST /api/v1/auth/change-password`
Body: `{"current_password","new_password"}`. Changes the caller's password.

## Clusters

### `GET /api/v1/clusters`
Lists clusters and their status.

### `POST /api/v1/clusters/{name}/exec`
Runs a kubectl command. Body:

```json
{ "command": ["get","pods"], "namespace": "default", "timeout": 30, "stdin": "" }
```

Returns `{output, exit_code, error}`. The cluster's connector runs these one-shot
commands one at a time, so a long command (for example `exec ... -- sleep 60`)
delays every other one-shot command on that cluster until it ends; interactive
exec, `logs -f`, `get -w` and port-forward use the connector's stream and are not
delayed. Status codes:

| Code | Meaning |
|------|---------|
| 200 | Command executed (check `exit_code`). A command that hits `timeout` is killed and returns `exit_code` `-1`, audited as `failed` |
| 403 | Denied by RBAC policy, or an argument kbridge refuses (see below) |
| 404 | Cluster not found (a known cluster whose connector is not connected is 503) |
| 503 | Cluster connector disconnected, or the connector does not support impersonation |
| 504 | The connector did not answer within `timeout` plus 5 s; audited as `timeout` |

Every call is recorded in the audit log.

**Refused arguments.** Connection and file-reading flags and the verbs `cp`,
`proxy`, `plugin`, `config`, and `kustomize` are refused with `403` and
`{"error": "<message>"}`, for example
`{"error": "flag --kubeconfig is not allowed: kbridge manages the cluster connection"}`
or `{"error": "kubectl cp is not supported through kbridge"}`. The attempt is
audited as `denied`. The same check, `/stream`, `/exec/attach`, and
`/port-forward` included, runs before RBAC.

**Impersonation.** Commands run in the cluster as `kbridge:<email>`. For a
cluster whose connector lacks the capability the response is `503`
`{"error": "connector does not support impersonation: upgrade the connector for cluster <name>"}`.

### `POST /api/v1/clusters/{name}/stream`
Streams a follow/watch command (`logs -f`, `get -w`). Same request body as
`exec`. RBAC is checked before the stream starts (403 on denial). On success
returns `200` with a chunked response body that streams stdout/stderr until the
command ends or the client disconnects (which cancels it). Status codes: `403`
denied by RBAC or a refused argument (see `/exec`), `404` cluster not found,
`503` connector disconnected, no open stream, or connector without impersonation
(`connector does not support impersonation: upgrade the connector for cluster <name>`),
`429` over `streams.max_concurrent`. The outcome is audited as `success`,
`failed`, or `canceled`.

### `POST /api/v1/clusters/{name}/exec/attach`
Opens an interactive exec session over an HTTP/2 bidirectional stream. This is
the attach endpoint — distinct from the one-shot `/exec` and the streaming
`/stream` endpoints.

**Query parameters:**

| Parameter | Required | Description |
|-----------|----------|-------------|
| `pod` | yes | Pod name |
| `container` | no | Container name (defaults to first container) |
| `namespace` | no | Kubernetes namespace |
| `command` | yes (repeated) | Remote command and arguments, one per param |
| `tty` | no | `true` to allocate a PTY |
| `rows` | no | Initial terminal height (rows) |
| `cols` | no | Initial terminal width (columns) |

**Auth:** `Authorization: Bearer <jwt>`. RBAC must grant the `exec` verb on
`pods` for the target cluster and namespace. `400` when no `command` parameter
is given.

**Frame protocol.** On `200` the response body is a length-prefixed frame
stream. Frames from the client (stdin data, terminal resize events) flow
upstream; frames from the server (stdout, stderr, exit status) flow downstream.
The stream ends when the remote process exits or the client disconnects.

**Status codes:**

| Code | Meaning |
|------|---------|
| 200 | Session established; frame stream follows |
| 403 | Denied by RBAC policy, or a refused argument (see `/exec`) |
| 404 | Cluster not found |
| 429 | Over `streams.max_concurrent` limit |
| 503 | Cluster connector disconnected, or connector without impersonation (`connector does not support impersonation: upgrade the connector for cluster <name>`) |

Every session is recorded in the audit log with outcome `success`, `failed`,
`denied`, or `canceled`.

### `POST /api/v1/clusters/{name}/port-forward`
Opens a port-forward session over an HTTP/2 bidirectional stream. Local TCP
connections made by the CLI are multiplexed over this single stream and tunneled
through the control plane to the connector, which forwards them to the pod via kubectl.

**Query parameters:**

| Parameter | Required | Description |
|-----------|----------|-------------|
| `pod` | yes | Pod name |
| `namespace` | no | Kubernetes namespace |
| `port` | no (repeated) | Remote port numbers, one per param |

**Auth:** `Authorization: Bearer <jwt>`. RBAC must grant the `port-forward` verb
on `pods` for the target cluster and namespace.

**Frame protocol.** On `200` the response body is a length-prefixed frame stream
shared by all connections in the session. Each frame carries a `conn_id` that
identifies the individual TCP connection. Frame types:

| Type | Direction | Description |
|------|-----------|-------------|
| `READY` | server → client | Session is up; forwarding may begin |
| `OPEN` | client → server | New connection for `conn_id` on `remote_port` |
| `DATA` | both | Payload bytes for `conn_id` |
| `CLOSE` | both | Half-close or full teardown of `conn_id` |
| `CONN_ERROR` | server → client | Error for a single `conn_id`; other connections continue |
| `SESSION_ERROR` | server → client | Fatal session error; stream ends |

**Status codes:**

| Code | Meaning |
|------|---------|
| 200 | Session established; frame stream follows |
| 403 | Denied by RBAC policy, or a refused argument (see `/exec`) |
| 404 | Cluster not found |
| 429 | Over `streams.max_concurrent` limit |
| 503 | Cluster connector disconnected, or connector without impersonation (`connector does not support impersonation: upgrade the connector for cluster <name>`) |

Every session is recorded in the audit log.

## Admin — connector tokens

### `POST /api/v1/admin/connector-tokens`
Body: `{"cluster_name","description?","expires_in_days?"}`. Creates (and, if
needed, registers) the cluster and returns the token **once**:
`{id, token, cluster_name, token_prefix, expires_at, created_at}`.
`expires_in_days` of `0`, omitted, or negative means the token never expires
(`expires_at` is left out).

### `GET /api/v1/admin/connector-tokens[?cluster=<name>]`
Lists token metadata (never the secret).

### `DELETE /api/v1/admin/connector-tokens/{id}`
Revokes a token (idempotent).

## Admin — users

### `GET /api/v1/admin/users`
Lists users (password hashes are never serialized). Each user also carries:

- `roles` and `access`: the policy roles that apply and what they allow, per cluster:
  `{"cluster","namespaces","level"}`, where `cluster` `*` means every cluster, `["*"]` means
  all namespaces, and `level` is `read-only` or `read-write`. A rule is `read-only` only when
  every verb is one of `get`, `list`, `watch`, `describe`, `logs`, `top`, `explain`, `version`,
  `api-resources` (`auth` counts as `read-write`: `kubectl auth reconcile` writes RBAC). Rules
  that allow nothing (an empty `namespaces`, `resources` or `verbs`) are left out. Both are
  omitted when RBAC is off.
- `default_role`: true when `roles` came from the policy `default`, not a binding.
- `last_command`, `last_cluster`, `last_command_at`: the latest audit entry; omitted when the user has none.
- `denied_7d`: denied commands in the last 7 days.

### `POST /api/v1/admin/users`
Body: `{"email","name","password","is_active?"}`. `409` on duplicate email.

### `PUT /api/v1/admin/users/{id}`
Body: any of `{"name","is_active","password"}`. `404` if not found. `is_admin`
is not settable; only the seeded admin account has it.

### `DELETE /api/v1/admin/users/{id}`
Deletes the user. Idempotent: `200` for an id that is already gone.

## Admin — clusters

### `GET /api/v1/admin/clusters`
Every known cluster, sorted by name. Returns:

```json
{ "clusters": [ {
  "name": "prod",
  "status": "connected",
  "last_heartbeat": "<RFC3339 of the connector's last heartbeat; null when no connector is registered>",
  "ever_connected": true,
  "created_at": "<RFC3339>"
} ] }
```

`status` follows the same rule as `GET /api/v1/clusters`. `ever_connected` is
false until a connector first registers, so `disconnected` with
`ever_connected: false` means the cluster is waiting for its connector.

## Admin — RBAC sync

### `GET /api/v1/admin/rbac/status`
Binding sync state of each connected cluster, sorted by cluster name. Returns:

```json
{ "clusters": [ {
  "cluster": "prod",
  "version": "<version the connector last applied; omitted before its first report>",
  "desired_version": "<version policy asks for>",
  "state": "in sync",
  "errors": ["<per-binding errors; omitted when none>"],
  "reported_at": "<RFC3339; omitted before the first report>"
} ] }
```

`state` is `in sync` (connector reports in sync at `desired_version`), `drift`, or
`unreported` (no report yet). Same data as `kb admin rbac status`.

## Admin — audit

### `GET /api/v1/admin/audit`
Query params: `user`, `cluster`, `status`, `namespace` (exact), `command`
(case-insensitive substring, first 200 characters), `from`/`to` (RFC3339),
`page`, `per_page` (max 200). Returns `{logs, total, page, per_page}`, newest first;
`logs` is `null`, not `[]`, when nothing matches.
An entry's `namespace` is the one kbridge enforced: the command's `-n`/`--namespace`, else the
request's `namespace` field, else `default`; `*` for `-A`.
