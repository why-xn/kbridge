# HTTP API Reference

Base URL: the URL you give `kb login` (`https://control-plane.example.com` in
the production install, `http://localhost:8080` in the quick start).

## Authentication and errors

Every `/api/v1/*` route requires an `Authorization: Bearer <access_token>`
header. Tokens come from `POST /auth/login`.

- **Admin routes.** `/api/v1/admin/*` also requires the kbridge admin account
  (`is_admin`, the account seeded from `auth.admin_*`); the policy's `admin`
  role does not open it, and anyone else gets `403`
  `{"error":"only the kbridge admin account can do this: sign in as it (auth.admin_email) with its password","kind":"denied"}`.
- **Token users.** A token user (an AI agent or a CI job) sends its user token
  (`kbu_…`) in the same header instead. It gets `403` from `/api/v1/admin/*`
  and from `/api/v1/auth/logout` and `/api/v1/auth/change-password`, which are
  for password sign-in.
- **Bad tokens.** A connector token in the header is refused with `401`
  `{"error":"this is a connector token: it connects a cluster and cannot be used to sign in","kind":"unauthenticated"}`;
  any other bad token gets `401` `{"error":"invalid or expired token","kind":"unauthenticated"}`,
  whatever the reason.
- **Sessions.** A session's account is read on every request: a session whose
  account was deleted or disabled is refused with that same `401` at once,
  and the admin flag is the account's current one. Sessions and streams
  already open are not closed; they end on their own.
- **Caching.** Every `/auth/*` and `/api/v1/*` response, refusals included,
  carries `Cache-Control: no-store`.

**Error kinds.** Every error the API answers is
`{"error":"<message>","kind":"<kind>"}`. Read `kind` to tell two 403s or two
503s apart; the HTTP status codes did not change in 0.4.0.

| `kind` | HTTP status | When |
|---|---|---|
| `usage` | 400, 404, 409 | a bad request; an unknown user or token id (404); a conflict (409) |
| `unauthenticated` | 401 | no valid credential |
| `denied` | 403 | a policy refusal, or an endpoint a token user may not use |
| `refused` | 403 | a command or flag kubectl v1.31 does not have, an argument, a manifest or a protected namespace kbridge refuses for everyone |
| `cluster_unavailable` | 404, 503 | an unknown cluster (404), or no connected connector (503) |
| `timeout` | 504 | the command ran out of time |
| `unavailable` | 429, 500 | too many requests, or a server error |

A body that cannot be read is `400` naming what is wrong:
`invalid request: cluster_name is required`, `invalid request: email must be a string`,
`invalid request: the body is not a JSON object`,
`invalid request: the body is empty; send a JSON object`, or
`invalid request: http: request body too large` over 1 MiB. A path no route
serves is a plain-text `404 page not found`, not JSON.

## Health

### `GET /health`
Unauthenticated. Returns `{"status":"healthy","version":"v0.4.0-alpha.1"}`;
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
Body: `{"refresh_token"}`, at most 1 MiB. Invalidates the refresh token.

### `POST /api/v1/auth/change-password`
Body: `{"current_password","new_password"}`, at most 1 MiB. Changes the caller's password.
`new_password` must be at least 12 characters and not only spaces, else `400`.
A wrong `current_password` is `401`
`{"error":"the current password is wrong: nothing was changed","kind":"unauthenticated"}`.

## Account

### `GET /api/v1/me`
Any signed-in user, by password or by user token. Returns the caller's own
account, taken from the credential, never from the request:

```json
{
  "email": "ci@corp.com",
  "name": "CI",
  "sign_in": "token",
  "roles": ["developer"],
  "default_role": false,
  "access": [ {"cluster": "staging", "namespaces": ["*"], "level": "read-write"} ],
  "token_expires_at": "<RFC3339; token users only>"
}
```

`sign_in` is `password` or `token`. `roles`, `default_role` and `access` mean
what they do in [`GET /api/v1/admin/users`](#get-apiv1adminusers); `roles` and
`access` are omitted when RBAC is off. `token_expires_at` is the expiry of the
token that signed the request in, so during a rotation's grace period a caller
still on the old token sees when that token ends; it is omitted for a password
user.

## Clusters

### `GET /api/v1/clusters`
Lists clusters and their status.

### `POST /api/v1/clusters/{name}/exec`
Runs a kubectl command. Body:

```json
{ "command": ["get","pods"], "namespace": "default", "timeout": 30, "stdin": "" }
```

`stdin` is passed to kubectl. When the command reads it as a manifest
(`-f -`), the control plane parses it, checks each object as its own kind in
its own namespace, and passes kubectl its own copy of the objects instead. An
object the policy does not allow is `403` `denied` for the whole manifest,
naming every such object; a manifest it cannot read one way only is `403`
`refused`, with the document and line. Stdin a command
does not read has no effect on the check. A body over 1 MiB is `400`
`{"error":"invalid request: http: request body too large","kind":"usage"}`.

Returns `{output, stderr, exit_code, error}`: `output` is kubectl's stdout
and `stderr` its stderr, omitted when empty. When the stdout is not UTF-8
(a binary file read with `exec ... -- cat`), JSON text cannot carry it:
`output_bytes` then holds it byte for byte, base64-encoded, and `output` a
lossy copy for older clients:

```json
{"output":"","stderr":"Error from server (NotFound): pods \"nosuch\" not found\n","exit_code":1}
```

- **Older control planes:** one before v0.4.0 has no `stderr` and puts both
  in `output`.
- **Errors in a `200`:** a `200` whose `error` is set also carries `kind`
  (`unavailable`, or `cluster_unavailable` when the connector went away
  during the command).
- **Output limit:** `output` and `stderr` together are at most 3 MiB. A
  command that prints more is killed and answered `403`
  `{"error":"output is larger than 3 MiB for a one-shot command; narrow the query, or to copy a file run 'kb exec -i POD -- cat FILE > FILE' and check it with 'kb exec POD -- sha256sum FILE'","kind":"refused"}`.
- **4 at once per cluster:** the cluster's connector runs up to 4 of these
  one-shot commands at once, so four long commands (for example
  `exec ... -- sleep 60`) delay every other one-shot command on that cluster
  until one ends. Interactive exec and attach, `logs -f`, `get -w` and
  port-forward use the connector's stream and are not delayed.
- **Waiting:** a command waits for a free slot within its `timeout`; one that
  gets none answers `504`
  `{"error":"the cluster is busy: it already runs 4 commands and none ended within 30s; try again shortly","kind":"timeout"}`
  and never starts.
- **Disconnects:** a client that disconnects stops its command, or drops it
  if it has not started: the connector kills its kubectl, and the attempt is
  audited as `canceled`.

Status codes:

| Code | Meaning |
|------|---------|
| 200 | Command executed (check `exit_code`) |
| 403 | Denied by RBAC policy (`denied`), or an argument or a protected namespace kbridge refuses (`refused`, see below) |
| 404 | Cluster not found (a known cluster whose connector is not connected is 503) |
| 503 | Cluster connector disconnected, or the connector does not support impersonation |
| 504 | The command hit `timeout` and the connector killed it, it found no free slot within `timeout`, or the connector did not answer within `timeout` plus 5 s; audited as `timeout`. kubectl's output is not returned |

`timeout` is capped at 300 seconds. A command the connector's loopback proxy
refused (cluster-wide secrets, the node proxy, or a protected namespace
on a connector before v0.4.0, which does not report them) answers `403` `{"error":"<reason>","kind":"refused"}` and is
audited as `refused`; kubectl's output is not returned.

Every call is recorded in the audit log.

**Refused arguments.** A command or flag kubectl v1.31 does not have
(`{"error":"unknown command \"gte\"; did you mean \"get\"?","kind":"refused"}`),
`port-forward`, which runs only through
[`/port-forward`](#post-apiv1clustersnameport-forward)
(`{"error":"kubectl port-forward runs only as 'kb port-forward POD [LOCAL:]REMOTE...', which listens on your machine","kind":"refused"}`),
`attach`, which runs only through
[`/exec/attach`](#post-apiv1clustersnameexecattach) with `verb=attach`
(`{"error":"kubectl attach runs only as 'kb attach -i POD', which stays attached until you stop it; to watch a container's output, use 'kb logs -f POD'","kind":"refused"}`),
connection and file-reading flags, the verbs `cp`,
`proxy`, `plugin`, `config`, `kustomize` and `edit`, `--raw`, `--edit`,
`create token`, `apply edit-last-applied` and
`cluster-info dump --output-directory` are refused with `403` and
`{"error": "<message>", "kind": "refused"}`, for example
`{"error": "flag --kubeconfig is not allowed: kbridge manages the cluster connection", "kind": "refused"}`
or `{"error": "kubectl cp is not supported through kbridge: to copy a file out, run 'kb exec -i POD -- cat FILE > FILE'", "kind": "refused"}`.
The attempt is audited as `refused`. The same check, `/stream`, `/exec/attach`,
and `/port-forward` included, runs before RBAC, and so does the refusal of a
namespace the connector reserves
(`{"error":"namespace \"kbridge\" is reserved for the kbridge connector","kind":"refused"}`),
which the connector reports when it registers. See
[rbac.md](rbac.md#refused-for-everyone) for why each is refused.

**Impersonation.** Commands run in the cluster as `kbridge:<email>`. For a
cluster whose connector lacks the capability the response is `503`
`{"error": "connector does not support impersonation: upgrade the connector for cluster <name>"}`.

### `POST /api/v1/clusters/{name}/stream`
Streams a follow/watch command (`logs -f`, `get -w`). Same request body as
`exec`, at most 1 MiB, except that `stdin` is ignored: a stream gives kubectl
no stdin, so a stream that names `-f -` is checked on its flags alone. RBAC
is checked before the stream starts (403 on denial). On success
returns `200` with a chunked response body that streams stdout and stderr, mixed, until the
command ends or the client disconnects (which cancels it). Status codes: `403`
denied by RBAC or a refused argument (see `/exec`), `404` cluster not found,
`503` connector disconnected, no open stream, or connector without impersonation
(`connector does not support impersonation: upgrade the connector for cluster <name>`),
`429` over `streams.max_concurrent`. The outcome is audited as `success`,
`failed`, or `canceled`. When the stream ends in an error, the
`X-Kbridge-Error` trailer holds the message and `X-Kbridge-Error-Kind` its
kind (`cluster_unavailable` when the connector disconnected, else
`unavailable`). A refusal by the connector's loopback proxy inside a stream is not
classified: it reaches the client as kubectl's own output and exit code.

### `POST /api/v1/clusters/{name}/exec/attach`
Opens an interactive exec or attach session over an HTTP/2 bidirectional
stream, distinct from the one-shot `/exec` and the streaming `/stream`
endpoints. It is the only route that runs `attach`.

**Query parameters:**

| Parameter | Required | Description |
|-----------|----------|-------------|
| `pod` | yes | Pod name |
| `container` | no | Container name (defaults to first container) |
| `namespace` | no | Kubernetes namespace |
| `verb` | no | `exec` (the default) or `attach`; any other value is a `400` |
| `command` | for `exec` (repeated) | Remote command and arguments, one per param; `attach` takes none (`400`) |
| `tty` | no | `true` to allocate a PTY |
| `rows` | no | Initial terminal height (rows) |
| `cols` | no | Initial terminal width (columns) |

**Auth:** `Authorization: Bearer <jwt>`. RBAC must grant the `exec` verb (or
`attach` for `verb=attach`) on `pods` for the target cluster and namespace.
`400` when `exec` has no `command` parameter.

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
`denied`, `refused`, or `canceled`, and the kubectl line as it ran
(`attach -i -t web -c app`).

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
`expires_in_days` of `0` or omitted means the token never expires
(`expires_at` is left out); otherwise it is 1 to 3650, and a negative or
larger value is a `400`. A new cluster name must be a DNS label, else `400`
`{"error":"cluster name must be 1-63 lowercase letters, digits and '-', starting and ending with a letter or digit, such as prod-us-east"}`;
a cluster that already exists keeps getting tokens under its name.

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
  `api-resources`, `api-versions`, `auth` (`auth reconcile` is checked as `apply`). Rules
  that allow nothing (an empty `namespaces`, `resources` or `verbs`) are left out. Both are
  omitted when RBAC is off.
- `default_role`: true when `roles` came from the policy `default`, not a binding.
- `last_command`, `last_cluster`, `last_command_at`: the latest audit entry; omitted when the user has none.
- `denied_7d`: denied commands in the last 7 days.
- `sign_in`: `password` or `token` (a token user, typically an AI agent or a CI job).
- For a token user that has been issued a token: `token_prefix`, `token_expires_at`,
  `token_last_used_at` (omitted until first use; updated at most once a minute) and `token_revoked`, all about the newest
  token; during a rotation's grace also `retiring_token_prefix` and `retiring_token_ends_at`.
  The token itself is never listed.

### `POST /api/v1/admin/users`
Body: `{"email","name","password","is_active?"}` for a password user. The
password must be at least 12 characters, else `400`.

Body: `{"email","name","token":true,"expires_in_days?","is_active?"}` for a
token user, which signs in with a user token (`kbu_…`) and has no password.
`expires_in_days` is 1 to 365, `30` when `0` or omitted. Returns the user with
its first token **once**: `{…user, sign_in: "token", token, token_prefix,
token_expires_at}`. A `password` with `token`, or `expires_in_days` without
it, is a `400`.

The email is stored trimmed and lower-cased, and compared ignoring case:
`DEV@Example.com` beside `dev@example.com` is `409`
`{"error":"email already in use","kind":"usage"}`. A value that is not a bare address with a
dotted domain is `400` `{"error":"email must look like name@example.com","kind":"usage"}`, one
longer than 254 characters `400` `email must be at most 254 characters`; a
password of only spaces is `400` `{"error":"password cannot be only spaces","kind":"usage"}`.

### `POST /api/v1/admin/users/{id}/token`
Body: `{"expires_in_days?","grace_hours?"}`, or none for both defaults. Issues a token user a new token
and returns it **once**:

```json
{
  "token": "kbu_…",
  "token_prefix": "kbu_AbCd",
  "expires_at": "<RFC3339>",
  "retiring_token_prefix": "<omitted when no token is retiring>",
  "retiring_token_ends_at": "<RFC3339; omitted with it>"
}
```

`expires_in_days` is 1 to 365, `30` when `0` or omitted. The current token
keeps working for `grace_hours` (0 to 168, `24` when omitted; `0` ends it at
once), never past its own expiry; a token already retiring ends at once.
`400` for a value out of range, a password user, or the admin account; `404`
for an unknown user.

### `DELETE /api/v1/admin/users/{id}/token`
Ends every token of a token user at once, including one in its rotation grace.
`204` on success, `400` for a password user or the admin account, `404` for an
unknown user. Issue a new one with `POST` on the same path.

### `PUT /api/v1/admin/users/{id}`
Body: any of `{"name","is_active","password"}`. A `password` must be at least
12 characters and not only spaces, else `400`. `404` if not found. `is_admin`
is not settable; only the seeded admin account has it. `is_active: false` is
`409` for an account whose loss would lock admins out (below); renaming it
or changing its password works.

### `DELETE /api/v1/admin/users/{id}`
Deletes the user. Idempotent: `200` for an id that is already gone. The
user's sessions are refused from its next request. `409` when deleting would
lock admins out:

- the seeded admin (`auth.admin_email`, any case):
  `{"error":"<email> is the seeded admin account and cannot be deleted or disabled; change its password instead"}`;
- the last active admin:
  `{"error":"<email> is the last active admin account; deleting or disabling it would lock every admin out"}`.

## Admin — clusters

### `GET /api/v1/admin/clusters`
Every known cluster, sorted by name. Returns:

```json
{ "clusters": [ {
  "name": "prod",
  "status": "connected",
  "last_heartbeat": "<RFC3339 of the connector's last heartbeat; null when no connector is registered>",
  "ever_connected": true,
  "token_revoked": true,
  "created_at": "<RFC3339>"
} ] }
```

`token_revoked` is present, `true`, when the cluster's connector was
disconnected because its token was revoked; `last_heartbeat` then keeps that
connector's last heartbeat. Both last until a connector registers again or
the control plane restarts.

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

## Admin — policy

### `GET /api/v1/admin/policy`
The RBAC policy the control plane has loaded, roles in file order:

```json
{
  "version": "3f2a9c1e",
  "loaded_at": "<RFC3339>",
  "default": "viewer",
  "roles": [ {
    "name": "developer",
    "rules": [ {"clusters": ["dev-*"], "namespaces": ["*"], "resources": ["pods"], "verbs": ["get", "logs"]} ],
    "cluster_access": [ {"clusters": ["dev-*"], "cluster_role": "view", "namespaces": [], "cluster_wide": true} ],
    "subjects": ["*@dev.corp.com"]
  } ]
}
```

`version` is a short hash of the policy the control plane has loaded; it
changes when the policy changes. `loaded_at` is when it was loaded. A reload
that fails keeps the previous policy, so both stay as they were. `default` is
`""` when the policy has none. `subjects` are the binding subjects, patterns
included, that list the role, in file order. With RBAC off: `{"version":
"none", "default": "", "roles": []}`.

## Admin — audit

### `GET /api/v1/admin/audit`
Query params: `user`, `cluster`, `status`, `namespace` (exact), `command`
(case-insensitive substring, first 200 characters), `from`/`to` (RFC3339),
`page`, `per_page` (max 200). A `status` other than `success`, `failed`,
`denied`, `refused`, `timeout` or `canceled` is `400`. Returns `{logs, total, page, per_page}`, newest first;
`logs` is `null`, not `[]`, when nothing matches.
An entry's `namespace` is the one kbridge enforced: the command's `-n`/`--namespace`, else the
request's `namespace` field, else `default`; `*` for `-A`.
