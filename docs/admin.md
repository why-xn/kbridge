# Admin Guide

The tasks on this page use `kb admin …`: run `kb login` as the kbridge admin
account first. The equivalent HTTP API is shown after each, and most tasks can
also be done in the [admin console](console.md) at `https://<control-plane>/`.
See the [CLI reference](cli.md) and [API reference](api.md).

- **Only the kbridge admin account can do these.** `kb admin …` and
  `/api/v1/admin/*` require the account the control plane seeds from
  `auth.admin_*` in `control-plane.yaml` on first start. The admin flag lives
  on that user record, and there is no command or API call that grants it to
  another user yet.
- **The policy's `admin` role is a different thing**: it decides which kubectl
  commands a user may run ([RBAC policy](rbac.md)), not who may administer
  kbridge.

## Onboard a user

Five steps take a new person from nothing to running commands.

1. **Create the user.** Choose a first password of at least 12 characters
   and send it to them privately; step 5 shows how they change it. For an
   AI agent or a CI job, create a token user instead; see
   [Using kb from an AI agent or CI](agents.md).

   ```bash
   kb admin users create --email dev@example.com --name Dev --password <pw>
   ```

   Until a binding names them, they hold the policy's `default` role
   (`viewer` in the default policy): read-only.

2. **Give them a role.** Add a binding to the [policy](rbac.md) for a role
   it defines (the default policy has only `admin` and `viewer`; the
   [RBAC example](rbac.md#example) adds a `developer` role for the quick
   start's cluster `prod-us-east` and namespace `team-a`; change those to
   yours). A bound user
   holds only the roles listed, so list `viewer` too if they should keep it:

   ```yaml
   bindings:
     - subject: admin@kbridge.local   # your auth.adminEmail
       roles: ["admin"]
     - subject: dev@example.com
       roles: ["viewer", "developer"]
   ```

   With the Helm chart, the policy is the `rbac.policy` value. It replaces
   the whole policy, so start from the one in the chart's
   [values.yaml](../charts/control-plane/values.yaml) and keep the admin's
   binding. Then upgrade:

   ```bash
   # Production install: edit rbac.policy in your values file, then
   helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
     -n kbridge --version 0.4.0-alpha.1 -f values-control-plane.yaml

   # Quick start (installed with --set only): save the policy as policy.yaml, then
   helm get values kbridge-control-plane -n kbridge -o yaml > cp-values.yaml
   helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
     -n kbridge --version 0.4.0-alpha.1 -f cp-values.yaml --set-file rbac.policy=policy.yaml
   rm cp-values.yaml
   ```

   - Both keep what you set at install, such as `auth.jwtSecret`.
     `cp-values.yaml` holds the JWT secret and admin password, so the
     commands delete it.
   - Not `--reuse-values`: when the chart version changes it keeps the old
     chart's defaults, its image tag included (see
     [Helm upgrade](operations.md#helm-upgrade)).
   - The upgrade restarts the control plane, so `kb` fails for about 30 s
     ([why](operations.md#helm-upgrade)). If you reach it through
     `kubectl port-forward`, as in the quick start, the forward stays attached
     to the old pod and `kb` gets `EOF`: start it again once the new pod is
     ready.

   Without Helm, edit the policy file (or the ConfigMap it is mounted from).
   The control plane reloads it within 10 s; see
   [Reloading](rbac.md#reloading).

3. **Create and label the namespace, if the role binds one.** Every
   namespace in a role's `clusterAccess` must exist in the target cluster; the
   connector does not create it. A missing one shows in `kb admin rbac status` as
   `reading namespace "<ns>": ... not found` (or, for `view`,
   `... namespaces "<ns>" not found`): create it with
   `kubectl create namespace <ns>`. A namespace where the role binds `edit`
   also needs a Pod Security label; see
   [installation step 4](installation.md#step-4-label-namespaces-where-kbridge-grants-edit).

4. **Wait for `in sync`.** A new user's bindings, and a new role's, appear
   within 30 s ([RBAC sync](operations.md#rbac-sync)). Until then the API server refuses their requests, even the
   reads the `default` role allows, with kubectl's own
   `Error from server (Forbidden)` and exit code 1, and the row shows `drift`:

   ```bash
   kb admin rbac status
   # CLUSTER       VERSION   STATE    ERRORS  REPORTED
   # prod-us-east  84d5df48  in sync  0       2026-11-19T04:23:33Z
   ```

   An error under the row names the command that fixes it, for example the
   missing Pod Security label.

5. **Send them the control plane URL**, their email and first password (for
   a token user, the URL and the token; tell whoever runs it that access
   starts within 30 s), and
   point them at [You have a kbridge account](../README.md#you-have-a-kbridge-account)
   in the README, which tells them to
   [change their password](cli.md#change-your-password) after the first login.

Next, for you: [Operations](operations.md) for backup, upgrades and
troubleshooting.

## Users

Permissions come from the policy file, matched by email, so there is no
role-assignment API; see [Onboard a user](#onboard-a-user).

```bash
kb admin users list
```

To create a user through the API instead:

```bash
curl -X POST https://<control-plane>/api/v1/admin/users \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"email":"dev@corp.com","name":"Dev User","password":"..."}'
```

Passwords are bcrypt-hashed and never returned. A password needs at
least 12 characters, on create, on update and on change-password. Update name/active/password with
`PUT /api/v1/admin/users/{id}`; remove with `DELETE`.

### Token users

A token user signs in with a user token (`kbu_…`) and has no password: it is
how an AI agent or a CI job gets an account. Create, rotate and revoke its
token from the CLI or the console's Users screen:

```bash
kb admin users create --email deploy-bot@example.com --name "Deploy bot" --token --expires-in-days 30
kb admin users token rotate deploy-bot@example.com --grace 24h
kb admin users token revoke deploy-bot@example.com
```

- A token always expires: 1 to 365 days, 30 by default.
- Rotate keeps the old token working for the grace period (0 to 168 hours,
  24 by default), so the job can switch over without a gap. A second rotate
  during a grace period ends the older token at once.
- Revoke ends every token of the account at once. The account and its roles
  stay; rotate to issue a new token.
- A token user cannot use `kb admin`, the console, or password sign-in, and a
  password user cannot be given a token.

The whole setup, the environment variables and the exit codes are in
[agents.md](agents.md).

## Connector tokens

Each connector registers with a token bound to exactly one cluster. Generate one
with the CLI, then set it as the connector's `control_plane.token` (the plaintext is shown
only once):

```bash
kb admin connector-tokens create --cluster prod-us-east --description "prod connector" --expires-in-days 90
kb admin connector-tokens list --cluster prod-us-east   # prefixes, never the secret
kb admin connector-tokens revoke <id>
```

Tokens are stored only as an HMAC-SHA256 digest (keyed by `auth.token_pepper`,
which falls back to `jwt_secret`) — never in plaintext. The CLI's `list` shows
each token's ID, cluster, prefix, revoked flag and description. The API's
`GET /api/v1/admin/connector-tokens` also returns `last_used_at`, updated on every
successful registration, and `expires_at`; the console's Connector Tokens screen
shows both too. A token that is old and never used
is a good candidate to revoke.

Creating a token also registers its cluster: `kb clusters list` shows it as
`disconnected` until a connector connects with the token.

Via the API instead:

```bash
curl -X POST https://<control-plane>/api/v1/admin/connector-tokens \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"cluster_name":"prod-us-east","description":"prod connector","expires_in_days":90}'
# -> {"id":"...","token":"kbc_...","cluster_name":"prod-us-east",...}
# list:   GET    /api/v1/admin/connector-tokens[?cluster=<name>]
# revoke: DELETE /api/v1/admin/connector-tokens/{id}
```

**Revocation is immediate.** Revoking a token disconnects every connector using it
at once: its queued commands fail with `connector is disconnected`, `kb clusters
list` shows the cluster `disconnected`, and the connector cannot register again, so
its pod stops (CrashLoopBackOff) until it is given a new token. A dead connector
shows `disconnected` within seconds too; see
[operations](operations.md#connector).

**Rotation:** issue a new token, update the connector, then revoke the old one. In
that order the cluster stays connected. [Connector-token rotation](operations.md#connector-token-rotation)
has the commands and says what happens to running commands and streams.

For local development you can instead seed a token via the control plane's `bootstrap`
config (see [configuration](configuration.md)).

## Audit logs

Every command attempt that reaches the control plane is recorded with user,
cluster, command, namespace, exit code, duration, and client IP. A token
user's commands are recorded under its email, like anyone's.

```bash
kb admin audit --cluster prod-us-east --status denied --limit 100
```

| Status | When |
|---|---|
| `success` | The command ran and succeeded |
| `failed` | The command ran and failed; also a command refused because the cluster's connector is disconnected, with the error `connector is disconnected` and no exit code |
| `denied` | The policy refused it. The users page counts only these rows: a role can unblock them |
| `refused` | A rule kbridge applies to everyone refused it (a protected namespace, an unknown or blocked flag, a manifest kbridge cannot read one way only, output over the one-shot limit), as its `kind` says, with the reason in the error message |
| `timeout` | It hit its timeout (exit code `-1`), the connector did not answer within its timeout plus 5 s, or it found no free slot on the connector within its timeout (`the cluster is busy`) |
| `canceled` | The client went away, and the command was stopped or never started |

- **The namespace** is the one kbridge enforced: the command's
  `-n`/`--namespace`, else `default`, and `*` for `-A`.
- **Not recorded:** a line `kb` itself refuses before sending it (an unknown
  command or flag) never reaches the control plane.
- **What the CLI table shows:** time, user, cluster, status, exit code and
  command. The namespace, duration, client IP and error message are in the
  [console](console.md)'s row details and in the API response
  (`kb admin audit -o json`).

`--cluster` and `--status` match exactly (`--cluster prod` shows nothing for
`prod-us-east`); `--user` matches the email ignoring case.

Or `GET /api/v1/admin/audit` with `user`, `cluster`, `status`, `namespace`,
`command` (substring), `from`/`to` (RFC3339), `page`, `per_page` filters.

Logs older than `audit.retention_days` are pruned automatically every
`audit.cleanup_interval` (configured in `control-plane.yaml`).

## RBAC changes

Edit the policy (the file `rbac.policy_file` names, or `rbac.policy` in your
Helm values) and load it as [Reloading](rbac.md#reloading) describes: a file
change or `SIGHUP` reloads in place, a `helm upgrade` restarts the control
plane. Then run `kb admin rbac status` to see whether each cluster's
RoleBindings match the policy (see [RBAC sync](operations.md#rbac-sync)).
