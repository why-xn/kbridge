# CLI Reference

The `kb` CLI talks to the control plane over REST. Configuration lives in
`~/.kbridge/config.yaml` (see [configuration](configuration.md)). `make build`
also creates a `kbridge` symlink to it; the installer installs `kb` only. An
AI agent or a CI job runs `kb` with two environment variables instead of a login;
see [Using kb from an AI agent or CI](agents.md).

**kubectl by default.** The first argument decides what runs: the management
commands `login`, `logout`, `status`, `whoami`, `clusters` (alias `cluster`),
`admin` and `completion` (shell completion scripts: `kb completion bash`) run locally; **anything else is sent to kubectl** on the active cluster. So
`kb get pods` runs kubectl, while `kb admin users list` runs the admin command.
Use `kb kubectl …` (or `kb k …`) to force kubectl when a name would otherwise
collide. A first word that is neither a `kb` command nor a kubectl v1.31
command is refused before anything is sent (exit 13), with the closest of
each:

```text
kb logn
# Error: unknown command "logn": did you mean "kb login" or "kb logs"? Run 'kb --help' for kb's own commands
```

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
# Access: cluster *, namespaces *, read-only
```

There is one `Access:` line per cluster and level. `read-only` means every
verb the roles grant there only reads (`auth` included: `auth reconcile` is
checked as `apply`); `read-write` means at least one rule may write, not that
every resource may be written: the console's Roles screen and
`GET /api/v1/admin/policy` show the rules. `kb whoami` shows kbridge's policy
only. `kb auth can-i` and `kb auth whoami` ask the cluster, which checks its
own RBAC for the name it sees (`kbridge:<email>`). A command must pass both:
kbridge's policy first (exit 12 when it refuses), then the cluster's
(`Error from server (Forbidden)`, exit 1).

### Change your password
There is no `kb` command for it yet; call the API with the access token
`kb login` saved in `~/.kbridge/config.yaml`. Do it after your first login if
an admin chose your password. The new one needs at least 12 characters:

```bash
TOKEN=$(awk '/^token:/{print $2}' ~/.kbridge/config.yaml)
curl -X POST https://<control-plane>/api/v1/auth/change-password \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"current_password":"<pw>","new_password":"<new password>"}'
# {"message":"password changed"}
```

A `401` `{"error":"the current password is wrong: nothing was changed",…}`
means the current password is wrong. A `401` `{"error":"invalid or expired token",…}` means the
access token expired: run `kb login`, read the token again and retry.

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
keyword is needed — it's the default for any non-management command. `kb`
reads the line with kubectl v1.31's own flag tables first and refuses
locally, before it reads a file or sends anything, what the control plane
would refuse: a flag kubectl v1.31 does not have for that command is exit 13
(see [rbac.md](rbac.md#flags)):

```text
kb get pods --frob
# Error: unknown flag --frob for kubectl get: kbridge passes on only the flags kubectl v1.31 has; its flags are listed at https://kubernetes.io/docs/reference/kubectl/generated/kubectl_get/
kb get pods --namspace team-a
# Error: unknown flag --namspace for kubectl get: kbridge passes on only the flags kubectl v1.31 has; did you mean --namespace?; its flags are listed at https://kubernetes.io/docs/reference/kubectl/generated/kubectl_get/
```

`kb <verb> --help` prints kb's own form for the verbs `kb` runs its own way
(`port-forward`, with `--address`; interactive `exec`; `attach`) and, for any
other verb, the link to kubectl's reference for its flags. `kb --help` lists
the environment variables and the exit codes.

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
It does so only where kubectl reads `-f` as `--filename` (`-f x`, `-fx`,
`-f=x`, `--filename=x`), before a real `--`: `logs -f` is `--follow`, and in
`kb exec web -- tail -f app.log` the words after `--` reach the container
untouched and no local file is read. The control plane checks every object as
its own kind in its own namespace, so a role on deployments can apply a
Deployment; if one object is not covered, nothing is applied (exit 12). It
hands kubectl its own copy of the objects, without comments; a manifest it
cannot read one way only (a duplicate key, a YAML tag) is refused (exit 13)
with the file and line to fix:

```text
kb apply -f dup.yaml
# Error: the manifest in dup.yaml, line 5: the key "name" twice in one mapping; YAML forbids duplicate keys, remove one
```

See [rbac.md](rbac.md#manifests--f).
Kustomize (`-k`) is not supported; pipe it instead:

```bash
kb apply -f app.yaml
kb apply -R -f ./manifests
kubectl kustomize ./overlay | kb apply -f -
```

**Default namespace.** Without `-n`, commands run in the `default` namespace, as
with plain kubectl. Only kubectl's own `-n`/`--namespace` counts, in any form
(`-n x`, `-nx`, `-n=x`, `--namespace=x`), before or after the verb, and only before
`--`: in `kb exec web -- grep -n web /f` the namespace is `default`, and so it
is in `kb get pod/x -- secret/y -n team-a`.

**One-shot commands.** A command without a follow/watch flag and without
`exec -i`/`-it` is one-shot: the connector runs it and `kb` prints the output when
it ends, kubectl's stdout on stdout and its stderr (warnings,
`No resources found`, `Error from server`) on stderr, so
`kb get pods -o json 2>/dev/null | jq` reads clean JSON. Its output, stdout
and stderr together, may be at most 3 MiB: a command that prints more is
stopped at once and refused (exit 13) with
`output is larger than 3 MiB for a one-shot command; narrow the query, or to copy a file run 'kb exec -i POD -- cat FILE > FILE' and check it with 'kb exec POD -- sha256sum FILE'`.
To copy a file out, use the interactive path, which streams byte for byte:
`kb exec -i web -- cat /data/dump > dump` (`kb cp` is refused);
`kb exec -i web -- tar cf - /data > data.tar` copies a directory. Streams have
no flow control yet, so that is reliable only for small files: from around
5 MB a copy can stop with `Error: canceled` (exit 16), never with a silently
short file, when the file is read faster than `kb` receives it. For a larger
file compress it in the pod first,
`kb exec -i web -- gzip -c /data/dump > dump.gz`, or copy it in pieces, and
always compare `kb exec web -- sha256sum /data/dump` with the copy.
A one-shot command may run for up to 5 minutes, or for `KBRIDGE_TIMEOUT` (`1s`
to `5m`); then the connector stops it and `kb` prints
`Error: command timed out after 5m0s` and exits 15 (`kb admin audit` shows it
as `timeout`). Output it printed before that is not shown.
Stopping `kb` (Ctrl-C, or a harness killing it) stops the command too: the
control plane tells the connector, which kills its kubectl, and the audit log
shows it as `canceled`. A process the command started in a container keeps
running after its `kubectl exec` ends, at a timeout too: Kubernetes does not
stop it. The connector runs up to 4 one-shot commands for a cluster at once;
a fifth, from any user, waits for a free slot, and that wait counts in its
timeout. A command stopped while it waits never starts. One that finds no
free slot within its timeout exits 15 with
`the cluster is busy: it already runs 4 commands and none ended within 5m0s; try again shortly`
(a connector before v0.4.0 runs one at a time and lets a stopped command run
to its timeout). A one-shot `kb` writes nothing until its command ends, so a
reader that goes away (`kb exec web -- tail -f x | head -c0`) is noticed only
then, at the latest at the timeout; a stream (`logs -f`, `exec -i`) exits at
its first write after the reader is gone. Run anything that may not end
quickly, such as a `sleep`, a migration or a `tail -f`, with `kb exec -i`.
`rollout status`, `wait` and `drain` wait for the cluster and hold one of the 4
slots while they do: give them a `--timeout`, such as
`kb rollout status deploy/web -n team-a --timeout=60s`. `kb attach` without `-i` or `-t` would never end,
so it is refused (exit 13) with
`kubectl attach runs only as 'kb attach -i POD', which stays attached until you stop it; to watch a container's output, use 'kb logs -f POD'`.

**`-h` and `--help` before `--` belong to `kb`**, which prints its own help.
After `--` they belong to the container command: `kb exec web -- ls -h /`
runs `ls -h /`.

**Streaming (`logs -f` / `get -w`).** When the command uses a follow/watch flag
(`logs -f`/`--follow`, or `-w`/`--watch` on any command), the CLI streams output
live until you stop it with Ctrl-C and exits with kubectl's exit code.
kubectl's stdout and stderr arrive as one stream, on `kb`'s stdout. An
HTTP proxy in front of the control plane cuts a stream that is quiet for its
idle timeout; see [production install](production-install.md#why-not-an-http-ingress):

```bash
kb logs -f deploy/api -n prod    # tail logs live
kb get pods -w                   # watch resource changes
```

**Interactive exec (`exec -it`).** `kb exec` opens an interactive session on
a pod. Use `-it` for a full TTY (terminal resize, full-screen apps like `vim`
or `htop`); use `-i` alone for stdin-only (no TTY). Both go through the
interactive path. Without `-i` or `-t`, `kb exec` runs on the one-shot
path. The interactive path takes `-n` and `-c` in any of kubectl's spellings,
before or after the verb (`kb -n team exec -it web -- sh`, `-itn team`), and
the command after `--`, which it needs. Any other flag, or a missing
command, is a usage error (exit 10) that shows the form it runs:

```text
kb exec -it -q web -- sh
# Error: flag --quiet is not supported by an interactive kb exec: kb exec [-n NAMESPACE] [-c CONTAINER] -i|-t POD -- COMMAND...
kb exec -it web
# Error: kb exec needs one pod, and the command after --: kb exec [-n NAMESPACE] [-c CONTAINER] -i|-t POD -- COMMAND...
```

Ctrl-C and Ctrl-D are forwarded to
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

**Interactive attach (`attach -it`).** `kb attach -i POD` (`-it` for a TTY)
joins the container's main process on the same interactive path: its output
on your terminal, your input on its stdin, until it exits or you stop `kb`.
It takes `-n` and `-c` like `kb exec`, and no command. Any other flag, or a
command after `--`, is a usage error (exit 10) that shows the form,
`kb attach [-n NAMESPACE] [-c CONTAINER] -i|-t POD`. Your input reaches the
process only if its container was started with `stdin: true`, and `kb` detaches
when your stdin closes, so `echo hi | kb attach -i POD` may end before the
answer arrives. A pod or container that does not exist gets kubectl's reason
(`Error from server (NotFound): pods "nope" not found`, exit 1). To watch the
output only, use `kb logs -f POD`.

### `kb port-forward <pod> [LOCAL:REMOTE ...]`
Opens local TCP listeners that tunnel to the pod's ports through the control plane. Each
port spec can be `LOCAL:REMOTE` (fixed local port), bare `REMOTE` (local equals
remote), or `:REMOTE` (OS-assigned random local port). Multiple ports can be
forwarded in a single command. List each remote port once: a remote port
listed twice makes the command hang. Any TCP-based protocol works (Postgres, Redis,
HTTP, etc.). It listens on `127.0.0.1`; `--address` binds other addresses on
your machine instead (IP addresses or `localhost`, separated by commas, as
kubectl takes them). `-n` may come before or after the verb. Any other flag,
or a line without a pod and a port, is a usage error (exit 10) that shows the
form it runs, `kb port-forward [-n NAMESPACE] [--address ADDR,...] POD [LOCAL:]REMOTE...`.
Press Ctrl-C to stop all listeners. A forward kubectl cannot open fails with
kubectl's reason (`Error: port-forward failed: kubectl port-forward did not establish all ports: Error from server (NotFound): pods "nope" not found`,
exit 1); a connector that goes away ends it with exit 14.
kbridge sets no inactivity timeout, so the session stays open until you stop
it; a proxy in front of the control plane may set one (see
[production install](production-install.md#why-not-an-http-ingress)).

```bash
kb port-forward deploy/db 5432:5432              # fixed local port
kb port-forward deploy/redis 6379                # local = remote
kb port-forward deploy/db :5432 :6379            # random local ports
kb port-forward deploy/db 5432:5432 -n prod      # specific namespace
kb port-forward deploy/db 5432:5432 6379:6379    # multiple ports at once
kb port-forward --address 0.0.0.0 deploy/db 5432 # reachable from other machines
```

### `kb status`
Shows the control plane URL, whether it answers, and the selected cluster with
its status (`-o json` for `control_plane`, `cluster`, `connected` and
`cluster_status`). It does not show who you are (run `kb whoami`), and after
`kb logout` it still reports the control plane as reachable; a command that
answers `authentication required` is the cue to run `kb login`.

## When a command is refused

A refusal comes from kbridge's policy, from a rule kbridge applies to
everyone, or from the cluster's RBAC. The exit code and the error text tell
you which.

**kbridge's policy** refused it before it reached the cluster (exit 12,
`denied`):

```text
Error: permission denied: delete pods in namespace "kube-system" on cluster "prod-us-east" is not allowed for dev@example.com; ask a kbridge admin to extend your role
```

Your role does not allow that verb, resource or namespace. The message names
the resource by its plural and the first one your role does not allow: a
command is checked for every resource it names (`kb get pods,svc`,
`kb get pod/a secret/b`), so one of them is enough. A manifest is checked
object by object, and the denial lists every object your role does not cover
and ends `nothing was applied: remove these objects from the manifest, or ask
a kbridge admin to extend your role` (`nothing was deleted: …` for
`delete -f`; for a read such as `get -f` only the advice). Ask a kbridge admin to extend your
role, and give them the message.

**A rule kbridge applies to everyone** refused it (exit 13, `refused`): a
command or flag kubectl v1.31 does not have, a flag, verb or manifest kbridge
does not pass on, or a namespace `reserved for the kbridge connector`:

```text
Error: unknown command "gte": did you mean "kb get"? Run 'kb --help' for kb's own commands
Error: flag --raw is not allowed: it sends a request to any API path, past kbridge's policy; use the kubectl command for the object instead, such as 'kb get pods -n <namespace>'
Error: the manifest in dup.yaml, line 5: the key "name" twice in one mapping; YAML forbids duplicate keys, remove one
Error: namespace "kbridge" is reserved for the kbridge connector
```

No role change unblocks these. The message says what to do instead: fix the
spelling, write the command another way, or fix the manifest at the line it
names. [rbac.md](rbac.md#refused-for-everyone) lists them. A reserved
namespace is refused this way on every path, streams included. A refusal by
the connector inside a stream (`logs -f`, `get -w`), such as the cluster-wide
secrets watch, comes from the cluster as kubectl's own error and exits 1:
`Error from server (Forbidden): reading secrets across all namespaces is not allowed through kbridge (get secrets)`.

**The cluster's RBAC** refused it after kbridge allowed it (kubectl's own
error, exit 1):

```text
Error from server (Forbidden): pods "x" is forbidden: User "kbridge:dev@example.com" cannot delete resource "pods" in API group "" in the namespace "default"
```

Your role allows it, but the cluster has no binding that lets
`kbridge:<your email>` do it there. Ask the admin to add `clusterAccess` for
that namespace to your role.

Before you ask, check two things:

- **Put `-n` before `--`.** After `--` nothing is a flag, as in kubectl:
  `kb get pod/x -- secret/y -n team-a` runs, and is checked, in `default`.
- **See who the cluster thinks you are** (the default `viewer` role allows
  it):

  ```bash
  kb auth whoami
  # ATTRIBUTE                   VALUE
  # Username                    kbridge:dev@example.com
  # Groups                      [system:authenticated]
  # Extra: kbridge-request-id   [req-3fd7b2927b14dc01]
  ```

Resource names need no care: `kb get po`, `kb get pod` and `kb get pods` are
the same request, whichever your role lists. Admins: [rbac.md](rbac.md) says
how a command maps to a rule and how to add `clusterAccess`.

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
| `--email` | User email (required), at most 254 characters |
| `--name` | Display name (required) |
| `--password` | First password, at least 12 characters (prompted if omitted) |
| `--token` | Sign in with a user token, not a password; cannot be used with `--password` |
| `--expires-in-days` | With `--token` only: days until the token expires, 1 to 365 (default 30). `0`, or the flag without `--token`, is a usage error (exit 10) |
| `-o json` | Print the API response, which holds the token |

### `kb admin users token rotate <email>` / `revoke <email>`
`rotate` issues a token user a new token and prints it once. The old token
keeps working for `--grace` (whole hours, `0h` to `168h`, default `24h`;
`0h` ends it at once), never past its own expiry. A second rotate during a
grace period ends the older token at once: only the newest old token keeps
its grace. `--expires-in-days` sets the
new token's expiry (1 to 365, default 30; `0` is refused); `-o json` prints the API response.
`revoke` ends every token of the user at once; the account stays.

```bash
kb admin users token rotate deploy-bot@corp.com --grace 1h
kb admin users token revoke deploy-bot@corp.com
```

### `kb admin connector-tokens` (aliases `tokens`, `connector-token`)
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
| `--cluster` | Filter by cluster name, exact | — |
| `--status` | `success` / `failed` / `denied` / `refused` / `timeout` / `canceled`; any other value is refused (exit 10) | — |
| `--limit` | Max entries, 1 or more (the control plane returns at most 200) | 50 |

Control characters in a cell, a tab or newline included, are written as
`\xNN`, so another user's command text cannot rewrite the admin's terminal
or forge a row. What each status means, and which fields the table leaves
out, is in the [admin guide](admin.md#audit-logs).
`-o json` prints the API response.

### `kb admin rbac status`
Shows, per cluster, whether the RoleBindings the connector manages match the
policy's `clusterAccess`: columns `CLUSTER`, `VERSION` (hash of the desired
bindings), `STATE` (`in sync` or `drift`), `ERRORS` and `REPORTED` (when the
connector last reported). Each error is listed under its row with the command that
fixes it, for example the Pod Security label a namespace is missing. `-o json`
prints the API response. See
[rbac.md](rbac.md#cluster-bindings-clusteraccess).

## Global behaviour

- A `401` response means you are not signed in or your session ended: run
  `kb login` again. `kb` refreshes the access token on its own while the
  refresh token is valid.
- A `403` is a policy denial or a refusal for everyone; see [When a command is refused](#when-a-command-is-refused).
- A control character in a message `kb` prints, such as an escape sequence
  in a name you typed, is written as `\xNN`
  (`namespace "e2e\x1b[2K-dev"`), so it cannot rewrite your terminal.
  kubectl's own output is printed as kubectl wrote it.

### Exit codes

`kb` exits with kubectl's, or the remote command's, own exit code when the
command ran. When kbridge stopped it, the code says why:

| Exit | Kind | Meaning |
|---|---|---|
| 10 | `usage` | `kb` was called wrong, or a setting is missing or invalid |
| 11 | `unauthenticated` | not signed in, or the token is wrong, expired or revoked |
| 12 | `denied` | the kbridge policy does not allow it |
| 13 | `refused` | a rule kbridge applies to everyone |
| 14 | `cluster_unavailable` | unknown cluster (`kb clusters use` too), or its connector is not connected or went away during the command, a stream, an interactive session or a port-forward |
| 15 | `timeout` | the command ran out of time |
| 16 | `unavailable` | the control plane cannot be reached (within `KBRIDGE_TIMEOUT`, at most 10 s), failed, or has a certificate `kb` does not trust |

An error on your own machine that `kb` cannot classify, such as an editor that
fails or a manifest file that cannot be read, also exits 10: `kb` could not run
the command locally. A command line kubectl v1.31 cannot read (an unknown
command or flag) is refused by `kb` itself, 13, before anything is sent. A
manifest that kbridge cannot parse is refused by the control plane (13, with
the file and line to fix). Read the message and fix the command; do not retry it
unchanged.

`KBRIDGE_ERROR_FORMAT=json` prints such a failure as one JSON object, the last
line on stderr, `{"error":{"kind":"denied","message":"...","retryable":false}}`;
warning lines may come before it. `retryable` follows the kind (14, 15 and 16
are retryable), except where retrying cannot help: an unknown cluster name, a
control plane URL that is malformed or answers `404 page not found` (exit 10,
`the control plane URL ... is probably wrong`), and an untrusted certificate
(the message names `SSL_CERT_FILE`) are `"retryable":false`. A remote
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
