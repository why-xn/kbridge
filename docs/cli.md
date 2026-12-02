# CLI Reference

`kb` runs kubectl commands on your clusters through the control plane, and
manages your kbridge session. Its configuration lives in
`~/.kbridge/config.yaml` (see [configuration](configuration.md)). An AI agent
or a CI job runs `kb` with two environment variables instead of a login; see
[Using kb from an AI agent or CI](agents.md).

Arrived here from an error? Go to
[When a command is refused](#when-a-command-is-refused) or
[Exit codes](#exit-codes).

- [How kb reads a command](#how-kb-reads-a-command)
- [Authentication](#authentication): `login`, `whoami`, password, `logout`
- [Clusters](#clusters): `clusters list`, `clusters use`, `--cluster`, `status`
- [Running commands](#running-commands): flags, namespaces, limits, copying
  files, `edit`, `-f`, streams, `exec`, `attach`, `port-forward`
- [When a command is refused](#when-a-command-is-refused)
- [Admin](#admin-requires-the-kbridge-admin-account): users, tokens, audit, RBAC sync
- [Global behaviour](#global-behaviour): exit codes, JSON errors, environment variables

## How kb reads a command

The first argument decides what runs:

- **`kb`'s own commands run locally**: `login`, `logout`, `status`, `whoami`,
  `clusters` (alias `cluster`), `admin` and `completion` (shell completion
  scripts: `kb completion bash`). So `kb admin users list` runs the admin
  command.
- **Anything else is sent to kubectl** on the active cluster. So `kb get pods`
  runs kubectl. Use `kb kubectl …` (or `kb k …`) to force kubectl when a name
  would otherwise collide.
- **A first word that is neither** a `kb` command nor a kubectl v1.31 command
  is refused before anything is sent (exit 13), with the closest of each:

```text
kb logn
# Error: unknown command "logn": did you mean "kb login" or "kb logs"? Run 'kb --help' for kb's own commands
```

The installer installs `kb` only; `make build` also creates a `kbridge`
symlink to it.

## Authentication

### `kb login`
Prompts for the control plane URL (if unset), email, and password; stores the
control plane URL with the access and refresh tokens.

```bash
kb login
```

- **With no terminal** it reads the answers from stdin, one per line, and
  fails at once (exit 10) when there are none.
- **With `KBRIDGE_TOKEN` set** it says the token is the sign-in and exits 0.
- **The stored session is sent only to the control plane it was created
  for.** With `KBRIDGE_URL` set to another one, `kb` reports
  `not signed in to <url>: the stored session is for another control plane; run 'kb login' or set KBRIDGE_TOKEN`
  and exits 11.
- **`KBRIDGE_URL=<other> kb login`** signs in to that other control plane and
  saves its URL with the new session, replacing the stored URL and session.
  The URL is written only when the sign-in succeeds, so a session is never
  stored with the wrong control plane.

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

There is one `Access:` line per cluster and level:

- `read-only`: every verb the roles grant there only reads (`auth` included:
  `auth reconcile` is checked as `apply`).
- `read-write`: at least one rule may write, not that every resource may be
  written. The console's Roles screen and `GET /api/v1/admin/policy` show the
  rules.

`kb whoami` shows kbridge's policy only. `kb auth can-i` and `kb auth whoami`
ask the cluster, which checks its own RBAC for the name it sees
(`kbridge:<email>`). A command must pass both: kbridge's policy first (exit 12
when it refuses), then the cluster's (`Error from server (Forbidden)`, exit 1).

### Change your password
Do it after your first login if an admin chose your password. There is no `kb`
command for it yet: call the API with the access token `kb login` saved in
`~/.kbridge/config.yaml`. The new password needs at least 12 characters:

```bash
TOKEN=$(awk '/^token:/{print $2}' ~/.kbridge/config.yaml)
curl -X POST https://<control-plane>/api/v1/auth/change-password \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"current_password":"<pw>","new_password":"<new password>"}'
# {"message":"password changed"}
```

- A `401` `{"error":"the current password is wrong: nothing was changed",…}`
  means the current password is wrong.
- A `401` `{"error":"invalid or expired token",…}` means the access token
  expired: run `kb login`, read the token again and retry.

### `kb logout`
Invalidates the refresh token on the control plane that issued it (the URL in
the config file, even when `KBRIDGE_URL` names another one), and clears the
local token.

## Clusters

### `kb clusters list` (alias `ls`)
Lists every cluster the control plane knows, sorted by name, and its status
(`-o json` for the API response). A cluster with no connector registered shows
`disconnected`, for example right after a control plane restart, until its
connector reconnects.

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
command in a shell.

- `--cluster` wins over `KBRIDGE_CLUSTER`, which wins over `kb clusters use`.
- `kb` reads `--cluster` only before a `--`: in `kb exec web -- tool --cluster x`
  it goes to `tool`.
- The `kb admin` commands keep their own `--cluster` filter and ignore
  `KBRIDGE_CLUSTER`.

### `kb status`
Shows the control plane URL, whether it answers, and the selected cluster with
its status (`-o json` for `control_plane`, `cluster`, `connected` and
`cluster_status`). It does not show who you are: run `kb whoami`. After
`kb logout` it still reports the control plane as reachable; a command that
answers `authentication required` is the cue to run `kb login`.

## Running commands

`kb <args...>` (or explicitly `kb kubectl …` / `kb k …`) runs a kubectl
command on the active cluster through the control plane. Standard kubectl
syntax and flags work, and access is checked against the RBAC policy:

```bash
kb get pods -A
kb logs deploy/api -n prod
kb edit configmap app-config
kb get nodes
```

### Flags and help

`kb` reads the line with kubectl v1.31's own flag tables first. What the
control plane would refuse, `kb` refuses locally, before it reads a file or
sends anything. A flag kubectl v1.31 does not have for that command is exit 13
(see [rbac.md](rbac.md#flags)):

```text
kb get pods --frob
# Error: unknown flag --frob for kubectl get: kbridge passes on only the flags kubectl v1.31 has; its flags are listed at https://kubernetes.io/docs/reference/kubectl/generated/kubectl_get/
kb get pods --namspace team-a
# Error: unknown flag --namspace for kubectl get: kbridge passes on only the flags kubectl v1.31 has; did you mean --namespace?; its flags are listed at https://kubernetes.io/docs/reference/kubectl/generated/kubectl_get/
```

- `kb --help` lists the environment variables and the exit codes.
- `kb <verb> --help` prints kb's own form for the verbs `kb` runs its own way
  (`port-forward`, with `--address`; interactive `exec`; `attach`) and, for
  any other verb, the link to kubectl's reference for its flags.
- `-h` and `--help` before `--` belong to `kb`, which prints its own help.
  After `--` they belong to the container command: `kb exec web -- ls -h /`
  runs `ls -h /`.

### Namespace

Without `-n`, commands run in the `default` namespace, as with plain kubectl.
Only kubectl's own `-n`/`--namespace` counts, in any form (`-n x`, `-nx`,
`-n=x`, `--namespace=x`), before or after the verb, and only before `--`. In
`kb exec web -- grep -n web /f` the namespace is `default`, and so it is in
`kb get pod/x -- secret/y -n team-a`.

### Ordinary commands: output and limits

An ordinary command, which kbridge calls **one-shot**, is any command without
a follow/watch flag and without `exec -i`/`-it`. The connector runs it, and
`kb` prints the output when it ends: kubectl's stdout on stdout, and its
stderr (warnings, `No resources found`, `Error from server`) on stderr. So
`kb get pods -o json 2>/dev/null | jq` reads clean JSON.

| Limit | What happens |
|---|---|
| **Output**: at most 3 MiB, stdout and stderr together | A command that prints more is stopped at once and refused (exit 13) with `output is larger than 3 MiB for a one-shot command; narrow the query, or to copy a file run 'kb exec -i POD -- cat FILE > FILE' and check it with 'kb exec POD -- sha256sum FILE'` |
| **Time**: 5 minutes, or `KBRIDGE_TIMEOUT` (`1s` to `5m`) | The connector stops it, and `kb` prints `Error: command timed out after 5m0s` and exits 15 (`kb admin audit` shows it as `timeout`). Output it printed before that is not shown |
| **4 at once per cluster**, from all users | A fifth waits for a free slot, and that wait counts in its timeout. One that finds no free slot within its timeout exits 15 with `the cluster is busy: it already runs 4 commands and none ended within 5m0s; try again shortly` |

Stopping `kb` (Ctrl-C, or a harness killing it) stops the command too: the
control plane tells the connector, which kills its kubectl, and the audit log
shows it as `canceled`. A command stopped while it waits never starts. A
connector before v0.4.0 runs one command at a time and lets a stopped command
run to its timeout.

What follows from those limits:

- **Run anything that may not end quickly with `kb exec -i`**, such as a
  `sleep`, a migration or a `tail -f`.
- **Give `rollout status`, `wait` and `drain` a `--timeout`**: they wait for
  the cluster and hold one of the 4 slots while they do, for example
  `kb rollout status deploy/web -n team-a --timeout=60s`.
- **A process the command started in a container keeps running** after its
  `kubectl exec` ends, at a timeout too: Kubernetes does not stop it.
- **A closed pipe is noticed late.** A one-shot `kb` writes nothing until its
  command ends, so a reader that goes away
  (`kb exec web -- tail -f x | head -c0`) is noticed only then, at the latest
  at the timeout. A stream (`logs -f`, `exec -i`) exits at its first write
  after the reader is gone.

### Copying files

`kb cp` is refused. Copy through `kb exec -i`, which streams byte for byte:

```bash
kb exec -i web -- cat /data/dump > dump
kb exec -i web -- tar cf - /data > data.tar
kb exec web -- sha256sum /data/dump
```

The second line copies a directory; the third gives the checksum to compare
with your copy. Streams have no flow control yet, so this is reliable only for
small files. From around 5 MB a copy can stop with `Error: canceled` (exit 16)
when the file is read faster than `kb` receives it, never with a silently
short file. For a larger file, compress it in the pod first, or copy it in
pieces, and always compare checksums:

```bash
kb exec -i web -- gzip -c /data/dump > dump.gz
```

### Editing (`kb edit`)

`kb edit` reads the object, opens it in your editor, and saves it with
`apply`. It needs a terminal; without one it exits 10 and points at
`kb apply -f -`.

- **The editor** comes from `KUBE_EDITOR`, `EDITOR` or `VISUAL` (default
  `vi`). It may take arguments (`KUBE_EDITOR="code --wait"`). As with kubectl,
  a value with a quote or backslash is run by `sh`, so shell quoting works
  (`KUBE_EDITOR='sed -i s/replicas:\ 1/replicas:\ 2/'`); any other value is
  split on spaces. On Windows the value is always split on spaces.
- **Because it saves with `apply`**, the audit log records it as `apply -f -`,
  and kubectl may warn about a missing `last-applied-configuration` annotation
  the first time.
- **When something else changed the object meanwhile**, the save fails with a
  `Conflict`: run `kb edit` again.

### Local manifests (`-f`)

kubectl runs on the connector, so the CLI reads local `-f` inputs (files,
directories with `-R` to recurse, and `-` for stdin) and sends their contents
along. It fetches `http(s)` URLs itself (10 MiB limit). Kustomize (`-k`) is not
supported; pipe it instead:

```bash
kb apply -f app.yaml
kb apply -R -f ./manifests
kubectl kustomize ./overlay | kb apply -f -
```

- **Only where kubectl reads `-f` as `--filename`** (`-f x`, `-fx`, `-f=x`,
  `--filename=x`), before a real `--`. `logs -f` is `--follow`, and in
  `kb exec web -- tail -f app.log` the words after `--` reach the container
  untouched and no local file is read.
- **Every object is checked as its own kind in its own namespace**, so a role
  on deployments can apply a Deployment. If one object is not covered, nothing
  is applied (exit 12).
- **kubectl gets the control plane's own copy of the objects**, without
  comments. A manifest it cannot read one way only (a duplicate key, a YAML
  tag) is refused (exit 13) with the file and line to fix:

```text
kb apply -f dup.yaml
# Error: the manifest in dup.yaml, line 5: the key "name" twice in one mapping; YAML forbids duplicate keys, remove one
```

The rules are in [rbac.md](rbac.md#manifests--f).

### Streaming (`logs -f` / `get -w`)

When the command uses a follow/watch flag (`logs -f`/`--follow`, or
`-w`/`--watch` on any command), the CLI streams output live until you stop it
with Ctrl-C, and exits with kubectl's exit code. kubectl's stdout and stderr
arrive as one stream, on `kb`'s stdout.

```bash
kb logs -f deploy/api -n prod
kb get pods -w
```

An HTTP proxy in front of the control plane cuts a stream that is quiet for
its idle timeout; see
[production install](production-install.md#why-not-an-http-ingress).

### Interactive exec (`exec -it`)

`kb exec` opens an interactive session on a pod. Use `-it` for a full TTY
(terminal resize, full-screen apps like `vim` or `htop`), or `-i` alone for
stdin only. Both go through the interactive path. Without `-i` or `-t`,
`kb exec` is an ordinary command.

```bash
kb exec -it <pod> -- sh
kb exec -it <pod> -c <container> -- bash
kb exec -it <pod> -n <namespace> -- sh
kb exec -i <pod> -- sh -c "cat /etc/hosts"
```

- **Flags:** the interactive path takes `-n` and `-c` in any of kubectl's
  spellings, before or after the verb (`kb -n team exec -it web -- sh`,
  `-itn team`), and the command after `--`, which it needs. Any other flag, or
  a missing command, is a usage error (exit 10) that shows the form it runs:

  ```text
  kb exec -it -q web -- sh
  # Error: flag --quiet is not supported by an interactive kb exec: kb exec [-n NAMESPACE] [-c CONTAINER] -i|-t POD -- COMMAND...
  kb exec -it web
  # Error: kb exec needs one pod, and the command after --: kb exec [-n NAMESPACE] [-c CONTAINER] -i|-t POD -- COMMAND...
  ```

- **Ctrl-C and Ctrl-D** are forwarded to the remote shell, not to the CLI.
- **No terminal:** in a script or a pipe, where stdin is not a terminal,
  `kb exec -it` prints `warning: no terminal on stdin, running without -t` and
  runs as `-i`.
- **Idle sessions:** kbridge sets no inactivity timeout on the session; a
  proxy in front of the control plane may (see
  [production install](production-install.md#why-not-an-http-ingress)).

### Interactive attach (`attach -it`)

`kb attach -i POD` (`-it` for a TTY) joins the container's main process on the
interactive path: its output on your terminal, your input on its stdin, until
it exits or you stop `kb`. To watch the output only, use `kb logs -f POD`.

- **Flags:** it takes `-n` and `-c` like `kb exec`, and no command. Any other
  flag, or a command after `--`, is a usage error (exit 10) that shows the
  form, `kb attach [-n NAMESPACE] [-c CONTAINER] -i|-t POD`.
- **Without `-i` or `-t`** it would never end, so it is refused (exit 13) with
  `kubectl attach runs only as 'kb attach -i POD', which stays attached until you stop it; to watch a container's output, use 'kb logs -f POD'`.
- **Input** reaches the process only if its container was started with
  `stdin: true`, and `kb` detaches when your stdin closes, so
  `echo hi | kb attach -i POD` may end before the answer arrives.
- **A pod or container that does not exist** gets kubectl's reason
  (`Error from server (NotFound): pods "nope" not found`, exit 1).

### `kb port-forward <pod> [LOCAL:REMOTE ...]`
Opens local TCP listeners that tunnel to the pod's ports through the control
plane. Any TCP-based protocol works (Postgres, Redis, HTTP, etc.). Press Ctrl-C
to stop all listeners.

```bash
kb port-forward deploy/db 5432:5432
kb port-forward deploy/redis 6379
kb port-forward deploy/db :5432 :6379
kb port-forward deploy/db 5432:5432 -n prod
kb port-forward deploy/db 5432:5432 6379:6379
kb port-forward --address 0.0.0.0 deploy/db 5432
```

- **Port specs:** `LOCAL:REMOTE` (fixed local port), bare `REMOTE` (local
  equals remote), or `:REMOTE` (OS-assigned random local port). Several ports
  can be forwarded in one command. List each remote port once: a remote port
  listed twice makes the command hang.
- **Address:** it listens on `127.0.0.1`; `--address` binds other addresses on
  your machine instead (IP addresses or `localhost`, separated by commas, as
  kubectl takes them). `--address 0.0.0.0` makes it reachable from other
  machines.
- **Flags:** `-n` may come before or after the verb. Any other flag, or a line
  without a pod and a port, is a usage error (exit 10) that shows the form it
  runs, `kb port-forward [-n NAMESPACE] [--address ADDR,...] POD [LOCAL:]REMOTE...`.
- **Failures:** a forward kubectl cannot open fails with kubectl's reason
  (`Error: port-forward failed: kubectl port-forward did not establish all ports: Error from server (NotFound): pods "nope" not found`,
  exit 1); a connector that goes away ends it with exit 14.
- **Idle sessions:** kbridge sets no inactivity timeout, so the session stays
  open until you stop it; a proxy in front of the control plane may set one
  (see [production install](production-install.md#why-not-an-http-ingress)).

## When a command is refused

A refusal comes from one of three places. The exit code and the error text
tell you which:

| Who refused | Exit | Kind | The error starts with | What to do |
|---|---|---|---|---|
| [kbridge's policy](#kbridges-policy-exit-12) | 12 | `denied` | `Error: permission denied:` | Ask a kbridge admin to extend your role, and give them the message |
| [A rule kbridge applies to everyone](#a-rule-kbridge-applies-to-everyone-exit-13) | 13 | `refused` | `Error:` and the rule | Do what the message says; no role change unblocks it |
| [The cluster's RBAC](#the-clusters-rbac-exit-1) | 1 | none | `Error from server (Forbidden):` | Ask the admin to add `clusterAccess` for that namespace to your role |

### kbridge's policy (exit 12)

kbridge's policy refused it before it reached the cluster (`denied`):

```text
Error: permission denied: delete pods in namespace "kube-system" on cluster "prod-us-east" is not allowed for dev@example.com; ask a kbridge admin to extend your role
```

Your role does not allow that verb, resource or namespace. Ask a kbridge admin
to extend your role, and give them the message.

- **The message names one resource**, by its plural: the first one your role
  does not allow. A command is checked for every resource it names
  (`kb get pods,svc`, `kb get pod/a secret/b`), so one of them is enough.
- **A manifest is checked object by object.** The denial lists every object
  your role does not cover and ends `nothing was applied: remove these objects
  from the manifest, or ask a kbridge admin to extend your role`
  (`nothing was deleted: …` for `delete -f`; for a read such as `get -f` only
  the advice).

### A rule kbridge applies to everyone (exit 13)

The command hit a rule that holds whatever your role (`refused`): a command or
flag kubectl v1.31 does not have, a flag, verb or manifest kbridge does not
pass on, or a namespace `reserved for the kbridge connector`:

```text
Error: unknown command "gte": did you mean "kb get"? Run 'kb --help' for kb's own commands
Error: flag --raw is not allowed: it sends a request to any API path, past kbridge's policy; use the kubectl command for the object instead, such as 'kb get pods -n <namespace>'
Error: the manifest in dup.yaml, line 5: the key "name" twice in one mapping; YAML forbids duplicate keys, remove one
Error: namespace "kbridge" is reserved for the kbridge connector
```

No role change unblocks these. The message says what to do instead: fix the
spelling, write the command another way, or fix the manifest at the line it
names. [rbac.md](rbac.md#refused-for-everyone) lists them all.

A reserved namespace is refused this way on every path, streams included. A
refusal by the connector inside a stream (`logs -f`, `get -w`), such as the
cluster-wide secrets watch, comes from the cluster as kubectl's own error and
exits 1:
`Error from server (Forbidden): reading secrets across all namespaces is not allowed through kbridge (get secrets)`.

### The cluster's RBAC (exit 1)

kbridge allowed it, then the cluster refused it, with kubectl's own error:

```text
Error from server (Forbidden): pods "x" is forbidden: User "kbridge:dev@example.com" cannot delete resource "pods" in API group "" in the namespace "default"
```

Your role allows it, but the cluster has no binding that lets
`kbridge:<your email>` do it there. Before you ask the admin to add
`clusterAccess` for that namespace to your role, check two things:

1. **Put `-n` before `--`.** After `--` nothing is a flag, as in kubectl:
   `kb get pod/x -- secret/y -n team-a` runs, and is checked, in `default`.
2. **See who the cluster thinks you are** (the default `viewer` role allows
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
```bash
kb admin users token rotate deploy-bot@corp.com --grace 1h
kb admin users token revoke deploy-bot@corp.com
```

`rotate` issues a token user a new token and prints it once (`-o json`
prints the API response):

- The old token keeps working for `--grace` (whole hours, `0h` to `168h`,
  default `24h`; `0h` ends it at once), never past its own expiry.
- A second rotate during a grace period ends the older token at once: only
  the newest old token keeps its grace.
- `--expires-in-days` sets the new token's expiry (1 to 365, default 30; `0`
  is refused).

`revoke` ends every token of the user at once; the account stays.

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

### `kb admin grants` (alias `grant`)

> **Not yet released.** Not in v0.4.0-alpha.1. It ships in the next release.

Triage access requests. Requires the kbridge admin account.

```bash
# See what is waiting
kb admin grants list --status pending
kb admin grants list --subject alice@corp.com

# Decide
kb admin grants approve <id> --note "paged, go ahead"
kb admin grants approve <id> --duration 30m    # shorten the window
kb admin grants deny <id> --note "use the runbook instead"

# End an approved grant early
kb admin grants revoke <id>
```

Approving your own request is refused unless the server has
`grants.allow_self_approval` enabled. A grant can be decided once; deciding it
again fails. Revocation takes effect immediately.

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

## Access requests

> **Not yet released.** Not in v0.4.0-alpha.1. It ships in the next release.

### `kb request [cluster]`

Ask for time-boxed access to a cluster, for guardrails whose action is
`require-approval`. With no cluster argument the selected cluster is used.

```bash
kb request prod-eu --duration 2h --reason "INC-4521 rolling back bad deploy"
kb request --namespace payments --reason "INC-4521 investigating"
```

| Flag | Meaning | Default |
|---|---|---|
| `--duration` | How long the access lasts once approved | server's `grants.default_duration` |
| `--reason` | Why the access is needed, min 8 characters (required) | |
| `-n`, `--namespace` | Limit the grant to one namespace | any |

The request is pending until an administrator approves it, and grants nothing
until then. The clock starts at approval, not at request time.

### `kb grants`

List your own grants, with status and remaining time.

```bash
kb grants
kb grants --status pending
```

## Policy

> **Not yet released.** Not in v0.4.0-alpha.1. It ships in the next release.

### `kb policy validate -f <file>`

Parses a policy file and reports structural problems: bindings that name an
undefined role, duplicate role or guardrail names, and unknown guardrail
actions. Reads the file directly, so it needs no control plane and runs in CI.

```bash
kb policy validate -f configs/rbac.yaml
```

### `kb policy test -f <file> -u <user> -c <cluster> -- <kubectl args...>`

Shows how a policy would rule on one command, without running anything.

```bash
kb policy test -f configs/rbac.yaml -u alice@corp.com -c prod-eu -- delete ns payments
kb policy test -f configs/rbac.yaml -u bob@corp.com -c prod-eu --reason "INC-4521" -- apply -f app.yaml
```

| Flag | Meaning | Default |
|---|---|---|
| `-f`, `--file` | Policy file to evaluate (required) | |
| `-u`, `--user` | Subject to evaluate as, matched against bindings (required) | |
| `-c`, `--cluster` | Cluster the command targets (required) | |
| `-n`, `--namespace` | Namespace to assume when the command names none | |
| `--reason` | Justification to supply, for guardrails that require one | |

The verdict is one of `allowed`, `denied` (no role grants it), `blocked` (a
guardrail refused it), or `reason-required` (a guardrail wants `--reason`). Exit
status is `0` for `allowed` and `1` otherwise, so it can gate a CI job.

## Global behaviour

- A `401` response means you are not signed in or your session ended: run
  `kb login` again. `kb` refreshes the access token on its own while the
  refresh token is valid.
- A `403` is a policy denial or a refusal for everyone; see [When a command is refused](#when-a-command-is-refused).
  A `403` naming a guardrail means your role does permit the command, but a
  guardrail stopped this particular invocation; it exits 12 (`denied`) like
  any refusal by kbridge's policy. *(next release)*
- A `403` saying approval is required means the command needs a grant: run
  `kb request <cluster> --reason "<why>"` and have someone approve it. See
  [rbac.md](rbac.md#just-in-time-access). *(next release)*
- `--reason "<why>"` supplies a justification for guardrails that require one.
  It works on every command (`kb delete pod api-0 --reason "INC-4521"`), is
  stripped before the command reaches kubectl, and is stored on the audit entry.
  A reason must be at least 8 characters. *(next release)*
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

For 10 and 13, read the message and fix the command; do not retry it
unchanged. Where some failures land:

- **An error on your own machine** that `kb` cannot classify, such as an
  editor that fails or a manifest file that cannot be read, exits 10: `kb`
  could not run the command locally.
- **A command line kubectl v1.31 cannot read** (an unknown command or flag) is
  refused by `kb` itself, 13, before anything is sent.
- **A manifest that kbridge cannot parse** is refused by the control plane
  (13, with the file and line to fix).
- **A remote command under `kb exec`** can exit 10 to 16 on its own, and a
  refusal inside a stream exits 1 like the command's own failure; see
  [agents.md](agents.md#limits-to-know).

### JSON errors

`KBRIDGE_ERROR_FORMAT=json` prints a failure kbridge produced as one JSON
object, the last line on stderr; warning lines may come before it:

```text
{"error":{"kind":"denied","message":"...","retryable":false}}
```

`retryable` follows the kind (14, 15 and 16 are retryable), except where
retrying cannot help. These are `"retryable":false`:

- an unknown cluster name;
- a control plane URL that is malformed or answers `404 page not found`
  (exit 10, `the control plane URL ... is probably wrong`);
- an untrusted certificate (the message names `SSL_CERT_FILE`).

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
