# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **Grant-gated cluster bindings.** A `clusterAccess` entry marked
  `requiresGrant: true` binds only the role's users who hold an approved,
  unexpired grant for that cluster and namespace, in a binding named
  `kbridge-<role>-<clusterRole>-grant`. Approval opens the cluster within a
  heartbeat; expiry or revocation closes it the same way. See
  [docs/rbac.md](docs/rbac.md#grant-gated-bindings).
- **Just-in-time access grants.** A third guardrail action, `require-approval`,
  is satisfied only by a time-boxed grant that one person requests and another
  approves. A reason is self-asserted; an approval is not.

  ```bash
  kb request prod-eu --duration 2h --reason "INC-4521 rolling back bad deploy"
  kb grants                                     # yours, with time remaining
  kb admin grants list --status pending         # triage
  kb admin grants approve <id> --duration 30m   # optionally shorten
  kb admin grants revoke <id>                   # end one early
  ```

  A pending request grants nothing and carries no expiry: the clock starts at
  approval. Grants lapse on their own — expiry is derived from the stored
  window, so no background job flips rows. Self-approval is refused unless
  `grants.allow_self_approval` is set. Scope is a cluster and optionally one
  namespace, both glob patterns.

  New endpoints: `POST/GET /api/v1/grants` for any authenticated user, and
  `GET /api/v1/admin/grants`, `POST /api/v1/admin/grants/:id/approve`,
  `.../deny`, `DELETE /api/v1/admin/grants/:id` for admins.

- **Grant notifications.** `grants.notify` lists webhooks that receive every
  grant lifecycle event, so a request reaches approvers instead of waiting for
  someone to run `kb admin grants list`. Formats: `slack` (text + blocks),
  `google-chat` (text), and `json` (the structured event, HMAC-SHA256 signed in
  `X-Kbridge-Signature` when a `secret` is set). Each hook may filter `events`.
  The Slack and Chat message for a new request ends with the exact approve
  command. Delivery is asynchronous, retried once, flushed on shutdown, and
  never fails the request that triggered it. Both `url` and `secret` accept a
  `_file` variant and indexed env overrides (`KBRIDGE_GRANTS_NOTIFY_0_URL`,
  `..._SECRET`, and their `_FILE` forms), since a chat webhook URL is itself a
  credential.

- **`grants` config section** bounding the feature. Both durations are optional,
  so a config written before grants existed keeps working:

  ```yaml
  grants:
    max_duration: 8h
    default_duration: 1h
    allow_self_approval: false
  ```

- Audit entries carry a `grant_id`, and grant lifecycle events are recorded as
  `grant-requested`, `grant-approved`, `grant-denied`, and `grant-revoked`. A
  command an approval admitted carries the same `grant_id`, so
  `GET /api/v1/admin/audit?grant_id=<id>` returns the request, the decision, and
  everything run under it.

### Changed

- Guardrail `resources` match a command's resources the way role rules do
  since 0.4.0-alpha.1 (kubectl's own names, so `deploy`, `deployment` and
  `deployments` are one resource), and on top of that tolerate other singular
  and plural spellings and a group-qualified name such as `deployments.apps`,
  so a guardrail written for `deployments` also catches
  `delete deployments.apps api`. The extra spellings apply to guardrails only:
  a guardrail can only take access away, so it must not miss a command a rule
  admits. A guardrail applies to every resource a command names
  (`delete pod/a deploy/b`) and to every object of a `-f` manifest.

### Migration

Existing databases gain the `grants` table and the `audit_logs.grant_id` column
automatically on startup. Policy files without a `require-approval` guardrail
behave exactly as before, and the grant endpoints only appear when the control
plane wires the service, which it does by default.

### Added

- **Command guardrails.** The policy file gains a `guardrails:` section that runs
  after the role rules and can only take access away. A guardrail matches on
  cluster, namespace, resource, verb, and — new — the raw command arguments, so
  it can tell `delete pod api-0` from `delete pod --all`, and `apply` from
  `apply --dry-run=server`. `args_not` reads only the arguments before a real
  `--`, so `-- --dry-run=server` does not exempt a command. Two actions are
  supported:

  | Action | Effect |
  |---|---|
  | `deny` | The command is refused. `403`, audit status `blocked`. |
  | `require-reason` | Refused unless the caller passes `--reason`; the reason is stored on the audit entry. |

  Guardrails are evaluated in file order, first match wins; `exempt` lists
  subject patterns that skip one (break-glass identities are still audited).
  Enforcement covers every command path: one-shot exec, streaming, interactive
  `exec -it`, `port-forward`, and `edit`. See [docs/rbac.md](docs/rbac.md).

- **`--reason` flag.** Supplies a justification for guardrails that require one,
  on any command: `kb delete pod api-0 --reason "INC-4521 rollback"`. kbridge
  strips it before the command reaches kubectl. Minimum 8 characters, truncated
  at 512.

- **`kb policy` command.** `kb policy validate -f <file>` checks a policy file
  for structural problems; `kb policy test -f <file> -u <user> -c <cluster> --
  <args>` shows how it would rule on one command. Both read the file directly
  with no control plane involved, and `test` exits non-zero when the command
  would be refused, so they run in CI on a proposed policy.

- Audit entries carry a `reason` column and a new `blocked` status, which
  separates "you never had this access" (`denied`) from "you have it, but not
  for this command" (`blocked`).

### Changed

- The authorization domain moved from `internal/controlplane` to a new
  `internal/policy` package with no transport or storage dependencies, so the
  CLI can evaluate a policy file offline without linking the control plane's
  HTTP, gRPC, and SQLite stacks. No configuration or wire format changed.

### Fixed

- The policy watcher starts from the hash of the content it loaded rather than
  re-reading the file when its goroutine starts, so a ConfigMap update that
  lands in between is no longer missed until the next change.
- A refused command no longer prints its error three times with cobra usage
  text appended; errors from the kubectl path are printed once.
- `kb policy` writes its verdict to stdout rather than stderr, so it can be
  piped. Cobra's `cmd.Print` defaults to stderr, which is not what a command
  whose output *is* the result wants.

### Migration

Existing databases gain the `audit_logs.reason` column automatically on startup.
Policy files without a `guardrails:` section keep working unchanged — guardrails
are opt-in, and a policy with none behaves exactly as before.

## [0.4.0-alpha.1] - 2026-12-03

`kb` is ready for AI agents and CI: an AI agent or a CI job signs in with a
user token, runs with no prompt and no config file, and gets a stable exit
code and a JSON error for every failure kbridge produces. The in-cluster
agent is now called the connector, and a 0.3.1 agent cannot connect to this
control plane: follow [Upgrading from 0.3.1-alpha.1](#upgrading-from-031-alpha1).
The admin console can now act: it manages users, user tokens and connector
tokens. The policy check is stricter: it reads a command line as kubectl v1.31
does and checks a manifest object by object.

### Added

- **[`scripts/try.sh`](docs/installation.md#try-it-on-your-machine)**: one
  command builds a two-cluster kind demo with `kb` signed in as a developer;
  `down` removes it.
- **[Token users](docs/agents.md) for AI agents and CI**: ordinary users (same
  roles, checks and audit) that sign in with a `kbu_` token. With
  `KBRIDGE_URL` and `KBRIDGE_TOKEN` set, `kb` needs no login and writes nothing to disk.
- **`kb admin users create --token`, `token rotate` and `token revoke`**: a
  token expires in 1 to 365 days, rotation has a grace period, and user and
  connector tokens are each refused in the other's place
  ([security.md](docs/security.md#user-tokens-for-ai-agents-and-ci)).
- **[Exit codes 10 to 16](docs/cli.md#exit-codes) and
  `KBRIDGE_ERROR_FORMAT=json`** for failures kbridge produces; API errors and
  the `X-Kbridge-Error-Kind` stream trailer carry the same `kind`.
- **`--cluster`, `KBRIDGE_CLUSTER`, `KBRIDGE_TIMEOUT` and `KBRIDGE_CLI_CONFIG`**
  ([cli.md](docs/cli.md#environment-variables)).
- **`kb whoami`** (and `GET /api/v1/me`): the account, how it signs in, its
  roles and what they allow.
- **`-o json`** on `kb clusters list`, `kb status`, `kb whoami` and the
  `kb admin` list, create and audit commands.
- **The [console](docs/console.md) manages users, user tokens and connector
  tokens**, shows the install commands for a new connector, and has a Roles
  screen for the loaded policy.
- **`stderr` and `output_bytes`** in the
  [one-shot API response](docs/api.md#post-apiv1clustersnameexec).
- **`kb port-forward --address`** binds the given local addresses.
- **Admin actions are logged** with the admin who did them; a token only by
  its prefix.

### Changed

- **The agent is now the connector**: binary, image, chart, command, API and
  console screen; new tokens start with `kbc_`, old ones keep working
  ([every old name](#upgrading-from-031-alpha1)).
- **Failures kbridge produces no longer exit 1**: 10 local error, 13 refusal
  (one by the connector too), 14 connector gone, 15 timeout, 16 interactive
  session cut without a status (it exited 0). A command that ran keeps its code.
- **kubectl's stderr is on `kb`'s stderr** for one-shot commands; the API's
  `output` holds stdout only.
- **One-shot output is capped at 3 MiB** and more is refused (exit 13); over
  4 MiB used to be lost after the whole timeout
  ([cli.md](docs/cli.md#ordinary-commands-output-and-limits)).
- **Four one-shot commands at a time per cluster**, not one; no slot within
  `KBRIDGE_TIMEOUT` exits 15, and stopping `kb` stops its command (`canceled`).
- **A command line is read as kubectl v1.31 reads it**: an unknown flag is
  refused (exit 13) wherever it is written, an unknown command gets a "did you
  mean", and `-v N` is the log level anywhere ([rbac.md](docs/rbac.md#flags)).
- **Resource names match by plural**: `deployments` admits `deploy`, and
  `sv*` no longer matches `svc` ([rbac.md](docs/rbac.md#resource-names)).
- **[Manifests](docs/rbac.md#manifests--f) are checked object by object**, as
  each object's kind and namespace, all or nothing; kubectl gets kbridge's copy,
  and a duplicate key, a YAML tag or UTF-16 is refused with the line to fix.
- **[Subcommands](docs/rbac.md#verbs-that-act-on-other-objects)** (`rollout
  status`, `set image`, `drain`, `auth reconcile`) are checked against the
  objects they act on; `version` and `explain` work for any role on the cluster.
- **[Refused for everyone](docs/rbac.md#refused-for-everyone)** (exit 13): the
  connector's namespace, `--raw`, `create token`, raw `edit` and `--edit`,
  and `port-forward` or `attach` other than `kb port-forward` and `kb attach -i`.
- **`--cluster` is `kb`'s flag**, not kubectl's; `kb edit` needs a terminal,
  and `kb exec -it` with no terminal runs as `-i`.
- **Passwords need at least 12 characters**, emails ignore case, and a `kb login`
  session is sent only to the control plane that issued it.
- **The audit log says `refused` and `timeout`**; `denied` now means only the
  policy said no.
- **[Config files](docs/configuration.md) are strict**: an unknown key stops
  the control plane or connector at start; the connector chart needs a token.
- **The control plane chart allows one replica** (SQLite) and **keeps the data
  volume on [`helm uninstall`](docs/operations.md#uninstall)**.

### Fixed

- **Binary one-shot output arrives byte for byte**; bytes that are not UTF-8
  used to be replaced.
- **A one-shot command that never ended** (`kb attach` without `-i`, a killed
  `kb exec -- tail -f`) held every user's one-shot commands on that cluster for 5 minutes.
- **A connector told to stop no longer drops a command it was being handed.**
- **`kb logout` revokes the session where it was issued**, also with
  `KBRIDGE_URL` set to another control plane.
- **A wrong control plane URL says so** (exit 10) instead of a false
  `cluster not found`; trailing slashes are dropped.
- **A manifest error names the file and its real line**, not stdin.
- **A port-forward kubectl cannot open says why** (for example a missing pod).
- **`install.sh` verifies the checksum on macOS** with `shasum` when
  `sha256sum` is missing.
- **`scripts/try.sh` no longer stops at "control plane on staging"** with
  `failed to fetch oauth token: … 403 Forbidden` when the machine holds an
  expired ghcr.io login: it pulls the public charts with no login, while
  docker and kind keep your Docker config. The
  [runbook](docs/operations.md#troubleshooting-runbook) says how to clear such
  a login for a manual `helm install`.

### Security

v0.3.0-alpha.1 and v0.3.1-alpha.1 let a user get past kbridge's own policy
check in the ways below. The cluster's own RBAC still applied in every case,
because every command runs as the user.

- **The policy check could be given a different namespace or resource than
  kubectl acted on**: words after `--` (`get pod/a -- secret/db`), flags
  before the verb, or a stdin manifest kubectl parsed differently.
- **Manifest objects were not checked by kind**: `resources: ["*"]` could
  apply a Role, and `auth reconcile` let the default `viewer` write RBAC.
- **Some commands reached past the namespace check**: `--raw`, `create token`
  (a service account token) and `cluster-info dump`.
- **Some commands acted on the connector**: `port-forward --address 0.0.0.0`
  opened a tunnel on its pod, `--output-directory` wrote files there, raw
  `edit` started an editor, and a mistyped command could quote its `--token`.
- **Sessions outlived their account**: a deleted or disabled user kept
  working for up to an hour.
- **The [admin account could be locked out](docs/security.md#admin-accounts-cannot-be-locked-out)**
  by deleting or disabling the seeded or the last active admin.
- **`kb admin audit` printed control characters raw**, so a command could
  write to the admin's clipboard or forge a row.
- **A negative `expires_in_days` made a connector token that never expires.**
- **Session and token responses could be cached**, and three routes read
  bodies of any size; now `Cache-Control: no-store` and 1 MiB.

### Known limits

Each is in [security.md](docs/security.md#known-limits), with what to do.

- A file copy through `kb exec -i` can stop from around 5 MB (exit 16).
- On a stream (`logs -f`, `get -w`), kubectl's stderr arrives on stdout.
- kbridge reads commands with kubectl v1.31's tables of commands and flags.
- A role allowed to create Secrets can mint a long-lived credential.
- Lowering `accessCeiling` does not remove existing bindings.
- One control plane replica: SQLite allows one writer, so there is no HA.

### Upgrading from 0.3.1-alpha.1

**What breaks.** The in-cluster component is renamed from agent to connector:
its chart, image, command, gRPC service, environment variables and wire
protocol. A 0.3.1 agent cannot talk to a 0.4.0 control plane, so there is no
in-place upgrade of the in-cluster part: upgrade the control plane, then
replace the agent with the connector in each cluster. Each cluster is
unreachable through kbridge from the control plane upgrade until its
connector is installed.

**Before you start**, check what can break scripts and saved values:

- **Exit codes.** A refusal, a timeout or a cluster kbridge cannot reach used
  to exit 1; `kb` now exits 10 `usage`, 11 `unauthenticated`, 12 `denied`,
  13 `refused`, 14 `cluster_unavailable`, 15 `timeout`, 16 `unavailable`
  ([docs/cli.md](docs/cli.md#exit-codes)). A command that ran keeps its own
  exit code.
- **`kb edit` needs a terminal**; a script that piped into it should use
  `kb apply -f -`. `kb exec -it` with no terminal on stdin runs as `-i`, with
  a warning.
- **A first or changed password needs at least 12 characters**, also when an
  admin sets or resets one. Existing passwords keep working.
- **The admin console can now change things**: an admin signed in there can
  create and delete users and create, rotate and revoke tokens. Check who can
  reach it, or turn it off ([docs/console.md](docs/console.md#turn-it-off)).
- **`--cluster` is now kb's flag**: before a `--`, it picks the kbridge
  cluster and is no longer passed to kubectl
  ([docs/cli.md](docs/cli.md#--cluster-and-kbridge_cluster)).
- **Rotating `jwt_secret` while `token_pepper` is empty** now also invalidates
  every user token, as it already did connector tokens: after such a
  rotation, rotate each token user's token as well as re-issuing every
  connector token. Setting `token_pepper` later has the same effect
  ([docs/security.md](docs/security.md#2-set-a-dedicated-token_pepper)).
- **A 0.3.1 `kb` keeps working against a 0.4.0 control plane**, so users can
  update at their own pace, except `kb admin agent-tokens`
  (`server returned 404: 404 page not found`). It no longer shows kubectl's
  stderr on one-shot commands, warnings and kubectl's own errors such as
  `Error from server (NotFound)` included, only the exit code: the control
  plane now sends stderr in a field the 0.3.1 `kb` does not read.
- **Saved values and config files are checked harder.** An unknown key in
  `control-plane.yaml` or in a connector's own config file (the 0.3.1
  `cluster.region`, `provider`, `kubernetes_version` and `node_count` among
  them), `replicaCount` above 1 in the control plane chart's values, or a
  connector install with neither `controlPlane.token` nor
  `controlPlane.existingSecret`, now fails the start or the `helm upgrade`:
  remove the key, set `replicaCount: 1`, or pass the token. The charts' own
  rendered configs use only known keys.
- **`helm uninstall kbridge-control-plane` keeps the data volume** now; to
  drop the data, delete the PVC `kbridge-control-plane-data`
  ([docs/operations.md](docs/operations.md#uninstall)).

Then follow these steps in order.

1. **Back up `kbridge.db`** ([docs/operations.md](docs/operations.md#backup)).
   On first start the control plane renames the `agent_tokens` table to
   `connector_tokens` and the `clusters.agent_id` column to `connector_id`,
   keeping every row. A 0.3.1 control plane started on the upgraded database
   comes up healthy and Ready, then answers `500` `{"error":"internal error"}`
   on users, tokens and clusters (its log says `no such column: agent_id`):
   a healthy pod does not mean a rollback worked. Going back means restoring
   the backup; see [Rolling back](#rolling-back-to-031-alpha1).

2. **Upgrade the control plane** with the values you set, never with
   `--reuse-values`, which keeps the old chart's defaults, its image tag
   included.

   1. A production install has its values file. For the quick start
      (installed with `--set` only), save the values you set:

      ```bash
      helm get values kbridge-control-plane -n kbridge -o yaml > cp-values.yaml
      ```

   2. If the values set `bootstrap.agentToken` or `bootstrap.agentCluster`,
      rename them to `bootstrap.connectorToken` and
      `bootstrap.connectorCluster`: the new chart ignores the old names.
      Outside Helm, the config keys `bootstrap.agent_token` and
      `bootstrap.agent_cluster` are now `bootstrap.connector_token` and
      `bootstrap.connector_cluster`. Keep `jwt_secret` and `token_pepper` as
      they were.
   3. Upgrade with those values:

      ```bash
      # Production install
      helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
        -n kbridge --version 0.4.0-alpha.1 -f values-control-plane.yaml

      # Quick start
      helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
        -n kbridge --version 0.4.0-alpha.1 -f cp-values.yaml
      rm cp-values.yaml   # it holds the JWT secret and admin password
      ```

   A `kubectl port-forward` to the control plane, as in the quick start,
   stays attached to the old pod, and `kb` fails with `EOF` through it:
   restart it once the new pod is ready.

3. **In each cluster, replace the agent with the connector.**

   1. Save the agent's values:

      ```bash
      helm get values kbridge-agent -n kbridge -o yaml > connector-values.yaml
      ```

   2. If the saved values set `image`, delete it: the image changes from
      `ghcr.io/why-xn/kbridge-agent` to `ghcr.io/why-xn/kbridge-connector`.
      The chart's other values keep their names, so the rest applies as it is.
   3. Remove the agent and install the connector with the same values:

      ```bash
      helm uninstall kbridge-agent -n kbridge
      helm install kbridge-connector oci://ghcr.io/why-xn/charts/kbridge-connector \
        -n kbridge --version 0.4.0-alpha.1 -f connector-values.yaml
      kb clusters list   # STATUS back to connected
      ```

   Keep `connector-values.yaml`, the 0.3.1 agent's values, until the upgrade
   is verified: rolling back reinstalls the agent with it. It may hold the
   agent token, so delete it afterwards. Nothing else needs doing:

   - **The existing token keeps working.** The control plane finds a token by
     its HMAC, not by its prefix, so a `kbat_` token minted by 0.3.1 still
     connects its cluster, as long as `jwt_secret` and `token_pepper` are
     unchanged. A new `kbc_` token (`kb admin connector-tokens create`) is
     optional.
   - **A Secret you created for `controlPlane.existingSecret`**
     (`kbridge-agent-secrets` in the 0.3.1 production guide) is not removed by
     `helm uninstall` and keeps working. The docs now call it
     `kbridge-connector-secrets`; renaming it is optional.
   - **The role bindings the agent made stay.** `helm uninstall` does not
     remove them, and the connector adopts the same ones: those labelled
     `app.kubernetes.io/managed-by=kbridge`, with the same names. Nothing to
     do.
   - **Outside Helm:** the binary and command are `kbridge-connector`, the
     config file is `configs/connector.yaml`, and `KBRIDGE_AGENT_TOKEN` and
     `KBRIDGE_AGENT_TOKEN_FILE` are `KBRIDGE_CONNECTOR_TOKEN` and
     `KBRIDGE_CONNECTOR_TOKEN_FILE` (`AGENT_TOKEN` is `CONNECTOR_TOKEN`).

4. **Install the 0.4.0 `kb`** ([docs/installation.md](docs/installation.md#cli-installation)).
   Renamed for admins and scripts, with no aliases: `kb admin agent-tokens` is
   `kb admin connector-tokens`, `/api/v1/admin/agent-tokens` is
   `/api/v1/admin/connector-tokens`, and the console's Agent Tokens screen is
   Connector Tokens.

#### Rolling back to 0.3.1-alpha.1

Anything written since the backup is lost: audit rows, users, tokens and
password changes.

1. **Put the 0.3.1 control plane back**, then restore the backup under it:

   ```bash
   helm history kbridge-control-plane -n kbridge     # the 0.3.1 revision
   helm rollback kbridge-control-plane <revision> -n kbridge
   ```

   Then [restore](docs/operations.md#restore) the backup from step 1: start
   the helper pod, restore the archive, scale the control plane back to 1.
   Restoring first and rolling back after would start the 0.4.0 pod on the
   restored database, which migrates it again.

2. **In each cluster, put the agent back** with the values saved in step 3:

   ```bash
   helm uninstall kbridge-connector -n kbridge
   helm install kbridge-agent oci://ghcr.io/why-xn/charts/kbridge-agent \
     -n kbridge --version 0.3.1-alpha.1 -f connector-values.yaml
   kb clusters list   # STATUS back to connected
   rm connector-values.yaml
   ```

## [0.3.1-alpha.1] - 2026-11-19

### Upgrading from 0.3.0-alpha.1

Do not upgrade with `--reuse-values`. It keeps the 0.3.0-alpha.1 chart's
defaults, so the control-plane upgrade fails with

```
Error: UPGRADE FAILED: template: kbridge-control-plane/templates/secret.yaml:37:25: executing "kbridge-control-plane/templates/secret.yaml" at <.Values.ui.enabled>: nil pointer evaluating interface {}.enabled
```

and the agent upgrade succeeds but keeps running the
`kbridge-agent:v0.3.0-alpha.1` image. Pass the values you
set at install instead, control plane first. With a values file, use
`-f values-control-plane.yaml`; installed with `--set` only, as in the quick
start:

```bash
helm get values kbridge-control-plane -n kbridge -o yaml > cp-values.yaml
helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
  -n kbridge --version 0.3.1-alpha.1 -f cp-values.yaml
rm cp-values.yaml    # it holds the JWT secret and admin password

helm get values kbridge-agent -n kbridge -o yaml > agent-values.yaml
helm upgrade kbridge-agent oci://ghcr.io/why-xn/charts/kbridge-agent \
  -n kbridge --version 0.3.1-alpha.1 -f agent-values.yaml
rm agent-values.yaml # it holds the agent token
```

Users stay logged in and the agent reconnects. See
[docs/operations.md](docs/operations.md#upgrades).

### Added

- **Admin console at the control plane root.** A read-only web view for admins: cluster
  connection and policy sync, the audit log with filters and CSV export, agent
  tokens, and users with their roles and access. It loads nothing from outside
  the control plane and is served with a strict Content-Security-Policy.
  `ui.enabled` (default `true`, env `KBRIDGE_UI_ENABLED`, chart `ui.enabled`)
  turns it off. See [docs/console.md](docs/console.md).
- **Audit API filters `namespace` and `command`.** `namespace` matches exactly;
  `command` is a case-insensitive substring. See [docs/api.md](docs/api.md#admin--audit).
- **`GET /api/v1/admin/clusters`** lists every known cluster with its status,
  last heartbeat, and whether an agent ever connected.
- **`GET /api/v1/admin/users` adds** `roles`, `default_role`, `access`,
  `last_command`, `last_cluster`, `last_command_at`, and `denied_7d`.
- **`GET /health` also returns `version`.**

### Changed

- **Audit entries record the namespace kbridge enforced.** It comes from the
  command's `-n`/`--namespace` (any form), else `default`, and is `*` for
  `-A`. It used to be the namespace the client sent, which was empty for a
  plain `kb get pods` and could differ from where the command ran.
- **The docs are reorganised for new users.** The README is a front door
  with a "Start here" for each kind of reader; the installation guide leads
  with the Helm quick start and ends on a refused command and its audit
  entry; the admin guide has an "Onboard a user" task; the CLI guide explains
  what to do when a command is refused. The security guide's agent Helm
  snippets now use the chart's `controlPlane` key.
- **The production guide reaches the control plane through a TCP load
  balancer, not an HTTP Ingress.** An HTTP (L7) Ingress breaks `kb exec -i/-it`
  and `kb port-forward` and cuts `kb logs -f` at its idle timeout. The guide
  now serves TLS from the control plane behind a LoadBalancer Service, with
  TLS passthrough as the option for clusters that keep ingress-nginx. If you
  installed from the earlier guide, see
  [Moving from an HTTP Ingress](docs/production-install.md#moving-from-an-http-ingress).

### Security

- **The namespace check reads only the flags kubectl reads.** The control
  plane took the last `-n`/`--namespace`/`-A` anywhere in the command, even
  after the `--` that ends kubectl's own flags, so a user allowed only in
  `team-a` could run `kb exec pod -n kube-system -- grep -n team-a /x` (checked
  against `team-a`, run in `kube-system`). This bypassed kbridge's namespace
  rule; Kubernetes RBAC still applied, since commands run impersonated as the
  user. The check now stops at a real `--`, and a `--` that the flag before it
  could take as its value is refused for every verb (write that flag as
  `--flag=value`). `kb` also read `-n` after `--` and sent it as the
  namespace to run in, so `kb exec web -- grep -n web /f` ran in `web` and
  `kb get pods -- -n x` in `x`; it now reads only kubectl's own
  `-n`/`--namespace` (`-n x`, `-nx`, `--namespace=x`) before `--`. Affects
  v0.3.0-alpha.1.
- **The control plane no longer runs with the chart's placeholder JWT
  secret.** The control-plane chart shipped `auth.jwtSecret:
  "change-me-in-production-at-least-32-chars"` and the control plane accepted
  it, so an install that never set `auth.jwtSecret`, or a `helm upgrade -f
  values.yaml` without `--reuse-values`, signed user tokens and keyed agent
  tokens (when `tokenPepper` is empty) with a public value. The chart now
  defaults `auth.jwtSecret` to empty and refuses to render without
  `auth.jwtSecret` or `auth.existingSecret`, or with the old placeholder; the
  control plane refuses the placeholder at startup, like the development
  default. With `auth.existingSecret` the chart no longer writes a
  `jwt_secret` into its config Secret. If affected: set `auth.jwtSecret` to
  `openssl rand -hex 32` or use `auth.existingSecret`, upgrade, then re-issue
  agent tokens if `tokenPepper` was empty.

## [0.3.0-alpha.1] - 2026-11-06

### Added

- **The agent keeps cluster RBAC in step with kbridge policy.** A role's new
  `clusterAccess` list names the ClusterRole its users get, in which
  namespaces or cluster-wide. Each agent creates the `kbridge-<role>-<clusterRole>`
  bindings for the role's `kbridge:<email>` users, labelled
  `app.kubernetes.io/managed-by=kbridge`, puts them back within seconds when
  edited by hand, and deletes them when policy or the user goes away. It never
  writes in its own or a protected namespace and only binds `kbridge:` users.
  See [docs/rbac.md](docs/rbac.md#cluster-bindings-clusteraccess).
- **The agent grants a role that can create pods only where Pod Security is
  enforced.** A namespaced binding to any ClusterRole but `view` needs the
  namespace labelled `pod-security.kubernetes.io/enforce=baseline` (or
  `restricted`); otherwise `kb admin rbac status` shows the refusal and the
  label command, and a grant already made there is deleted. The agent chart grants `get` on namespaces for this, and a new
  `sync.interval` value (default `60s`) sets how often it re-checks. See
  [docs/rbac.md](docs/rbac.md#cluster-bindings-clusteraccess).
- **Agent chart `accessCeiling`** caps what the agent may bind: by default the
  ClusterRoles `view`, `edit` and `cluster-admin`, in any non-protected
  namespace and cluster-wide. Kubernetes refuses anything above it. The default
  policies map `admin` to `cluster-admin` and `viewer` to `view` cluster-wide,
  and the agent ceiling defaults to `[view, edit, cluster-admin]`.
- **`kb admin rbac status`** shows, per cluster, whether its bindings match the
  current policy (`in sync`, `drift`, `unreported`) and why not. See
  [docs/operations.md](docs/operations.md#rbac-sync).

**Upgrading:** add `clusterAccess` to your policy roles and set
`accessCeiling` to cover it (for example `clusterRoles: [view, edit, admin]`
or `clusterWide: true`), then upgrade the agents. Run `kb admin rbac status`
until every cluster is `in sync`. Then delete any `kbridge:` bindings you
made by hand (the agent ignores bindings without its label, so they keep
granting access until removed), e.g.
`kubectl get rolebindings,clusterrolebindings -A -o wide | grep kbridge:`.

### Security

- **Revoking an agent token disconnects its agents at once.** The agent is
  dropped from the control plane, its queued and running commands fail with
  `agent is disconnected`, `kb clusters list` shows the cluster
  `disconnected`, and the agent exits when its re-registration is refused.
  Before, a connected agent kept serving on a revoked token until it
  happened to re-register. Rotate by issuing the new token first.
- **`~/.kbridge/config.yaml` is private.** The CLI creates it 0600 (directory
  0700) and tightens an existing file on the next write; it holds the access
  and refresh tokens.
- **`default` applies only to users with no binding.** A bound user holds
  exactly the roles in their binding; before, every user also held the
  default role and the agent bound its `clusterAccess` to everyone. A policy
  that relied on that must list the default role in the binding
  (`roles: ["viewer", "developer"]`).
- **kubectl on the agent no longer holds the agent's credentials.** Before,
  the agent ran kubectl with its own ServiceAccount (cluster-admin by chart
  default) and passed user arguments through. A user allowed to run any
  command could add `--server`, `--token`, `--kubeconfig` or `--as` to send
  the agent's credentials elsewhere or act as someone else, reach the agent's
  own namespace however `-n` was spelled (`-nkbridge`), have the agent fetch
  `-f` URLs and read local files on the agent (`--from-file`, `-f <path>`), and
  use `kb cp` to read or write the agent's filesystem, including its token.
  Now kubectl talks to a loopback proxy in the agent with a one-off nonce; the
  proxy adds the agent token, drops `Authorization` and `Impersonate-*`
  headers, and refuses the agent's namespace, any `protectedNamespaces`, and
  the cluster-wide secrets list and watch. Connection flags, file flags and
  the verbs `cp`, `proxy`, `plugin`, `config` and `kustomize` are refused by
  the control plane (`403`, audited as `denied`) and again by the agent.
  Arguments after `--` are checked too, except a container command after
  `exec`, `attach`, `run` or `debug`; there a value flag just before `--` must
  be written `--flag=value`. See
  [docs/security.md](docs/security.md#layer-2--the-connector-what-kubectl-can-actually-do)
  for what this does and does not cover.
- **The agent chart mounts its token at `/var/run/kbridge/sa`** as a projected
  volume (10 minute expiry) and nothing at the default ServiceAccount path. A
  new `protectedNamespaces` value lists namespaces besides the release
  namespace that the agent refuses; add the control plane's namespace if it
  runs in the same cluster. An optional `networkPolicy` limits agent egress to
  the API server, the control plane and DNS.
- **The agent's proxy refuses the kubelet node proxy and ServiceAccount
  tokens.** `/api/v1/nodes/<node>/proxy/...` could run commands in any pod,
  the agent's included, and `kb create token <sa>` returned a token usable
  outside kbridge. Both are now refused with a `403` naming what was refused.
- **Pod Security grants follow the namespace label.** A pod-creating grant is
  deleted when its namespace stops enforcing `baseline` or `restricted`, and
  kept when the namespace cannot be read (only a definite answer revokes).
- **The policy finds the resource and namespace kubectl will use.** A flag
  value no longer stands in for the resource (`get -l pods secrets` was judged
  as `pods`), an unknown long flag before the resource takes the next token as
  its value, and `apply -f -` is checked against every namespace its manifests
  name, as is an attached `-nteam-b`.

**Upgrading:** upgrade the control plane and agents together (see
[Changed](#changed) below), then the CLI. Behaviour users will notice:

- `-f <URL>` is fetched by the `kb` CLI; an older CLI's `-f <URL>` is refused.
- `-k <dir>` is refused with a hint to run
  `kubectl kustomize <dir> | kb apply -f -`.
- `kb cp` is refused. Use `kb exec -i … -- tar` or similar instead.
- Commands into the agent's namespace or a protected namespace are refused,
  as is `kb get secrets -A`.

### Changed

- **Breaking: commands run as the requesting user, not as the agent.** The
  agent impersonates `kbridge:<email>` on every request to the API server, so
  Kubernetes RBAC bound to that user now decides what a command may do, after
  the kbridge policy allows it. Admission (PodSecurity and the like) applies as
  that user too. The agent chart's ClusterRole grants impersonation and the
  binding sync above; the `rbac.rules` value is removed. Each request carries the extra
  `kbridge-request-id`, visible in the Kubernetes audit log under
  `impersonatedUser`. See
  [docs/security.md](docs/security.md#binding-kbridge-users-in-the-cluster).

**Upgrading:** upgrade the control plane and all agents together. A new
agent refuses commands from an old control plane (no identity), and a new
control plane answers `503` for an old agent. Without a binding for its
`kbridge:<email>` user every request is `Forbidden`; the agent creates those
bindings from policy `clusterAccess` (see [Added](#added)).

- **Chart resources take standard Helm names.** Installed as `kbridge-agent`
  and `kbridge-control-plane`, the charts name their Deployment, Service,
  ServiceAccount, ClusterRole and Secrets `kbridge-agent` and
  `kbridge-control-plane` (before, the release name was followed by `-agent`
  or `-control-plane` again). A release name that does not contain
  the chart name gets `<release>-kbridge-agent` or
  `<release>-kbridge-control-plane`.

**Upgrading:** the control plane's data PVC is renamed too, so `helm upgrade`
deletes the old `<release>-control-plane-data` PVC and starts on an empty
database. Back up the database before upgrading and restore it afterwards (see
[docs/operations.md](docs/operations.md#backup--restore-sqlite)). Point
agents' `controlPlane.url` at the new Service name.

### Fixed

- **A rolling update of the agent no longer causes an outage.** An agent
  that a newer registration replaced is told so (`agent replaced by a newer
  registration for this cluster`) and stands by until Kubernetes stops its
  pod instead of re-registering and taking the cluster back from the new
  pod. A one-shot command running on the old pod finishes there (within the
  pod's termination grace period); a stream it serves (`logs -f`, `exec -it`,
  `port-forward`) ends when the old pod stops. If the new agent dies first,
  the standing-by agent registers again within 30 s and serves the cluster.
- **A command for a known cluster whose agent is absent answers `agent is
  disconnected`** (503, audited) instead of `cluster not found`.
- **A streaming command cut off by the agent going away says so**
  (`Error: agent disconnected`, exit 1) instead of exiting silently; the
  control plane sends the reason in an `X-Kbridge-Error` trailer.
- **Revoking an unknown token id is an error** (`token not found`, exit 1)
  instead of a false success.
- **Commands refused because the cluster is disconnected are audited** as
  `failed` with `agent is disconnected`, so every attempt is recorded.
- **`kb clusters list` shows every cluster the control plane knows**, sorted
  by name, with `disconnected` for one whose agent is not registered, for
  example right after a control plane restart.
- **`make docker` works without arguments** (`VERSION` defaults to
  `git describe`), and the installer docs put `KBRIDGE_VERSION` on the `sh`
  side of the pipe where it is read.
- **A dead agent shows as disconnected within seconds.** The control plane
  marks an agent disconnected the moment its gRPC stream closes and pings it
  every 5 s, so `kb clusters list` and queued commands no longer wait up to
  60 s for the heartbeat timeout.
- **`kb edit` accepts an editor with arguments** (`KUBE_EDITOR="code --wait"`),
  and, like kubectl, runs a value with quotes or backslashes through `sh`
  (`KUBE_EDITOR='sed -i s/replicas:\ 1/replicas:\ 2/'`).
- **`kb admin rbac status` explains an `accessCeiling` refusal.** A binding
  to a ClusterRole outside the agent chart's `accessCeiling.clusterRoles`
  now reads `clusterRole <name> is outside this cluster's accessCeiling ...;
  ask the cluster owner to raise it` instead of the raw API server 403.
- **`-o go-template-file` and friends get their own refusal**, pointing at
  the inline `-o go-template='...'` form rather than the `--from-file` hint.
- **The agent token message names the Helm value** (`controlPlane.token`)
  next to the config key.
- **`install.sh` creates a custom `KBRIDGE_INSTALL_DIR`** instead of falling
  back to `sudo` when it does not exist yet.
- **Policy changes reach the running control plane.** A `helm upgrade` that
  changed `rbac.policy` left the old policy in force: the pod restart covered
  only the config Secret, and the kubelet's ConfigMap update did not fire the
  file watch. The chart now restarts the control plane when `rbac.policy`
  changes, and the control plane also re-reads the policy file every 10 s and
  reloads when its content changed. See [docs/rbac.md](docs/rbac.md#reloading).
- **The control plane chart stops the old pod before starting the new one**
  (`Recreate` strategy), so an upgrade never runs two SQLite writers or waits
  on a ReadWriteOnce volume still attached elsewhere, and sets `fsGroup: 10001`
  so the control plane can write its PVC on storage that mounts as root.
- **The install guides work as written.** The quick start installs both charts
  into one `kbridge` namespace labelled Pod Security `restricted`, reaches the
  control plane with `kubectl port-forward`, and labels the namespaces where
  kbridge grants `edit`. Backup and restore no longer need `sqlite3` in the
  image, token rotation covers both an inline token and `existingSecret`, and
  every command names the right namespace, Deployment and Secret. See
  [docs/installation.md](docs/installation.md#quick-start-helm-one-cluster) and
  [docs/operations.md](docs/operations.md).
- **`kb login` prompts for the control plane URL** when none is set and
  reads a piped password (`echo "$PW" | kb login`).
- **Policy refusals say what was refused and who can help**, naming the verb,
  resource, namespace, cluster and user, and `kb` prints each error once
  without a usage block.
- **A dropped agent fails its commands.** Commands queued when an agent drops
  fail with `cluster "<name>": agent is disconnected` within the heartbeat
  timeout, with the same message and exit code (1) as a command sent
  afterwards; commands still running when the agent is replaced fail with
  `agent shut down while the command was running; retry it` instead of waiting
  for the command timeout. A reconnecting agent reports its sync state again
  so `kb admin rbac status` is current.
- **`kb -v=<n>` reaches kubectl**, viewers may run `kb auth can-i`, the
  `--from-file` refusal says how to send the object instead, and
  `kb admin rbac status` shows times in seconds.

## [0.2.2-alpha.1] - 2026-10-21

### Fixed

- **Restarting an agent no longer breaks its cluster.** A re-registered agent
  (rollout, crash, reschedule) now replaces the previous registration for its
  cluster. Before, the stale agent stayed registered and most requests failed
  with `agent is disconnected`. Commands queued for the replaced agent move to
  the new one, and an agent shutting down reports the command it was running
  instead of leaving the caller waiting for the command timeout.
- **In-cluster agents default to the `default` namespace.** Commands without
  `-n` ran in the agent's own namespace (e.g. `kbridge`). An explicit
  `POD_NAMESPACE` on the agent is still honoured.
- **`kb apply -f` (and `create`/`delete`/`replace`/… `-f`) works with local
  files.** Files, directories (`-R`) and `-f -` are read by the CLI and sent to
  the agent. Before, `-f` was mistaken for `--follow`: the path was resolved on
  the agent, failures exited 0, and `-f -` hung. Local `-k <dir>` now fails
  with a hint instead.
- **Streaming commands exit with kubectl's exit code.** `kb logs -f <missing>`
  exited 0.
- **`kb exec -i` forwards end of input.** Piping a script or file into
  `kb exec -i … -- sh` hung after the input ended.
- **First-run hint.** With no control plane URL configured, the CLI now names
  the config file and key to set instead of a non-existent `kb config set`.

## [0.2.1-alpha.1] - 2026-10-07

### Changed

- **Relicensed from Elastic License 2.0 to Apache License 2.0.** Releases up to
  and including `v0.2.0-alpha.1` remain under ELv2.

## [0.2.0-alpha.1] - 2026-08-24

### Changed

- **BREAKING — the "central" component is now the "control plane".** The rename
  is complete and there are no compatibility aliases: old names stop working.

  | Surface | Before | After |
  |---|---|---|
  | Binary | `kbridge-central` | `kbridge-control-plane` |
  | Image | `ghcr.io/why-xn/kbridge-central` | `ghcr.io/why-xn/kbridge-control-plane` |
  | Helm chart | `kbridge-central` | `kbridge-control-plane` |
  | In-cluster Service | `<release>-central` | `<release>-control-plane` |
  | Control plane config | `central.yaml` | `control-plane.yaml` |
  | Agent config key | `central:` | `control_plane:` |
  | Agent chart values | `central.*` | `controlPlane.*` |
  | CLI config key | `central_url` | `control_plane_url` |
  | Environment variable | `KBRIDGE_CENTRAL_URL` | `KBRIDGE_CONTROL_PLANE_URL` |
  | Go package | `internal/central` | `internal/controlplane` |
  | Proto message | `CentralStreamMessage` | `ControlPlaneStreamMessage` |

  The gRPC wire format is unchanged — only the message's name differs, and field
  numbers are untouched, so a renamed control plane and an older agent still
  interoperate at the protocol level.

  **Migration:**

  1. **CLI** — run `kb login` again, or rename `central_url` to
     `control_plane_url` in `~/.kbridge/config.yaml`. A stale `central_url` is
     ignored, and commands fail with "control plane URL not configured".
  2. **Helm** — the chart name and the Service name both change, so this is an
     uninstall/reinstall rather than an upgrade:
     `helm uninstall kbridge-central` then install
     `oci://ghcr.io/why-xn/charts/kbridge-control-plane`. Set
     `persistence.existingClaim` to the previous PVC to retain the database.
  3. **Agents** — point `controlPlane.url` at the new Service DNS
     (`kbridge-control-plane:9090`) and reinstall the agent chart. Agent tokens
     and the RBAC policy file are unaffected.

## [0.1.0-alpha.1] - 2026-08-24

First public pre-release. The feature set below is complete and end-to-end
tested, but interfaces — config keys, the RBAC policy schema, and REST API
paths — may still change before 1.0.0.

### Added

- **Multi-cluster kubectl proxy** — control plane + per-cluster agents connected via outbound gRPC; no inbound firewall rules or VPN required.
- **CLI (`kb`)** — kubectl-compatible command-line tool; anything that isn't a management command is forwarded to the selected cluster. `kbridge` remains as a back-compat symlink.
- **JWT authentication** — HS256 access tokens (1 h TTL) with opaque refresh tokens; the CLI transparently refreshes expired tokens so interactive sessions are uninterrupted.
- **Login rate limiting** — failed login attempts are rate-limited per IP to slow brute-force attacks; the server fails closed (startup aborted) if rate-limiter bounds cannot be satisfied.
- **Declarative file-based RBAC** — hot-reloaded policy file (ArgoCD-style) with roles, wildcarded rules (cluster / namespace / resource / verb), and user bindings by JWT email.
- **Audit logging** — every command (allowed, denied, failed, or timed out) recorded with user, cluster, command, result, and duration; queryable via `kb admin audit` and `GET /api/v1/admin/audit`.
- **Streaming logs and watch** — `kb logs -f` / `kb get pods -w` stream output live to the terminal until Ctrl-C.
- **Interactive exec** — `kb exec -it` allocates a full PTY for interactive shells; `-i` provides stdin-only mode.
- **Port-forward** — `kb port-forward` tunnels a pod port to localhost.
- **Server-authenticated TLS** — configurable for the HTTP REST API and the agent↔control plane gRPC channel; `make certs` generates a dev certificate.
- **Agent heartbeat health file + exec probe** — the agent writes a liveness file on every heartbeat; the Helm chart configures an exec-based liveness probe against it.
- **Secrets from file, environment variable, or inline** — `jwt_secret`, `token_pepper`, and agent tokens can be supplied as a file path (`_file` suffix), an env var, or a plain inline value; secrets shorter than 32 characters are rejected at startup.
- **Build-time version stamping** — `--version` flag on all three binaries; version, commit, and build date injected via `-ldflags` at `make build` time.
- **Helm charts** — production-grade charts for control plane and agent; support `existingSecret`, pod security contexts, control plane `token_pepper` and `streams` config, and the agent heartbeat exec probe.
- **End-to-end test suite** — Kind-based E2E tests covering login rate limiting, secret-from-file boot, and fail-closed startup (`make test-e2e`).

### Changed

- SQLite concurrency hardened: `busy_timeout` set and a single-writer serialisation lock applied to prevent `SQLITE_BUSY` errors under concurrent requests.
- Access token lifetime reduced to 1 hour (previously longer-lived); refresh rotation keeps sessions alive transparently.
- Helm chart: agent and control plane now read secrets from mounted files by default when `existingSecret` is configured, avoiding environment-variable exposure.
- Helm chart: pod security contexts tightened (non-root user, read-only root filesystem, dropped capabilities).
- Trusted-proxy configuration added to the Gin HTTP server to ensure accurate client-IP detection behind a load balancer or ingress.

### Security

- **Strong-secret enforcement (fail-closed)** — the control plane refuses to start if `jwt_secret` or `token_pepper` is shorter than 32 characters, preventing accidental weak-key deployments.
- **Agent token storage** — tokens are stored only as HMAC-SHA256 digests keyed by a server-side pepper; a stolen database alone cannot be used to verify guessed tokens.
- mTLS between agents and control plane is planned but deferred; the channel is currently protected by server-authenticated TLS only.

[Unreleased]: https://github.com/why-xn/kbridge/compare/v0.4.0-alpha.1...HEAD
[0.4.0-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.3.1-alpha.1...v0.4.0-alpha.1
[0.3.1-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.3.0-alpha.1...v0.3.1-alpha.1
[0.3.0-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.2.2-alpha.1...v0.3.0-alpha.1
[0.2.2-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.2.1-alpha.1...v0.2.2-alpha.1
[0.2.1-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.2.0-alpha.1...v0.2.1-alpha.1
[0.2.0-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.1.0-alpha.1...v0.2.0-alpha.1
[0.1.0-alpha.1]: https://github.com/why-xn/kbridge/releases/tag/v0.1.0-alpha.1
