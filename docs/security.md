# Security Hardening Guide

This guide covers the security controls built into kbridge and the steps operators
must take to harden a deployment. It complements the
[installation guide](installation.md) and is distinct from
[SECURITY.md](../SECURITY.md) at the repo root, which is the vulnerability
disclosure policy.

- **Part 1, the [checklist](#post-install-security-checklist)**: six steps to
  work through after an install, each with a check.
- **Part 2, the [security model](#security-model)**: what the checklist
  protects. [Terms](#terms), [two-layer authorization](#two-layer-authorization),
  [binding kbridge users in the cluster](#binding-kbridge-users-in-the-cluster),
  [known limits](#known-limits), and
  [what the platform enforces](#what-the-platform-enforces) whatever the
  configuration.

---

## Post-install security checklist

Work through these items after every new deployment before you give users the
control plane URL.

### 1. Change the admin password

The admin account is seeded from `auth.admin_email` / `auth.admin_password` in
`control-plane.yaml` (or the Helm chart's `auth.adminPassword`, or the `admin_password` key of `auth.existingSecret`) on first startup.
Change it immediately: `kb login` as the admin, then make the API call in
[Change your password](cli.md#change-your-password), with the seed password as
`current_password`.

The `admin_password` in the Helm values or Secret only seeds the first start:
after this change it no longer matches, and restarting does not reset it. See the
[API reference](api.md#post-apiv1authchange-password) for the full request/response.

> The bootstrap `admin_password` is not held to the 12-character minimum: the
> server only logs a warning at startup when it is `admin123` or shorter than
> 8 characters, and seeds it anyway. This is advisory — change it regardless;
> the new password must have at least 12 characters.

**Check:** the seed password no longer works and the new one does:

```bash
kb logout
kb login      # with the seed password
# Error: invalid email or password
kb login      # with the new password
# Login successful.
```

### 2. Set a dedicated `token_pepper`

Connector tokens and user tokens are stored as HMAC-SHA256 digests. By default the HMAC key falls
back to `jwt_secret`; set a separate key so a leak of one secret does not
compromise the other:

```yaml
# control-plane.yaml
auth:
  jwt_secret: "<generated>"
  token_pepper: "<separate-generated>"   # e.g. openssl rand -hex 32
```

Helm chart equivalent:

```yaml
auth:
  jwtSecret: "<generated>"
  tokenPepper: "<separate-generated>"
```

> Changing `token_pepper` invalidates all existing connector tokens and user
> tokens. Re-issue them with `kb admin connector-tokens create` and
> `kb admin users token rotate` after rotating.

**Check:** with `auth.existingSecret` as in the
[production install](production-install.md#2-pre-create-secrets), the Secret
holds its own pepper; one made with `openssl rand -hex 32` is 64 characters:

```bash
kubectl -n kbridge get secret kbridge-control-plane-secrets -o jsonpath='{.data.token_pepper}' | base64 -d | wc -c
# 64
```

### 3. Enable TLS on the control plane and the connector

Without TLS, passwords, tokens and every command and its output cross the
network in clear text.

**control plane** (binary / Docker):

```yaml
# control-plane.yaml
tls:
  enabled: true
  cert_file: /etc/kbridge/tls.crt
  key_file:  /etc/kbridge/tls.key
```

**control plane** (Helm):

```yaml
tls:
  enabled: true
  secretName: kbridge-control-plane-tls   # kubernetes.io/tls secret
```

**Connector** — set the matching CA and enable TLS:

```yaml
# connector.yaml
control_plane:
  tls:
    enabled: true
    ca_file: /etc/kbridge/tls.crt   # PEM CA to verify control plane
    insecure: false                  # never set to true in production
```

**Connector** (Helm):

```yaml
controlPlane:
  tls:
    enabled: true
    caCert: |
      -----BEGIN CERTIFICATE-----
      ...
      -----END CERTIFICATE-----
```

The certificate must name every host a client dials: the in-cluster Service
`kbridge-control-plane.<namespace>.svc` (what a connector in the same cluster
puts in `controlPlane.url`), any external host connectors in other clusters use,
and every hostname users put in `control_plane_url`. A name that is missing
fails the TLS handshake. `scripts/gen-certs.sh` (`make certs`) covers only
`localhost` and `127.0.0.1`, so it is for local development only; issue
production certificates with those names, for example with cert-manager (see
[production-install.md](production-install.md#3a-issue-the-control-planes-certificate)).

**Check:** the control plane answers over HTTPS (add `--cacert ca.crt` for a
private CA), and each connector shows `connected`:

```bash
curl https://control-plane.example.com/health
# {"status":"healthy","version":"v0.4.0-alpha.1"}
kb clusters list
# CURRENT  NAME          STATUS
#          prod-us-east  connected
```

### 4. Trust the control plane's CA on the CLI; keep `insecure_skip_verify` off

The CLI verifies the control plane's certificate against the system trust
store. When the certificate comes from a private CA, add that CA to the
system trust store of each user's machine, or on Linux point the CLI at it for
one shell:

```bash
export SSL_CERT_FILE=/path/to/ca.crt
kb login
```

The export lasts only for that shell; every later `kb` command needs it too.
Tell users to add the export to their shell profile (`~/.bashrc`,
`~/.zshrc`).

`insecure_skip_verify` in `~/.kbridge/config.yaml` defaults to `false`. Set it
to `true` only against a development control plane; it turns off certificate
checks, so anyone on the network path can read the password and tokens.
Confirm it is not left `true` on machines that were used for development:

```yaml
# ~/.kbridge/config.yaml
insecure_skip_verify: false
```

**Check:** `kb login` succeeds without `x509: certificate signed by unknown
authority`, and the config file keeps verification on:

```bash
grep insecure_skip_verify ~/.kbridge/config.yaml
# insecure_skip_verify: false
```

### 5. Remove `bootstrap.connector_token`

The `bootstrap` block is a dev convenience that seeds one connector token at startup.
The token is written in the config, so anyone who can read the file can
register a connector with it. Remove it (or leave it blank) in production:

```yaml
# control-plane.yaml
bootstrap:          # omit entirely, or:
  connector_token: ""
  connector_cluster: ""
```

Helm chart:

```yaml
bootstrap:
  connectorToken: ""
  connectorCluster: ""
```

Use `kb admin connector-tokens create --cluster <name>` to provision tokens through
the admin API instead.

Removing the block does not remove a token it already seeded: that token stays
valid until you revoke it.

**Check:** no token is described as seeded from config; revoke any that is:

```bash
kb admin connector-tokens list
# ID          CLUSTER      PREFIX         REVOKED  DESCRIPTION
# 3aeebebd-…  dev-cluster  dev-token-sta  false    bootstrap token (seeded from config)
kb admin connector-tokens revoke <id>
```

### 6. Use `existingSecret` — no plaintext secrets in Helm values

For Helm deployments, store `jwtSecret`, `tokenPepper`, and `adminPassword` in a
Kubernetes Secret and reference it rather than embedding values in `values.yaml`:

**control plane chart:**

```yaml
auth:
  existingSecret: kbridge-control-plane-secrets  # pre-created Secret name
  # jwtSecret, tokenPepper, adminPassword must NOT be set when existingSecret is used
```

The chart expects the Secret to contain the keys `jwt_secret`, `token_pepper`,
and `admin_password`. The control plane reads them from the mounted files via
`*_FILE` environment variables.

**Connector chart:**

```yaml
controlPlane:
  existingSecret: kbridge-connector-secrets   # pre-created Secret with key `token`; leave `token` unset
```

**Check:** the values Helm stores hold no secret. Both commands print nothing:

```bash
helm get values kbridge-control-plane -n kbridge | grep -E 'jwtSecret|tokenPepper|adminPassword'
helm get values kbridge-connector -n kbridge | grep 'token:'
```

---

## Security model

How kbridge decides what a command may do, what it does not protect against,
and what it enforces whatever the configuration.

### Terms

- **Window**: the TLS proxy on loopback inside the connector. kubectl reaches the
  API server only through it, with a one-off nonce instead of a credential;
  the window forwards each request with the connector's token, impersonating the
  user. See [Layer 2](#layer-2--the-connector-what-kubectl-can-actually-do).
- **`clusterAccess`**: the part of a policy role that says which ClusterRole
  the connector binds to the role's users, in which clusters and namespaces. See
  [rbac.md](rbac.md#cluster-bindings-clusteraccess).
- **`accessCeiling`**: a connector chart value, the most the connector may bind in
  its cluster whatever the policy asks for. See
  [Binding kbridge users in the cluster](#binding-kbridge-users-in-the-cluster).
- **Protected namespaces**: the connector's own (release) namespace and any listed
  in the chart's `protectedNamespaces`. The window refuses every request whose
  path names one, and the connector never binds there.
- **The admin account and the policy's `admin` role** are different things.
  The admin account is the user the control plane seeds from `auth.admin_*`;
  only it may run `kb admin` and open the [console](console.md). The policy's
  `admin` role decides which kubectl commands a user may run, nothing more.
- **Connector token**: the `kbc_...` secret a connector registers with, bound
  to one cluster and shown once at creation. See
  [admin.md](admin.md#connector-tokens).
- **User token**: the `kbu_...` secret a token user (an AI agent or a CI job)
  signs in with instead of a password; it always expires. A user token and a
  connector token are each refused in the other's place. See
  [User tokens for AI agents and CI](#user-tokens-for-ai-agents-and-ci).
- **Token pepper**: `auth.token_pepper`, the HMAC key connector tokens and user
  tokens are stored under. When it is empty, `jwt_secret` is used.

### Two-layer authorization

kbridge applies authorization at two independent layers, in order: the kbridge
policy on the control plane, then Kubernetes RBAC on the cluster, evaluated as
the requesting user. A command runs only when both allow it.

#### Layer 1 — kbridge RBAC policy (what users may request)

The control plane enforces the kbridge policy file (`rbac.policy_file` in
`control-plane.yaml`) **before** any command reaches a cluster. It controls which authenticated
users may run which verbs on which resources in which clusters and namespaces:

```yaml
roles:
  - name: developer
    rules:
      - clusters: ["dev-*", "staging"]
        namespaces: ["*"]
        resources: ["pods", "deployments", "services"]
        verbs: ["get", "list", "logs", "exec"]

bindings:
  - subject: dev@corp.com
    roles: ["developer"]
```

Layer 1 checks every resource and namespace a command names, read the way
kubectl v1.31 reads the command, with kubectl's own tables of commands and
flags: a command or flag that is not in them is refused, since kbridge
cannot check what it cannot read. For manifests what kubectl receives is what
was checked: the control plane parses the manifest, checks each object as
its own kind in its own namespace, and sends kubectl its own copy of exactly
those objects, never the bytes the client sent, or nothing when one object
is not allowed. A manifest that could be read two ways is refused.
[rbac.md](rbac.md#how-a-kubectl-command-maps-to-a-request) has the rules.

A request denied by this layer is rejected at the control plane with `403`
(kind `denied`) and recorded in the audit log with status `denied` — the
connector never sees it. A request in a protected namespace (next section)
is refused before this layer answers (`403`, kind `refused`, audited
`refused`): the connector reports its protected namespaces when it
registers, and no role can unblock them.

See [rbac.md](rbac.md) for the full policy reference including wildcards,
hot-reload, and the `default` role.

#### Layer 2 — the connector (what kubectl can actually do)

Every command runs as the user who sent it. The control plane sends the
user's identity with each command, stream and port-forward, and the connector
impersonates `kbridge:<email>` on every request to the API server, so
Kubernetes RBAC bound to that user decides what the API server permits. The
connector refuses a command that carries no identity, and the control plane
answers `503` for a connector too old to impersonate. The connector's own
ClusterRole grants impersonation and what it needs to keep those users'
bindings in step with policy, up to the chart's `accessCeiling` (see
[Binding kbridge users in the cluster](#binding-kbridge-users-in-the-cluster)).
kubectl itself never holds the connector's credential.
For each command the connector starts kubectl with an empty kubeconfig and a
minimal environment, pointed by flags at a TLS proxy on loopback inside the
connector (the "window"), with a one-off nonce as its bearer token. The nonce is
valid until that command ends. The window:

- accepts only requests that carry a live nonce;
- strips any `Authorization` and `Impersonate-*` headers and forwards with the
  connector's own token, re-read from disk on every request so kubelet rotation
  takes effect, adding `Impersonate-User: kbridge:<email>` and
  `Impersonate-Extra-Kbridge-Request-Id: <request id>`;
- refuses any request whose path names a protected namespace: the connector's own
  namespace (the Helm release namespace) and any listed in
  `protected_namespaces` (`protectedNamespaces` in the chart). This covers
  `exec`, `logs`, `port-forward`, `create token` and every object read or
  written in those namespaces. A cluster-wide list or watch names no
  namespace, so `kb get pods -A`, `kb get events -A` and the like still return
  objects in protected namespaces; only Secrets are refused cluster-wide (next
  item). The control plane refuses a command, stream, exec or port-forward
  in a protected namespace before it reaches the connector, with
  `namespace "<ns>" is reserved for the kbridge connector` (exit 13); the
  window is the check that remains when a connector older than v0.4.0 does
  not report them;
- refuses `GET /api/v1/secrets` and `/api/v1/watch/secrets`, the cluster-wide
  secrets list and watch.
- refuses the kubelet node proxy, `/api/v1/nodes/<node>/proxy/...`, which
  reaches every pod on a node without a namespace in the path;
- refuses `/api/v1/namespaces/<ns>/serviceaccounts/<name>/token`
  (`kb create token`), so the token API never hands a user a ServiceAccount
  token. A user allowed to create Secrets can still read one from a token
  Secret; see [Known limits](#known-limits).

The chart mounts the token as a projected volume at `/var/run/kbridge/sa`
(default 10 minute expiry) and leaves nothing at the default ServiceAccount
path.

These argument checks run before kubectl starts, first on the control plane
(refusal is a `403` with kind `refused`, and a `refused` audit row) and again
on the connector:

- **Connection flags** (`--server`, `--token`, `--kubeconfig`, `--context`,
  `--as`, client certificate and TLS flags and the like) are refused, so a
  command cannot point kubectl somewhere other than the window or swap
  credentials.
- **File flags** (`--from-file`, `--from-env-file`, `-k`, `--template`,
  `-f` with anything other than `-`, and similar) are refused, so kubectl
  never reads a file on the connector. The `kb` CLI reads local files and fetches
  `-f <URL>` itself and sends the content on stdin. The verbs `cp`, `proxy`,
  `plugin`, `config` and `kustomize` are refused outright.
- **`port-forward` outside the port-forward path** is refused: on the
  one-shot or stream path kubectl would listen on the connector pod, a
  tunnel into the cluster open to anything that can reach that pod.
  `kb port-forward` listens on the user's machine.
- **Commands that act past the policy or on the connector** are refused:
  `--raw` on any verb (any API path), `create token` (a service account
  token), the `edit` verb, `apply edit-last-applied` and `--edit` (an editor
  on the connector), and `cluster-info dump --output-directory` (files on the
  connector). See [rbac.md](rbac.md#refused-for-everyone).

The window keeps the connector's token out of kubectl's arguments, kubeconfig
and environment. kubectl still runs as the connector's uid, so the flag checks
above are what stop a command from reading the token file; and the window
narrows what a user can reach through kbridge, not what a compromised
connector can do. Both are in [Known limits](#known-limits).

#### How the layers interact

| kbridge policy | Kubernetes RBAC for `kbridge:<email>` | Outcome |
|----------------|---------------------------------------|---------|
| allows `get pods` | grants `get pods` | Request succeeds |
| denies `delete pods` | grants `delete pods` | Rejected at the control plane (`403`, audited `denied`); connector never called |
| allows `delete pods` | no binding | Kubernetes refuses: `User "kbridge:<email>" cannot delete resource "pods"` |
| allows `create pods` | grants `create pods` | Admission still applies as the user, e.g. PodSecurity `baseline` refuses a `hostPath` pod |

---

### Binding kbridge users in the cluster

Each kbridge user appears to Kubernetes as the user `kbridge:<email>` (with the
group `system:authenticated`). The connector binds those users as the policy's
`clusterAccess` says (see [rbac.md](rbac.md#cluster-bindings-clusteraccess)):
it creates `kbridge-<role>-<clusterRole>` bindings labelled
`app.kubernetes.io/managed-by=kbridge`, puts them back when someone edits them,
and deletes them when policy stops asking for them. `kb admin rbac status`
shows whether each cluster matches.

The connector chart's `accessCeiling` is the most the connector may hand out:

```yaml
accessCeiling:
  clusterRoles: [view, edit, cluster-admin]  # ClusterRoles the connector may bind
  namespaces: []               # empty = any namespace except the protected ones
  clusterWide: true            # allow ClusterRoleBindings
```

These are the defaults, so a fresh install works with the default policy
(`admin` is bound to `cluster-admin`, `viewer` to `view`, cluster-wide). A
cluster owner can lower the ceiling, for example to `[view, edit]` with
`clusterWide: false`, to limit what any kbridge policy can grant there.
Lowering it stops only new bindings: those the connector already made stay until
you delete them by hand; see [Known limits](#known-limits).

The connector's ServiceAccount gets `bind` on those ClusterRoles only, write
access to RoleBindings (cluster-wide, or in the listed namespaces), write
access to ClusterRoleBindings only with `clusterWide`, and list and watch on
both kinds everywhere. Kubernetes enforces this: a policy that asks for more
than the ceiling allows gets a `403` for that binding, and the other bindings
still apply. A ClusterRole outside the ceiling is reported by
`kb admin rbac status` as `clusterRole <name> is outside this cluster's
accessCeiling`. The connector, not Kubernetes, refuses the release
namespace and `protectedNamespaces`, bindings not named `kbridge-`, and
subjects that are not `kbridge:` users. The chart refuses to render with an
empty `clusterRoles` or with the release namespace in `namespaces`.

A new user's bindings appear within 30 s
([RBAC sync](operations.md#rbac-sync)); until then the API server refuses
their requests. A user with no binding can still reach kbridge but every request is
refused by the API server. `kb auth whoami` prints the name Kubernetes sees. Bindings
you make by hand for `kbridge:` users still work, and the connector leaves any
binding without its label alone.

#### Kubernetes audit log

Requests made through kbridge appear in the API server audit log with:

- `user.username`: the connector's ServiceAccount,
  `system:serviceaccount:kbridge:kbridge-connector` with the quick start's names;
- `impersonatedUser.username`: `kbridge:<email>`, the user RBAC was evaluated for;
- `impersonatedUser.extra.kbridge-request-id`: the id the control plane gave the
  command, stream or port-forward session.

The request id is the one in the control plane log line
`Queued command <id> for cluster <name>`. The kbridge audit row (`kb admin
audit`) records the user email, cluster, command and time but not the id, so
match it to the Kubernetes audit event by email, cluster and time.

### Known limits

Each limit, and what to do about it.

#### Commands

- **A file copy through `kb exec -i` can stop from around 5 MB** with
  `Error: canceled` (exit 16), never a silently short file: streams have no
  flow control yet. Compress it in the pod first
  (`kb exec -i POD -- gzip -c FILE > FILE.gz`) or copy it in pieces, and
  always compare `kb exec POD -- sha256sum FILE`.
- **kubectl's stderr is apart from stdout on one-shot commands only.** On a
  stream (`logs -f`, `get -w`) both arrive on `kb`'s stdout: parse output
  from an ordinary command.
- **kbridge's tables of kubectl's commands and flags are kubectl v1.31's**,
  the kubectl the connector ships, so a flag not in them is refused
  ([rbac.md](rbac.md#flags)) and a flag newer kubectl reads differently would
  be read the v1.31 way. Run the connector image as released: one built with
  another `KUBECTL_VERSION` gives kbridge's checks a kubectl they were not
  written for.

#### What the policy does not see

- **A role allowed to create Secrets can mint a long-lived credential**: a
  `kubernetes.io/service-account-token` Secret, whose token Kubernetes puts in
  it for the user to read back. kbridge refuses `create token`, but its policy
  does not look inside a Secret and the window does not refuse it: the
  cluster's RBAC decides, and `edit` allows it. Grant Secret creation only
  where a user may hold such a token.
- **`edit` lets users run pods as that namespace's ServiceAccounts**, and so
  use whatever those ServiceAccounts may do. Grant `edit` only where the
  namespace's ServiceAccounts hold no more than the user should.
- **`logs`, `exec`, `attach` and `port-forward` are checked as pods**, whatever
  their argument names. With `TYPE/NAME` kubectl reads the named object to
  find its pods, so a user allowed pods learns whether that object exists, not
  its content (`kb logs secret/db` answers `secrets "db" not found` when there
  is none). kubectl reads the object as the user, so only a kind their cluster
  binding may read leaks this way: under `view`, which cannot read Secrets,
  the answer is Forbidden whether the Secret exists or not.
- **A custom resource whose short name is also a built-in's is checked as the
  built-in**: with a CRD that declares `cm`, `kb get cm` is checked as
  configmaps. kubectl resolves the short name to the built-in too, and warns
  that it could also match the custom resource. Name a custom resource by its
  plural or `plural.group`, which the policy matches as written.
- **A built-in kind name declared under another API group is checked as the
  built-in**: `kind: Pod` with `apiVersion: evil.io/v1` is checked as pods.
  The API server then acts on the custom kind, if one exists, under the
  cluster's RBAC, which still decides.
- **A rule entry without a group matches a custom kind in any group**:
  `resources: ["widgets"]` admits `kind: Widget` of `example.com` and of
  `other.io`. Write `widgets.example.com` to name one group.
- **Upper-case short names (`kb get PO`) are checked as the resource**, but
  kubectl refuses them (`the server doesn't have a resource type "PO"`), so
  they only fail later. Use lower-case names.

#### Cluster bindings

- **Cluster-wide `edit` or `admin` bindings are not checked for Pod
  Security.** The connector refuses a namespaced binding to a role that can
  create pods unless the namespace enforces `baseline` or `restricted`, but a
  ClusterRoleBinding (`clusterWide: true`) reaches every namespace, including
  ones that enforce nothing, where a `hostPath` pod can read any token on its
  node, the connector's included. Enforce Pod Security cluster-wide (an
  `AdmissionConfiguration` with `defaults.enforce: baseline`), or do not use
  `clusterWide` for roles that can create pods.
- **Lowering `accessCeiling`, or adding a namespace to `protectedNamespaces`,
  does not remove existing bindings.** It stops new ones, but the connector
  does not delete those it made, and loses the right to once its write access
  is narrowed; `kb admin rbac status` may even show `in sync` while a binding
  above the new ceiling is still there. A fix is planned. Until then, delete
  kbridge's bindings by hand as the cluster owner; the connector recreates
  what the new ceiling still allows on its next sync, and
  `kb admin rbac status` reports the rest:

  ```bash
  kubectl delete clusterrolebindings -l app.kubernetes.io/managed-by=kbridge
  kubectl delete rolebindings -A -l app.kubernetes.io/managed-by=kbridge
  ```

#### Trust in kbridge's own parts

- **A compromised control plane can bind the ceiling roles to anyone** in any
  namespace that is not protected, and send commands as any `kbridge:` user:
  it decides who holds which role. The connector checks only the shape of each
  binding (name, namespace, `kbridge:` users), and `accessCeiling` caps what
  can be bound; the ceiling is not a boundary against a compromised control
  plane, which can act through any user bound to `cluster-admin`. Keep the
  ceiling to what your policy needs.
- **A compromised connector, or its stolen ServiceAccount token, can
  impersonate any user name** (not groups or service accounts). Kubernetes
  cannot limit `users impersonate` to the `kbridge:` prefix, so the
  connector's credential reaches every binding whose subject is a `User`,
  `kbridge:` or not. Bind people outside kbridge by group. The chart's
  optional `networkPolicy` limits the connector's egress to the API server,
  the control plane and cluster DNS, so a compromised connector cannot send
  what it holds elsewhere; it does not limit what it can do through the API
  server. A stolen connector token (`kbc_`, `kbat_`) holds no cluster
  credential: it lets its holder connect as that cluster and receive the
  commands users send there. [Revoke it](operations.md#connector-token-rotation).
- **kubectl runs as the connector's uid**, so it can read the token file the
  same way the connector does. The connection and file flag checks are what
  keep a command from reading it or sending it elsewhere, and a gap in them is
  a token leak. Running kubectl under a second uid that cannot read the token
  is the planned fix.
- **kbridge's own audit log is editable** by whoever can reach the control
  plane's host or database. The Kubernetes audit log records the same
  requests under `impersonatedUser`.
- **Per-call connector authentication is the connector id issued at
  registration**, and TLS is server-authenticated only: no client
  certificates. Mutual TLS is planned before a stable release.

#### Scale and operations

- **One control plane replica.** SQLite allows one writer, so there is no HA
  or multi-writer support: the chart refuses `replicaCount` above 1, and
  `database.driver` must be `sqlite`. [Back up](operations.md#backup) before
  every upgrade.
- **Database access is serialized.** Under heavy concurrent load, commands
  queue behind database writes. This is a deliberate trade-off for SQLite
  correctness; a future PostgreSQL driver would remove it.
- **No Prometheus metrics endpoint.** Operational visibility is the
  structured stdout logs and the audit log
  ([Logs & Health](operations.md#logs--health)).
- **`kb port-forward` has no idle timeout.** A session with no traffic holds
  the tunnel open until Ctrl-C or a pod restart. A proxy in front of the
  control plane may still close it; see
  [production install](production-install.md#why-not-an-http-ingress).

### What the platform enforces

These controls are built into kbridge and are not configurable away. They
provide a hardened baseline regardless of how the deployment is configured.

#### Every resource a command names is checked

Each resource and namespace a command names, and each object of a manifest
as its own kind, is checked against the policy, read the way kubectl v1.31
reads the line; a command that would reach past the policy or act on the
connector is refused for everyone. See [Layer 1](#layer-1--kbridge-rbac-policy-what-users-may-request)
and [rbac.md](rbac.md#how-a-kubectl-command-maps-to-a-request).

#### Strong-secret enforcement (fail-closed)

The control plane refuses to start if `jwt_secret` is not set, is shorter than 32
characters, or matches a published placeholder (the development default or the
old chart value). The Helm chart refuses to render without `auth.jwtSecret` or
`auth.existingSecret`. The startup check is fail-closed: a misconfigured
secret is a fatal error, not a warning. Generate a secret with:

```bash
openssl rand -hex 32
```

#### Short-lived access tokens with transparent refresh

Access tokens expire after **1 hour** (both the compiled default and the Helm
chart default — tighten with `auth.accessTokenExpiry` for higher-security
environments). The CLI refreshes tokens transparently in the background; users
are not prompted to log in until the refresh token expires. Running `kb logout`
invalidates the refresh token on the server immediately — subsequent refresh
attempts are rejected.

Every request with a session token reads its account: a session whose
account was deleted or disabled is refused with `401` at once, not when the
token expires, a refresh for a disabled account is refused too, and the
admin flag is the account's current one. Streams and sessions already open
end on their own. Responses that may carry a session or a token are sent
with `Cache-Control: no-store`.

#### Admin accounts cannot be locked out

Deleting or disabling the seeded admin (`auth.admin_email`), or the last
active admin, is refused with `409`; change the seeded admin's password
instead.

#### Emails ignore case

An account's email is stored trimmed and lower-cased, and sign-in, user
creation and policy `bindings` subjects compare it ignoring case:
`Dev@Example.com` in a policy matches the account `dev@example.com`, and a
second account that differs only by case is refused. The cluster binding
names the account's stored email, `kbridge:<email>`.

#### Login rate limiting

The `/auth/login` endpoint is rate-limited. Clients that exceed the limit receive
`429 Too Many Requests`. The limit is keyed by client IP and email, and protects
against credential stuffing and brute-force attacks. Behind a load
balancer Service, an ingress controller or another proxy the control plane
usually sees the node's or the proxy's address, not the user's (it does not
trust `X-Forwarded-For`), so the limit is effectively per email.

#### Connector tokens hashed with HMAC + pepper

Connector tokens are stored only as an HMAC-SHA256 digest keyed by `token_pepper`
(falling back to `jwt_secret` when `token_pepper` is not set). The plaintext
token is shown exactly once at creation and never stored. A stolen database
cannot be used to verify or forge tokens without the pepper. See
[Connector-token rotation](operations.md#connector-token-rotation) for the rotation
procedure.

#### User tokens for AI agents and CI

An AI agent or a CI job signs in as a token user; see
[agents.md](agents.md). The model:

- **A user signs in one way.** A password user has no token; a token user has
  no password and cannot sign in with one, refresh a session, change a
  password, use the console or `/api/v1/admin/*`, or create tokens. The
  kbridge admin account is never a token user. Converting an account is
  delete and recreate.
- **The same checks as a password.** A request with a user token goes through
  the same policy check, impersonation as `kbridge:<email>`, and audit as any
  other; there is no second authorization path.
- **A token always expires**, after 1 to 365 days (30 by default). It is
  `kbu_` and 32 random bytes, stored as an HMAC digest like connector tokens,
  shown once, and never readable again.
- **Rotation overlaps, revocation does not.** A rotation keeps the old token
  working for a grace period (0 to 168 hours, 24 by default) and never past
  its own expiry; at most two tokens work at a time. Revoke ends every token
  of the account at once.
- **Every refusal looks the same.** An unknown, expired or revoked token, or
  one whose user was deleted, gets the same `401`; the reason goes to the
  server log with the token's prefix, never the token. The prefix is the
  stored one when the token was found, else the first 8 characters only of a
  value that starts with `kbu_`, `kbat_` or `kbc_`; anything else, such as a
  free-text bootstrap token or a pasted password, is logged with no part of
  it.
- **Admin actions are in the server log.** Creating or deleting a user,
  creating, rotating or revoking a user token, and creating or revoking a
  connector token each log one line with the admin's email, the action and
  its target, for example `user token rotated: user="bot@example.com"
  prefix=kbu_aXdN retiring=kbu_A_Hw retiring_ends=… by="admin@example.com"`.
  Emails, cluster names and ids are quoted, so a newline in one cannot forge
  a line. A token appears only as its stored prefix.
- **A token costs a database lookup.** A bearer that is not a JWT is looked
  up in the database, so a flood of bad tokens slows other requests (it does
  not stop them); a valid token writes its `last_used_at` at most once a
  minute. Put a rate limit in front of the control plane if that matters.
- **Passwords** need at least 12 characters wherever the API sets one: creating
  a user, `PUT /api/v1/admin/users/{id}` and change-password. The bootstrap
  `admin_password` only gets a startup warning below 8 characters.

**The two kinds of token never cross.** A user token signs in a user; a connector
token connects a cluster. They are kept in separate tables and created by
separate commands and console screens. Each is refused in the other's place,
and the refusal says which kind it is:

- `kb` refuses a connector token in `KBRIDGE_TOKEN` before it sends anything
  (exit code 11);
- the API refuses one with `401`, by lookup, whatever its prefix;
- the connector's registration refuses a user token.

The messages are in [agents.md](agents.md#user-tokens-and-connector-tokens).

**Where a token can leak.** `kb` takes a token only from the environment or a
file, never from a flag, so it stays out of process lists and shell history.
With a token from the environment `kb` writes nothing to disk. A stored
`kb login` session is sent only to the control plane it was created for, even
when `KBRIDGE_URL` names another one.

#### Audit log of every command

Every command attempt — allowed, denied, failed, or timed out — is recorded in
the audit log, a token user's under its email, with: user, cluster, namespace, command, exit code, duration, and
client IP (behind a load balancer or proxy, usually the node's or the proxy's
address). The log is queryable via `kb admin audit` or
`GET /api/v1/admin/audit`. Denied requests are included (status `denied`), so
the audit log is also useful for detecting over-broad expectations in the RBAC
policy. The [admin guide](admin.md#audit-logs) explains each status.

Logs are retained for `audit.retention_days` (default 90 days) and pruned
automatically.

## Next

[Onboard a user](admin.md#onboard-a-user), then [Operations](operations.md) for
backup and upgrades.
