# Configuration Reference

This page is the one list of every setting. Other pages link here rather than
repeating it.

## Three ways to set a value

| Way | Where it applies | How |
|-----|------------------|-----|
| Config file | control plane, connector, CLI | YAML; the control plane and connector read the file named by `--config` (or `KBRIDGE_CONFIG`), the CLI reads `~/.kbridge/config.yaml` (or `KBRIDGE_CLI_CONFIG`) |
| Environment variable | control plane, connector, CLI | the variables in each table below |
| Helm value | control plane chart, connector chart | the chart renders the config file from its values; with `auth.existingSecret` or `controlPlane.existingSecret` it also sets the `*_FILE` variables |

Precedence, highest first:

- **Most settings:** environment variable, then config file, then the
  built-in default. The CLI puts its `--cluster` flag above all of these.
- **Secrets** (the JWT secret, the token pepper, the admin password, the
  connector token, each grant webhook URL and secret): the `_FILE` environment variable, the plain environment
  variable, the `*_file` config key, then the inline value.
- **Helm** sets everything through values, which end up in the config file;
  besides the `*_FILE` variables for an existing Secret, the chart sets no
  other environment variables.

All components load configuration the same way: `DefaultConfig() →
LoadConfig(path) → applyEnvOverrides() → Validate()`. A value that fails
validation stops the component at start with the key and what to set.

The control plane and the connector read their files strictly: a key they
do not know, such as a misspelt one, stops them at start rather than being
dropped:

```text
Failed to load config: parsing config file control-plane.yaml: yaml: unmarshal errors:
  line 5: field acess_token_expiry not found in type controlplane.AuthConfig (correct or remove the key; docs/configuration.md lists every key)
```

## Control Plane (`control-plane.yaml`)

```yaml
server:
  http_port: 8080          # REST API port
  grpc_port: 9090          # gRPC (connector) port

database:
  driver: sqlite           # must be sqlite, the only database kbridge supports
  path: kbridge.db

auth:
  jwt_secret: "..."        # REQUIRED; use a long random value in production
  token_pepper: ""         # HMAC key for connector and user tokens at rest; empty = reuse jwt_secret
  access_token_expiry: 1h
  refresh_token_expiry: 168h
  admin_email: admin@kbridge.local    # seeded on first start if set
  admin_password: changeme
  admin_name: Admin

audit:
  retention_days: 90       # logs older than this are pruned
  cleanup_interval: 24h    # how often the prune job runs

bootstrap:                 # optional dev convenience; omit in production
  connector_token: "dev-token"
  connector_cluster: "dev-cluster"

rbac:
  policy_file: "configs/rbac.yaml"   # empty disables enforcement (allow-all)

tls:
  enabled: false
  cert_file: "certs/tls.crt"
  key_file: "certs/tls.key"

streams:
  max_concurrent: 50       # max simultaneous streaming sessions (logs -f / get -w)

ui:
  enabled: true            # serve the admin console at /
```

| Key | Env var | Helm value | Default | What it does |
|-----|---------|------------|---------|--------------|
| config file path | `KBRIDGE_CONFIG` (`--config` wins) | set by the chart | none: with neither, the control plane runs on built-in defaults, with RBAC off and no seeded admin, so `KBRIDGE_JWT_SECRET` is required | Which YAML file to read |
| `server.http_port` | — | `service.httpPort` | `8080` | REST API, console and `/health` |
| `server.grpc_port` | — | `service.grpcPort` | `9090` | gRPC port connectors dial |
| `database.driver` | — | — | `sqlite` | Must be `sqlite`; any other value is refused at start |
| `database.path` | — | `persistence.dbPath` | `kbridge.db`, relative to the working directory (chart: `/data/kbridge.db`) | SQLite file path; must not be empty, and its directory must exist and be writable, else the start fails with `opening database "<path>": … (check that its directory exists and the control plane can write it, or set database.path)` |
| `auth.jwt_secret` | `KBRIDGE_JWT_SECRET` | `auth.jwtSecret` | none, required | Signing key for access tokens; at least 32 characters, and published placeholders are refused |
| `auth.jwt_secret_file` | `KBRIDGE_JWT_SECRET_FILE` | `auth.existingSecret` (key `jwt_secret`) | — | Read the JWT secret from a file |
| `auth.token_pepper` | `KBRIDGE_TOKEN_PEPPER` | `auth.tokenPepper` | empty: falls back to `jwt_secret` | HMAC key for connector tokens and user tokens at rest. Set a dedicated value for key separation. Changing it invalidates existing connector tokens and user tokens (re-issue them, and rotate each token user's) |
| `auth.token_pepper_file` | `KBRIDGE_TOKEN_PEPPER_FILE` | `auth.existingSecret` (key `token_pepper`) | — | Read the pepper from a file |
| `auth.access_token_expiry` | — | `auth.accessTokenExpiry` | `1h` | Access token lifetime |
| `auth.refresh_token_expiry` | — | `auth.refreshTokenExpiry` | `168h` | Refresh token lifetime; also ends a console session. Must be at least `auth.access_token_expiry` |
| `auth.admin_email` | — | `auth.adminEmail` | empty (chart: `admin@kbridge.local`) | The admin account seeded on first start, when both email and password are set |
| `auth.admin_password` | `KBRIDGE_ADMIN_PASSWORD` | `auth.adminPassword` | empty (chart: `change-me`) | That account's first password. Only seeds: once the account exists, changing it does nothing. Not held to the API's 12-character minimum: below 8 characters, or `admin123`, the server only logs a warning. [Change it](cli.md#change-your-password) after the first login |
| `auth.admin_password_file` | `KBRIDGE_ADMIN_PASSWORD_FILE` | `auth.existingSecret` (key `admin_password`) | — | Read the admin password from a file |
| `auth.admin_name` | — | `auth.adminName` | `Admin` | Display name of the seeded admin |
| `audit.retention_days` | — | `audit.retentionDays` | `90` | Audit rows older than this are pruned; `0` keeps them forever, a negative value is refused |
| `audit.cleanup_interval` | — | `audit.cleanupInterval` | `24h` | How often the prune job runs; must be positive |
| `bootstrap.connector_token` / `bootstrap.connector_cluster` | — | `bootstrap.connectorToken` / `bootstrap.connectorCluster` | empty | Seeds one connector token at startup, for development; prefer `kb admin connector-tokens create` |
| `rbac.policy_file` | — | `rbac.policy` (the policy itself; the chart writes it to a file) | empty: all authenticated users are allowed (chart: a policy with `admin` and `viewer`) | The [RBAC policy](rbac.md) |
| `tls.enabled` / `tls.cert_file` / `tls.key_file` | — | `tls.enabled` / `tls.secretName` (a `kubernetes.io/tls` Secret) | `false` | When `enabled`, `cert_file` + `key_file` are required; see [TLS](#tls) |
| `streams.max_concurrent` | — | `streams.maxConcurrent` | `50` (`0`/unset → 50) | Cap on concurrent streaming sessions; a negative value is refused |
| `ui.enabled` | `KBRIDGE_UI_ENABLED` | `ui.enabled` | `true` | Serve the [admin console](console.md) at `/` |
| `grants.max_duration` / `grants.default_duration` | — | — | `8h` / `1h` | **Next release.** Bounds on just-in-time grants |
| `grants.allow_self_approval` | — | — | `false` | **Next release.** Let a requester approve their own grant |
| `grants.notify[]` | `KBRIDGE_GRANTS_NOTIFY_<n>_URL` / `_SECRET` (+ `_FILE`) | — | — | **Next release.** Webhooks for grant events. `url` and `secret` each accept a `_file` variant; the env overrides are indexed by position. A chat webhook URL is a credential; keep it out of the file. See [rbac.md](rbac.md#notifications) |

Chart values that are not config keys (image, persistence, ingress,
resources) are described in the chart's
[values.yaml](../charts/control-plane/values.yaml). `replicaCount` must be `0`
or `1`: the chart refuses to render with more (`replicaCount must be 0 or 1:
the control plane keeps its data in one SQLite file, which allows one writer,
...`). The data volume is kept when the release is uninstalled; see
[Uninstall](operations.md#uninstall).

## Connector (`connector.yaml`)

```yaml
control_plane:
  url: localhost:9090      # control plane gRPC address
  token: dev-token         # connector token (bound to one cluster)
  tls:
    enabled: false
    ca_file: "certs/tls.crt"   # CA to verify control plane; empty = system roots
    insecure: false            # skip verification (dev only)

cluster:
  name: dev-cluster        # unique cluster identifier (must match the token)

kubernetes:                # how the connector reaches its own API server (in-cluster defaults shown)
  server: ""               # https://$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT when set in the pod
  ca_file: /var/run/kbridge/sa/ca.crt
  token_file: /var/run/kbridge/sa/token
  kubeconfig: ""           # dev/e2e only; overrides the three keys above

protected_namespaces: []   # namespaces kubectl through kbridge may not touch

sync:
  interval: 60s            # how often role bindings are re-checked against policy

health_file: /tmp/kbridge-connector-healthy   # set in the file only; no env var
```

| Key | Env var | Helm value | Default | What it does |
|-----|---------|------------|---------|--------------|
| config file path | `KBRIDGE_CONFIG` (`--config` wins) | set by the chart | `configs/connector.yaml`, then `/etc/kbridge/connector.yaml`, else built-in defaults | Which YAML file to read |
| `control_plane.url` | `KBRIDGE_CONTROL_PLANE_URL` | `controlPlane.url` | `localhost:9090` (chart: `kbridge-control-plane:9090`) | Control plane gRPC address, `host:port` with no scheme; anything else is refused at start: `control_plane.url must be host:port, such as control-plane.example.com:9090 (the gRPC port, no https://), got "<url>"` |
| `control_plane.token` | `KBRIDGE_CONNECTOR_TOKEN` / `CONNECTOR_TOKEN` | `controlPlane.token` | none, required: without it (or `controlPlane.existingSecret`) the chart refuses to render, and the connector stops at start naming `KBRIDGE_CONNECTOR_TOKEN` | Connector token, bound to one cluster |
| `control_plane.token_file` | `KBRIDGE_CONNECTOR_TOKEN_FILE` | `controlPlane.existingSecret` (key `token`) | empty | File holding the connector token. Precedence: `KBRIDGE_CONNECTOR_TOKEN_FILE`, `KBRIDGE_CONNECTOR_TOKEN`, `token_file`, `token`; `CONNECTOR_TOKEN` is read only when none of those is set |
| `control_plane.tls.enabled` | — | `controlPlane.tls.enabled` | `false` | TLS on the gRPC connection |
| `control_plane.tls.ca_file` | — | `controlPlane.tls.caCert` (the PEM itself; mounted as `/etc/kbridge/ca.crt`) | empty: system roots | CA that verifies the control plane |
| `control_plane.tls.insecure` | — | `controlPlane.tls.insecure` | `false` | Skip certificate verification; development only, never in production |
| `cluster.name` | `KBRIDGE_CLUSTER_NAME` | `cluster.name` | `default` (chart: `my-cluster`) | Cluster identifier; must match the token's `--cluster` |
| `kubernetes.server` | `KBRIDGE_KUBERNETES_SERVER` | — | `https://$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT` (port `443` if unset; empty outside a pod) | API server the connector's kubectl is pointed at |
| `kubernetes.ca_file` | `KBRIDGE_KUBERNETES_CA_FILE` | — | `/var/run/kbridge/sa/ca.crt` | CA that verifies the API server |
| `kubernetes.token_file` | `KBRIDGE_KUBERNETES_TOKEN_FILE` | — | `/var/run/kbridge/sa/token` | ServiceAccount token the connector uses for impersonation and binding sync |
| `kubernetes.kubeconfig` | `KBRIDGE_KUBECONFIG` | — | empty | Kubeconfig to use instead of the three keys above. Development and e2e only: reads the current context, with a token or client certificate; `exec` and `auth-provider` users are not supported. `~` is not expanded, so use an absolute path |
| `protected_namespaces` | `KBRIDGE_PROTECTED_NAMESPACES` (comma-separated) | `protectedNamespaces` | empty | Namespaces the connector refuses every request for by path (exec, logs, port-forward, reads, writes), in addition to its own. A cluster-wide list such as `kb get pods -A` still shows their objects, except Secrets. The chart always adds the release namespace; add the control plane's namespace when it runs in the same cluster. Adding one does not remove bindings already made there; see [Known limits](security.md#known-limits) |
| `sync.interval` | `KBRIDGE_SYNC_INTERVAL` | `sync.interval` | `60s` | Full re-check period for RoleBinding sync when nothing else triggers one, e.g. after a namespace is labelled for Pod Security (Go duration); must be positive, an unparsable env value fails validation |
| `health_file` | — | — | `/tmp/kbridge-connector-healthy` | Touched while the connector is connected; the chart's exec probe reads it. Set in the file only |

Validation: `kubernetes.server` and `kubernetes.token_file` are required unless
`kubernetes.kubeconfig` is set.

### Connector chart values

These chart values have no config key: they shape the connector's Kubernetes
permissions and network access. The chart's other values (image,
`replicaCount`, `serviceAccount`, `rbac.create`) are described in its
[values.yaml](../charts/connector/values.yaml).

The connector never hands its ServiceAccount token to kubectl. The chart turns off
the default token mount and projects the token, CA and namespace read-only
at `/var/run/kbridge/sa` (`defaultMode: 0400`; the kubelet adds group read for
the pod's `fsGroup: 10001`, the connector user).

| Value | Default | Purpose |
|---|---|---|
| `accessCeiling.clusterRoles` | `[view, edit, cluster-admin]` | ClusterRoles the connector may bind for kbridge users. Must not be empty. Lowering it does not remove bindings already made; see [Known limits](security.md#known-limits). |
| `accessCeiling.namespaces` | `[]` | Namespaces the connector may write RoleBindings in; empty means any. Must not include the release namespace. |
| `accessCeiling.clusterWide` | `true` | Allow ClusterRoleBindings (`clusterWide: true` in policy). |
| `serviceAccountToken.expirationSeconds` | `600` | Lifetime of the projected token; the kubelet rotates it. |
| `networkPolicy.enabled` | `false` | Render an egress NetworkPolicy (recommended). Requires `apiServerCIDRs` and `controlPlaneTo`; rendering fails without them. |
| `networkPolicy.apiServerCIDRs` | `[]` | API server endpoint IPs, e.g. `kubectl -n default get endpointslice kubernetes -o jsonpath='{.endpoints[*].addresses[*]}'` as `/32`s. |
| `networkPolicy.apiServerPorts` | `[443, 6443]` | API server ports. |
| `networkPolicy.controlPlaneTo` | `[]` | NetworkPolicyPeer list for the control plane, e.g. `[{ipBlock: {cidr: 203.0.113.10/32}}]`. |
| `networkPolicy.controlPlanePort` | `9090` | Control plane gRPC port. |

With the policy on, the connector can reach only the API server, the control plane
and `kube-dns` in `kube-system` (53/UDP and TCP).

## CLI (`~/.kbridge/config.yaml`)

```yaml
control_plane_url: https://control-plane.example.com
current_cluster: prod-us-east
token: ""                  # set by `kb login`
refresh_token: ""
insecure_skip_verify: false   # skip TLS verification for self-signed dev certs
```

The CLI has no Helm value. Precedence, highest first: the `--cluster` flag,
the environment variable, the config file.

| Key | Env var | Default | What it does |
|-----|---------|---------|--------------|
| config file path | `KBRIDGE_CLI_CONFIG` | `~/.kbridge/config.yaml` | Which YAML file to read and write. Not `KBRIDGE_CONFIG`, which the control plane and connector read for their own file |
| `control_plane_url` | `KBRIDGE_URL` | empty | Control plane URL, `https://HOST[:PORT]` (or `http://` for a lab), trailing `/` ignored; anything else is a usage error (exit 10) naming where the value came from. The first `kb login` asks for it and saves it. The stored session is sent only to this URL: with `KBRIDGE_URL` set to another one, `kb` reports not signed in |
| `current_cluster` | `KBRIDGE_CLUSTER` (`--cluster` wins) | empty | Cluster commands run on; set by `kb clusters use` |
| `token` / `refresh_token` | `KBRIDGE_TOKEN` or `KBRIDGE_TOKEN_FILE` (a file holding the token, surrounding whitespace trimmed; set one, not both) | empty | The session, set by `kb login`, cleared by `kb logout`; the file is written `0600`. Either variable replaces it with a [user token](agents.md) |
| `insecure_skip_verify` | — | `false` | Skip TLS verification, against a development control plane only |
| — | `KBRIDGE_TIMEOUT` | `5m` | One-shot command timeout, a duration from `1s` to `5m`; streams have none |
| — | `KBRIDGE_ERROR_FORMAT` | text | `json`: a failure kbridge produced is one JSON object on stderr; see [exit codes](cli.md#exit-codes) |
| — | `KUBE_EDITOR`, `EDITOR`, `VISUAL` | `vi` | Editor for `kb edit`, first one set wins; see [cli.md](cli.md#editing-kb-edit) |
| — | `SSL_CERT_FILE` | system roots | On Linux, a CA file to trust for a control plane with a private CA; see [security.md](security.md#4-trust-the-control-planes-ca-on-the-cli-keep-insecure_skip_verify-off) |

With `KBRIDGE_TOKEN` or `KBRIDGE_TOKEN_FILE` set ([agents.md](agents.md)):

- `kb` does not read or write the config file at all, so the URL must come
  from `KBRIDGE_URL` and the cluster from `--cluster` or `KBRIDGE_CLUSTER`;
  `insecure_skip_verify` is not read either.
- An invalid value is a usage error (exit 10) that names the variable.
- `KBRIDGE_TOKEN` or `KBRIDGE_TOKEN_FILE` set but empty, or a token file that
  is empty, is exit 11 (`unauthenticated`) naming the variable: a job whose
  secret did not resolve does not fall back to `kb login`.

## TLS

Server-authenticated TLS protects the HTTP API, the connector↔control plane gRPC channel,
and the CLI.

1. Generate a dev certificate (localhost + 127.0.0.1):

   ```bash
   make certs           # writes certs/tls.crt and certs/tls.key
   ```

2. Enable on the control plane (`tls.enabled: true`, point at the cert/key).
3. On the connector, set `control_plane.tls.enabled: true` and either `ca_file: certs/tls.crt`
   (verify) or `insecure: true` (skip — dev only).
4. For the CLI, use an `https://` `control_plane_url`. With a certificate from a
   private CA, give the CLI the CA as
   [security.md](security.md#4-trust-the-control-planes-ca-on-the-cli-keep-insecure_skip_verify-off)
   describes.

The same certificate secures both the HTTP and gRPC servers.
