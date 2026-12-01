# CLI Reference

The `kb` CLI talks to the control plane over REST. Configuration lives in
`~/.kbridge/config.yaml` (see [configuration](configuration.md)). `make build`
also creates a `kbridge` symlink to it; the installer installs `kb` only. An
AI agent or a CI job runs `kb` with two environment variables instead of a login;
see [Using kb from an AI agent or CI](agents.md).

**kubectl by default.** The first argument decides what runs: the management
commands `login`, `logout`, `status`, `whoami`, `clusters` (alias `cluster`),
and `admin` run locally; **anything else is sent to kubectl** on the active cluster. So
`kb get pods` runs kubectl, while `kb admin users list` runs the admin command.
Use `kb kubectl …` (or `kb k …`) to force kubectl when a name would otherwise
collide.

## Authentication

### `kb login`
Prompts for the control plane URL (if unset), email, and password; stores the
control plane URL with the access and refresh tokens. With no terminal it
reads the answers from stdin, one per line, and fails at once (exit 10) when
there are none. With `KBRIDGE_TOKEN` set it says the token is the sign-in and
exits 0.

```bash
kb login
```

The stored session is sent only to the control plane it was created for. With
`KBRIDGE_URL` set to another one, `kb` reports
`not signed in to <url>: the stored session is for another control plane; run 'kb login' or set KBRIDGE_TOKEN`
and exits 11.

`KBRIDGE_URL=<other> kb login` signs in to that other control plane and saves
its URL with the new session, replacing the stored URL and session. The URL is
written only when the sign-in succeeds, so a session is never stored with the
wrong control plane.

### `kb whoami`
Shows the account `kb` is signed in as, how it signs in, its roles, and the
clusters and namespaces they allow. `-o json` prints the
[`GET /api/v1/me`](api.md#get-apiv1me) response.

```bash
kb whoami
# dev@example.com (Dev)
# Signs in with: password
# Roles: viewer (default role)
# Access: cluster *, namespaces *, read-write
```

A role that lists the `auth` verb shows as `read-write`, because
`kubectl auth reconcile` writes RBAC; the default `viewer` lists it for
`kb auth whoami`. `kb auth whoami` shows the name the cluster sees instead.

### Change your password
There is no `kb` command for it yet; call the API with the access token
`kb login` saved in `~/.kbridge/config.yaml`. Do it after your first login if
an admin chose your password:

```bash
TOKEN=$(awk '/^token:/{print $2}' ~/.kbridge/config.yaml)
curl -X POST https://<control-plane>/api/v1/auth/change-password \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"current_password":"<pw>","new_password":"<new password>"}'
# {"message":"password changed"}
```

A `401` means the access token expired: run `kb login` and try again.

### `kb logout`
Invalidates the refresh token on the control plane that issued it, the URL in
the config file, also when `KBRIDGE_URL` names another one, and clears the
local token.

## Clusters

### `kb clusters list` (alias `ls`)
Lists every cluster the control plane knows, sorted by name, and its status
(`-o json` for the API response).
A cluster with no connector registered (for example right after a control plane
restart, until its connector reconnects) shows `disconnected`.

```bash
kb clusters list
```

### `kb clusters use <name>`
Sets the active cluster for subsequent `kubectl` commands.

```bash
kb clusters use dev-cluster
```

### `--cluster` and `KBRIDGE_CLUSTER`
Run one command on another cluster without changing the active one:
`kb get pods --cluster staging`, or `KBRIDGE_CLUSTER=staging` for every
command in a shell. `--cluster` wins over `KBRIDGE_CLUSTER`, which wins over
`kb clusters use`. `kb` reads `--cluster` only before a `--`: in
`kb exec web -- tool --cluster x` it goes to `tool`. The `kb admin` commands
keep their own `--cluster` filter and ignore `KBRIDGE_CLUSTER`.

## Running commands

### `kb <args...>` (explicit: `kb kubectl …` / `kb k …`)
Runs a kubectl command on the active cluster via the control plane. Standard kubectl
syntax and flags work; access is checked against the RBAC policy. No `kubectl`
keyword is needed — it's the default for any non-management command.

```bash
kb get pods -A
kb logs deploy/api -n prod
kb edit configmap app-config
kb get nodes
```

**Editing (`kb edit`).** The editor comes from `KUBE_EDITOR`, `EDITOR` or
`VISUAL` (default `vi`). It may take arguments (`KUBE_EDITOR="code --wait"`).
As with kubectl, a value with a quote or backslash is run by `sh`, so shell
quoting works (`KUBE_EDITOR='sed -i s/replicas:\ 1/replicas:\ 2/'`); any other
value is split on spaces. On Windows the value is always split on spaces.
`kb edit` needs a terminal; without one it exits 10 and points at
`kb apply -f -`. It reads the object, opens it, and saves it with `apply`, so the audit
log records it as `apply -f -`, kubectl may warn about a missing
`last-applied-configuration` annotation the first time, and when something
else changed the object meanwhile the save fails with a `Conflict`: run
`kb edit` again.

**Local manifests (`-f`).** kubectl runs on the connector, so the CLI reads local
`-f` inputs — files, directories (`-R` to recurse) and `-` (stdin) — and sends
their contents along. `http(s)` URLs are fetched by the CLI (10 MiB limit).
Kustomize (`-k`) is not supported; pipe it instead:

```bash
kb apply -f app.yaml
kb apply -R -f ./manifests
kubectl kustomize ./overlay | kb apply -f -
```

**Default namespace.** Without `-n`, commands run in the `default` namespace, as
with plain kubectl. Only kubectl's own `-n`/`--namespace` counts, in any form
(`-n x`, `-nx`, `--namespace=x`), and only before `--`: in
`kb exec web -- grep -n web /f` the namespace is `default`.

**One-shot commands.** A command without a follow/watch flag and without
`exec -i`/`-it` is one-shot: the connector runs it and `kb` prints the output when
it ends. It may run for up to 5 minutes, or for `KBRIDGE_TIMEOUT` (`1s` to
`5m`); then the connector stops it and `kb` prints
`Error: command execution timed out` and exits 15 (`kb admin audit` shows it
as `timeout`). Output it printed before that is not shown. A process it
started in a container may keep running.
The connector runs one-shot commands for a cluster one at a
time, so while one runs, every other user's one-shot command on that cluster
waits. Stopping `kb` (Ctrl-C) does not stop the command on the connector. Run
anything that may not end quickly, such as a `sleep`, a migration or a
`tail -f`, with `kb exec -i`.

**`-h` and `--help` belong to `kb`.** Even after `--`, `kb` takes them and
prints its own help: `kb exec web -- ls -h /` shows `kb` help. Wrap the
command in a shell to pass them on: `kb exec web -- sh -c 'ls -h /'`.

**Streaming (`logs -f` / `get -w`).** When the command uses a follow/watch flag
(`logs -f`/`--follow`, or `-w`/`--watch` on any command), the CLI streams output
live until you stop it with Ctrl-C and exits with kubectl's exit code. An
HTTP proxy in front of the control plane cuts a stream that is quiet for its
idle timeout; see [production install](production-install.md#why-not-an-http-ingress):

```bash
kb logs -f deploy/api -n prod    # tail logs live
kb get pods -w                   # watch resource changes
```

**Interactive exec (`exec -it`).** `kb exec` opens an interactive session on
a pod. Use `-it` for a full TTY (terminal resize, full-screen apps like `vim`
or `htop`); use `-i` alone for stdin-only (no TTY). Both go through the
interactive path. Without `-i` or `-t`, `kb exec` falls back to the one-shot
path (same as `kb exec`). The `--` separator is required to pass flags to the
remote command instead of to `kb` itself. Ctrl-C and Ctrl-D are forwarded to
the remote shell, not to the CLI. kbridge sets no inactivity timeout on the
session; a proxy in front of the control plane may (see
[production install](production-install.md#why-not-an-http-ingress)).
In a script or a pipe, where stdin is not a terminal, `kb exec -it` prints
`warning: no terminal on stdin, running without -t` and runs as `-i`.

```bash
kb exec -it <pod> -- sh                          # interactive shell (full TTY)
kb exec -it <pod> -c <container> -- bash         # specific container
kb exec -it <pod> -n <namespace> -- sh           # specific namespace
kb exec -i <pod> -- sh -c "cat /etc/hosts"       # stdin, no TTY
```

### `kb port-forward <pod> [LOCAL:REMOTE ...]`
Opens local TCP listeners that tunnel to the pod's ports through the control plane. Each
port spec can be `LOCAL:REMOTE` (fixed local port), bare `REMOTE` (local equals
remote), or `:REMOTE` (OS-assigned random local port). Multiple ports can be
forwarded in a single command. List each remote port once: a remote port
listed twice makes the command hang. Any TCP-based protocol works (Postgres, Redis,
HTTP, etc.). Binds localhost only (v1). Press Ctrl-C to stop all listeners.
kbridge sets no inactivity timeout, so the session stays open until you stop
it; a proxy in front of the control plane may set one (see
[production install](production-install.md#why-not-an-http-ingress)).

```bash
kb port-forward deploy/db 5432:5432              # fixed local port
kb port-forward deploy/redis 6379                # local = remote
kb port-forward deploy/db :5432 :6379            # random local ports
kb port-forward deploy/db 5432:5432 -n prod      # specific namespace
kb port-forward deploy/db 5432:5432 6379:6379    # multiple ports at once
```

### `kb status`
Shows the control plane URL, whether it answers, and the selected cluster with
its status (`-o json` for `control_plane`, `cluster`, `connected` and
`cluster_status`). It does not show who you are (run `kb whoami`), and after
`kb logout` it still reports the control plane as reachable; a command that
answers `authentication required` is the cue to run `kb login`.

## When a command is refused

A refusal comes from kbridge's policy, from the cluster's RBAC, or from a
rule kbridge applies to everyone. The error text tells you which.

**kbridge's policy** refused it before it reached the cluster:

```text
Error: permission denied: delete pod in namespace "kube-system" on cluster "prod-us-east" is not allowed for dev@example.com; ask a kbridge admin to extend your role
```

Your role does not allow that verb, resource or namespace. Ask a kbridge
admin to extend your role, and give them the message.

**The cluster's RBAC** refused it after kbridge allowed it:

```text
Error from server (Forbidden): pods "x" is forbidden: User "kbridge:dev@example.com" cannot delete resource "pods" in API group "" in the namespace "default"
```

Your role allows it, but the cluster has no binding that lets
`kbridge:<your email>` do it there. Ask the admin to add `clusterAccess` for
that namespace to your role.

**A rule kbridge applies to everyone** says the namespace `is reserved for
the kbridge connector`, or that a flag, verb or request `is not allowed` through
kbridge:

```text
Error: reading secrets across all namespaces is not allowed through kbridge
```

No role change unblocks these; see the list below. On a stream (`logs -f`,
`exec -i`/`-it`, `port-forward`) the same refusal comes from the cluster as
`Error from server (Forbidden): namespace "kbridge" is reserved for the kbridge connector ...`
and exits 1.

Before you ask, check three things:

- **Type the resource the way your role lists it.** `resources: ["pods"]`
  admits `kb get pods`, not `kb get pod` or `kb get po`. The error repeats the
  word you typed.
- **Put flags after the resource**, or write a value flag as `--flag=value`.
  Before the resource, kbridge takes the word after a flag it does not know,
  even a true/false flag such as `--no-headers`, as that flag's value:
  `kb get --no-headers pods` has no resource, and a role that lists resources
  refuses it. See
  [rbac.md](rbac.md#how-a-kubectl-command-maps-to-a-request).
- **See who the cluster thinks you are** (the default `viewer` role allows
  it):

  ```bash
  kb auth whoami
  # ATTRIBUTE                   VALUE
  # Username                    kbridge:dev@example.com
  # Groups                      [system:authenticated]
  # Extra: kbridge-request-id   [req-3fd7b2927b14dc01]
  ```

Some commands kbridge refuses for everyone, whatever the role: connection and
file flags such as `--server` or `--kubeconfig`, verbs such as `cp`, `proxy`
and `config`, and anything in the connector's own namespace. See
[security.md](security.md#layer-2--the-connector-what-kubectl-can-actually-do)
for the full list. Admins: [rbac.md](rbac.md) says how a command maps to a
rule and how to add `clusterAccess`.

## Admin (requires the kbridge admin account)

### `kb admin users list` (alias `ls`)
Lists all users. The `SIGN-IN` column says `password`, or `token` with when
the token expires, `(revoked)`, and during a rotation's grace when the old
token ends. `-o json` prints the API response.

### `kb admin users create`
Creates a user. A person gets a first password of at least 12 characters,
prompted for if `--password` is omitted. An AI agent or a CI job gets a user
token with `--token`, printed once; see [agents.md](agents.md).

```bash
kb admin users create --email dev@corp.com --name "Dev User"
kb admin users create --email deploy-bot@corp.com --name "Deploy bot" --token
```

| Flag | Description |
|------|-------------|
| `--email` | User email (required) |
| `--name` | Display name (required) |
| `--password` | First password, at least 12 characters (prompted if omitted) |
| `--token` | Sign in with a user token, not a password; cannot be used with `--password` |
| `--expires-in-days` | With `--token`: days until the token expires, 1 to 365 (default 30) |
| `-o json` | Print the API response, which holds the token |

### `kb admin users token rotate <email>` / `revoke <email>`
`rotate` issues a token user a new token and prints it once. The old token
keeps working for `--grace` (whole hours, `0h` to `168h`, default `24h`;
`0h` ends it at once), never past its own expiry. `--expires-in-days` sets the
new token's expiry (1 to 365, default 30); `-o json` prints the API response.
`revoke` ends every token of the user at once; the account stays.

```bash
kb admin users token rotate deploy-bot@corp.com --grace 1h
kb admin users token revoke deploy-bot@corp.com
```

### `kb admin connector-tokens` (alias `tokens`)
Manage the tokens connectors use to register. Subcommands: `create`, `list`, `revoke`.

```bash
# Generate a token for a cluster (printed once — set it as the connector's control_plane.token)
kb admin connector-tokens create --cluster prod-us-east --description "prod connector"
kb admin connector-tokens create --cluster dev --expires-in-days 90

# List tokens (shows the prefix, never the secret)
kb admin connector-tokens list
kb admin connector-tokens list --cluster prod-us-east

# Revoke a token by ID
kb admin connector-tokens revoke <id>
```

| `create` flag | Description |
|---------------|-------------|
| `--cluster` | Cluster the token is bound to (required) |
| `--description` | Optional description |
| `--expires-in-days` | Optional expiry, 1 to 3650 days (0 = no expiry; a negative value is refused) |

`list` takes `-o json`. A connector token connects a cluster; `kb` refuses it in
`KBRIDGE_TOKEN`, and a user token cannot register a connector.

### `kb admin audit`
Shows the command audit log, newest first.

```bash
kb admin audit
kb admin audit --user dev@corp.com --status denied
kb admin audit --cluster prod --limit 100
```

| Flag | Description | Default |
|------|-------------|---------|
| `--user` | Filter by user email | — |
| `--cluster` | Filter by cluster name | — |
| `--status` | `success` / `failed` / `denied` / `timeout` / `canceled` | — |
| `--limit` | Max entries | 50 |

A command that hits its timeout is recorded as `timeout` with exit code `-1`,
and so is one the connector did not answer within the command's timeout plus 5 s.
A command refused by a rule kbridge applies to everyone is `denied`. `-o json`
prints the API response.
The table shows time, user, cluster, status, exit code and command; the
namespace, duration and client IP are in the API response only.

### `kb admin rbac status`
Shows, per cluster, whether the RoleBindings the connector manages match the
policy's `clusterAccess`: columns `CLUSTER`, `VERSION` (hash of the desired
bindings), `STATE` (`in sync` or `drift`), `ERRORS` and `REPORTED` (when the
connector last reported). Each error is listed under its row with the command that
fixes it, for example the Pod Security label a namespace is missing. `-o json`
prints the API response. See
[rbac.md](rbac.md#cluster-bindings-clusteraccess).

## Global behaviour

- A `401` response means your token expired — run `kb login` again.
- Permission errors (`403`) come from the RBAC policy; see [When a command is refused](#when-a-command-is-refused).

### Exit codes

`kb` exits with kubectl's, or the remote command's, own exit code when the
command ran. When kbridge stopped it, the code says why:

| Exit | Kind | Meaning |
|---|---|---|
| 10 | `usage` | `kb` was called wrong, or a setting is missing or invalid |
| 11 | `unauthenticated` | not signed in, or the token is wrong, expired or revoked |
| 12 | `denied` | the kbridge policy does not allow it |
| 13 | `refused` | a rule kbridge applies to everyone |
| 14 | `cluster_unavailable` | unknown cluster, or its connector is not connected |
| 15 | `timeout` | the command ran out of time |
| 16 | `unavailable` | the control plane cannot be reached or failed |

An error on your own machine that `kb` cannot classify, such as an editor that
fails or a manifest file that does not parse, also exits 10: `kb` could not run
the command locally. Read the message and fix the command; do not retry it
unchanged.

`KBRIDGE_ERROR_FORMAT=json` prints such a failure as one JSON object, the last
line on stderr, `{"error":{"kind":"denied","message":"...","retryable":false}}`;
warning lines may come before it. A remote
command under `kb exec` can exit 10 to 16 on its own, and a refusal inside a
stream exits 1 like the command's own failure; see
[agents.md](agents.md#limits-to-know).

### Environment variables

| Variable | Meaning |
|---|---|
| `KBRIDGE_URL` | control plane URL, instead of the config file's. With a token or session, an `http://` URL whose host is not loopback gets one `warning:` line on stderr |
| `KBRIDGE_TOKEN` / `KBRIDGE_TOKEN_FILE` | user token, or a regular file of at most 4 KiB holding it; with either, `kb` reads and writes no config file |
| `KBRIDGE_CLUSTER` | cluster for every command; `--cluster` wins |
| `KBRIDGE_CLI_CONFIG` | config file path, instead of `~/.kbridge/config.yaml`. Not `KBRIDGE_CONFIG`, which names the control plane's or connector's own file |
| `KBRIDGE_TIMEOUT` | one-shot command timeout, `1s` to `5m` (default `5m`) |
| `KBRIDGE_ERROR_FORMAT` | `json` for JSON errors; unset for text |
| `KUBE_EDITOR`, `EDITOR`, `VISUAL` | editor for `kb edit` |
| `SSL_CERT_FILE` | CA file for a control plane with a private CA (Linux) |
