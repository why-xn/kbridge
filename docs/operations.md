# Operations Guide

Day-2 operations for kbridge. In an incident, start with the
[Troubleshooting Runbook](#troubleshooting-runbook).

- [Troubleshooting Runbook](#troubleshooting-runbook): find the row that starts
  with what you see
- [Logs & Health](#logs--health)
- [Backup & Restore](#backup--restore-sqlite)
- [Upgrades](#upgrades): the control plane, then the connectors
- [Certificate renewal](#certificate-renewal)
- [Connector-token rotation](#connector-token-rotation) and
  [user-token rotation](#user-token-rotation)
- [Rotating the control plane's secrets](#rotating-the-control-planes-secrets)
- [RBAC sync](#rbac-sync)
- [Uninstall](#uninstall)

## Troubleshooting Runbook

Find the row that starts with what you see. The exit codes are `kb`'s
([exit codes](cli.md#exit-codes)).

| What you see | Cause | Fix |
|--------------|-------|-----|
| `Error: cluster "<name>": connector is disconnected` (a stream says `Error: cluster "<name>" cannot stream right now`, `exec -i` says `Error: cluster connector is disconnected`), exit 14; `kb clusters list` shows `disconnected` | The cluster's connector is down, crash-looping, or cannot reach the control plane | 1. `kubectl -n kbridge get pod -l app.kubernetes.io/name=kbridge-connector` 2. `kubectl -n kbridge logs <connector-pod> --tail=50` for the pod that is not `Running`: the log names the cause (next rows). During a rollout, `logs deploy/kbridge-connector` may show the healthy old pod. A pod that restarts without an error failed its exec probe, which reads `/tmp/kbridge-connector-healthy`: `kubectl -n kbridge describe pod <connector-pod>` |
| Connector log `Connector error: registering with control plane: registration rejected: <reason>`, where `<reason>` is `invalid connector token`, `connector token revoked`, `connector token expired`, `token not valid for requested cluster` or `this is a user token: it signs in a user and cannot connect a cluster`; the pod is in `CrashLoopBackOff` | The token is revoked, expired, wrong or a user token, or the control plane's `auth.token_pepper` (or, with the pepper empty, `jwt_secret`) changed (next row) | `kb admin connector-tokens list`: the connector's token `PREFIX` must be listed with `REVOKED` `false`; a token created with `--expires-in-days` also has an `expires_at` (`GET /api/v1/admin/connector-tokens`) that must be in the future. Issue a new one and give it to the connector as in [Connector-Token Rotation](#connector-token-rotation) |
| Every connector reports `invalid connector token`, and every user token is refused, right after a secret rotation | `token_pepper` changed, or `jwt_secret` was rotated with `token_pepper` empty. Every listed token is dead although `REVOKED` says `false`. Password users are refreshed silently while their refresh token is valid | Re-issue every connector token and `kb admin users token rotate` each token user ([Rotating the control plane's secrets](#rotating-the-control-planes-secrets)). Next time, set a dedicated `token_pepper` before rotating `jwt_secret` |
| Connector log `dialing control plane: context deadline exceeded` | Port 9090 is not reachable from the connector, a NetworkPolicy blocks it, or the connector's TLS does not match the control plane's certificate | `kubectl -n kbridge exec deploy/kbridge-connector -- nc -zv <control-plane-host> 9090`; check that `controlPlane.tls.caCert` is the CA that signed the control plane's certificate and that the host is in its names ([production install §8](production-install.md#8-verify-the-deployment)) |
| `Error: authentication required: run 'kb login' first`, exit 11 | You are logged out, or the refresh token expired (`kb` refreshes the access token on its own until then) | `kb login` |
| `Error: not signed in to <url>: the stored session is for another control plane; run 'kb login' or set KBRIDGE_TOKEN`, exit 11 | `KBRIDGE_URL` names another control plane than the one `kb login` signed in to | Unset `KBRIDGE_URL`, or run `kb login` against it |
| `Error: the token from the environment was refused: invalid or expired token; set a new user token in KBRIDGE_TOKEN`, exit 11 | The user token in `KBRIDGE_TOKEN` or `KBRIDGE_TOKEN_FILE` is wrong, expired or revoked, or `token_pepper` (or, with it empty, `jwt_secret`) changed | `kb admin users list` shows the token's state; issue a new one with `kb admin users token rotate <email>` ([User-Token Rotation](#user-token-rotation)) |
| `Error: this is a connector token: it connects a cluster and cannot be used to sign in`, exit 11 | `KBRIDGE_TOKEN` holds a connector token (`kbc_…`); `kb` sends nothing | Give the job a user token (`kbu_…`) from a token user ([agents.md](agents.md)) |
| `Error: permission denied: <verb> <resource> in namespace "<ns>" …`, exit 12, for a command the user expected to pass | The role does not allow one of the resources or namespaces the command names: every `TYPE/NAME`, every type of a comma list, the words after `--`, and the objects a verb implies (`drain` needs nodes and pods in all namespaces, `expose` services). The message names the first one, by its plural | Extend the role ([rbac.md](rbac.md#how-a-kubectl-command-maps-to-a-request)), or have the user leave out what the role does not cover |
| `Error: permission denied: the manifest has objects the role of <email> does not cover on cluster "<name>": <verb> <resource> in namespace "<ns>", …; nothing was applied: …` (`nothing was deleted` for `delete -f`, neither for a read such as `get -f`), exit 12 | Each object of a manifest is checked as its own kind; the role does not cover the ones listed, so none of the manifest was sent | Extend the role to those kinds ([rbac.md](rbac.md#manifests--f)), or have the user remove those objects |
| `Error: unknown flag --<flag> for kubectl <command>: kbridge passes on only the flags kubectl v1.31 has; …` or `Error: unknown command "<word>": did you mean …`, exit 13 | A flag or command kubectl v1.31 does not have; `kb` refuses it before sending anything | Fix the spelling (`kubectl <command> --help`) ([rbac.md](rbac.md#flags)) |
| `Error: namespace "<ns>" is reserved for the kbridge connector`, exit 13 | The command, or an object of its manifest, is in the connector's own namespace or a `protectedNamespaces` one; refused for everyone, admins included | Use another namespace; manage the connector's namespace with the cluster's own credentials |
| `Error: permission denied: cluster-info in all namespaces …`, exit 12 | `cluster-info dump` reads every namespace, so it needs a role with `resources: ["*"]` and `namespaces: ["*"]` | Run it as a user with such a role (`admin` in the default policy) |
| `Error: the manifest in <file>, line <l>: …` (or `on stdin`, `from <URL>`), exit 13 | kbridge refuses a manifest it cannot read one way only: a duplicate key, a YAML tag, an unquoted namespace such as `yes`, content that does not parse to the end | Fix the manifest at that line ([rbac.md](rbac.md#manifests--f)); no role change unblocks it |
| `Error: flag --raw is not allowed …`, `Error: kubectl create token is not supported through kbridge …`, `Error: flag --edit is not allowed …`, exit 13 | Refused for everyone, admins included | Use what the message names instead ([rbac.md](rbac.md#refused-for-everyone)) |
| `Error from server (Forbidden)`, exit 1, for a user created or bound less than 30 s ago | The connector binds users at its next heartbeat, within 30 s | Wait for `in sync` in `kb admin rbac status` ([RBAC sync](#rbac-sync)) |
| `x509: certificate signed by unknown authority` | The control plane's certificate comes from a private CA the CLI does not trust | Give the CLI the CA as [security.md](security.md#4-trust-the-control-planes-ca-on-the-cli-keep-insecure_skip_verify-off) describes |
| `x509: certificate is valid for <names>, not <host>`, or `x509: cannot validate certificate for <ip> because it doesn't contain any IP SANs` | The host or IP address you dial is not in the certificate | Dial a name the certificate lists, or add the one you dial to the Certificate's `dnsNames` ([production install §3a](production-install.md#3a-issue-the-control-planes-certificate)) and restart once it is reissued ([Certificate renewal](#certificate-renewal)); for a dev certificate, regenerate it with `make certs` |
| `x509: certificate has expired` while the Secret is fresh | The control plane still serves the certificate it read at start | Restart the control plane ([Certificate renewal](#certificate-renewal)) |
| Control plane exits at start with `Failed to load config: parsing config file <path>: yaml: unmarshal errors: line <n>: field <key> not found in type … (correct or remove the key; docs/configuration.md lists every key)` | The config file has a key the control plane does not know, often a misspelt one; it used to be dropped silently | Correct or remove the key ([configuration.md](configuration.md#control-plane-control-planeyaml)) |
| Control plane exits at start with `Invalid configuration: <key> must be …` (for example `database.driver must be sqlite, the only database kbridge supports, got "postgres"`) | A value that would not be applied as written | Set what the message names ([configuration.md](configuration.md#control-plane-control-planeyaml)) |
| Control plane exits at start with `Failed to create server: opening database "<path>": … (check that its directory exists and the control plane can write it, or set database.path)` | The database file cannot be created or opened at `database.path` | Create the directory, make it writable for the control plane's user, or set `database.path` |
| Connector exits at start with `Invalid config: control_plane.url must be host:port, such as control-plane.example.com:9090 (the gRPC port, no https://), got "<url>"` | `control_plane.url` has no port, or has a scheme | Give the gRPC address as `host:port` |
| Control plane log `a kbridge agent of 0.3.1 or older called <method>: replace it with kbridge-connector (CHANGELOG, Upgrading from 0.3.1-alpha.1)`, once per retry; the cluster shows `disconnected` | A 0.3.1 agent still runs in that cluster after the control plane was upgraded | Replace it with the connector ([Upgrading from 0.3.1-alpha.1](../CHANGELOG.md#upgrading-from-031-alpha1), step 3) |
| Control plane log `session rejected: <reason>, user="<email>"` (`user deleted`, `user inactive`, `user signs in with a token`), and the user gets `401` | A session whose account was deleted or disabled since sign-in is refused on its next request | Expected. Re-enable or recreate the account if that was a mistake |
| `Error: too many concurrent streams; try again later` (`logs -f`, `-w`) or `Error: too many concurrent sessions` (`exec -i`, `port-forward`), exit 16 | `streams.max_concurrent` live sessions are open (default 50) | Raise `streams.max_concurrent` (`streams.maxConcurrent` in the chart), or wait for sessions to end |
| `Error: login failed: {"error":"too many attempts, slow down","kind":"unavailable"}` | The [login rate limit](security.md#login-rate-limiting) | Wait a minute, then log in again |
| `helm install` or `helm upgrade` of an `oci://ghcr.io/why-xn/charts/…` chart fails with `Error: failed to authorize: failed to fetch oauth token: … https://ghcr.io/token…: 403 Forbidden` | An expired or revoked ghcr.io login stored by Docker (`docker login`) or Helm (`helm registry login`). The charts are public, but Helm sends the stored login and ghcr.io refuses it instead of serving the chart anonymously | `docker logout ghcr.io`, and `helm registry logout ghcr.io` if you signed in with Helm; each clears only its own store. Then run the command again |

## Logs & Health

### Control Plane

The control plane logs to stdout in a structured access-log format. In Kubernetes:

```bash
kubectl -n kbridge logs deploy/kbridge-control-plane -f
```

Each request line includes timestamp, method, path, status, latency, and client
IP. Health endpoint:

```bash
curl https://<control-plane-host>/health      # production install; add --cacert ca.crt for a private CA
curl http://localhost:8080/health             # quick start, through the port-forward
# {"status":"healthy","version":"v0.4.0-alpha.1"}
```

### Connector

The connector touches a sentinel file at `/tmp/kbridge-connector-healthy` on every
successful heartbeat. The chart's `exec` probes check its age: the pod is not
ready after 60 s without a heartbeat and is restarted after 180 s:

```yaml
livenessProbe:
  exec:
    command: ["sh", "-c", "test $(( $(date +%s) - $(stat -c %Y /tmp/kbridge-connector-healthy) )) -lt 180"]
```

If the connector stops sending heartbeats (e.g., the gRPC stream to the control plane drops),
the file goes stale and Kubernetes will restart the pod.

The control plane notices a dead connector within seconds, without waiting for
heartbeats: when the connector's gRPC stream closes, `kb clusters list` shows the
cluster `disconnected` and its queued commands fail with `connector is
disconnected`. If the connector's process died the stream closes at once; if its
node vanished, keepalive pings (every 5 s, 5 s to answer) close it within
about 10 s. A connector that is still alive reconnects and its next heartbeat
shows it `connected` again.

The connector runs up to 4 one-shot commands (`get`, `apply`, `exec` without
`-it`, ...) at once; a fifth, from any user, waits until one ends, and a
command whose client went away is stopped. Interactive exec and attach,
`logs -f`, `get -w` and `port-forward` are not delayed. See
[cli.md](cli.md#ordinary-commands-output-and-limits).

View connector logs:

```bash
kubectl -n kbridge logs deploy/kbridge-connector -f
```

## Backup & Restore (SQLite)

Backup and restore stop the control plane for a moment and work through a
helper pod that mounts its PVC (why: [below](#why-the-control-plane-stops)).
The commands assume the release `kbridge-control-plane` in namespace
`kbridge`.

### Helper pod

```bash
kubectl -n kbridge scale deploy/kbridge-control-plane --replicas=0
# The old pod keeps the database open until it is gone; wait for it.
kubectl -n kbridge wait --for=delete pod \
  -l app.kubernetes.io/name=kbridge-control-plane,app.kubernetes.io/instance=kbridge-control-plane \
  --timeout=120s
kubectl -n kbridge apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: kbridge-db
spec:
  securityContext:
    runAsNonRoot: true
    runAsUser: 10001
    fsGroup: 10001
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: db
      image: alpine:3.20
      command: ["sleep", "3600"]
      securityContext:
        allowPrivilegeEscalation: false
        capabilities: {drop: ["ALL"]}
      volumeMounts:
        - {name: data, mountPath: /data}
  volumes:
    - name: data
      persistentVolumeClaim: {claimName: kbridge-control-plane-data}
EOF
kubectl -n kbridge wait --for=condition=Ready pod/kbridge-db
```

Charts before standard Helm names called the PVC `<release>-control-plane-data`;
`kubectl -n kbridge get pvc` shows yours.

### Backup

```bash
# Start the helper pod (above), then:
kubectl -n kbridge exec kbridge-db -- sh -c 'cd /data && tar -cf - kbridge.db*' \
  > kbridge-backup-$(date +%Y%m%d).tar
kubectl -n kbridge delete pod kbridge-db
kubectl -n kbridge scale deploy/kbridge-control-plane --replicas=1
```

### Restore

```bash
# Start the helper pod (above), then restore the archive the backup step wrote.
# The redirect is checked before anything runs, so a wrong path deletes nothing.
BACKUP=kbridge-backup-20260115.tar
kubectl -n kbridge exec -i kbridge-db -- \
  sh -c 'rm -f /data/kbridge.db /data/kbridge.db-wal /data/kbridge.db-shm && tar -C /data -xf -' < "$BACKUP"
kubectl -n kbridge delete pod kbridge-db
kubectl -n kbridge scale deploy/kbridge-control-plane --replicas=1
```

### Why the control plane stops

The control plane stores all state in a single SQLite file at `/data/kbridge.db`
(the path set by `persistence.dbPath` in the Helm chart, defaulting to
`/data/kbridge.db`). The image has no `sqlite3`, and a copy of a live WAL-mode
database is not consistent, so the database is copied while no control plane
has it open.

### PVC snapshots

If your storage class supports `VolumeSnapshot`, take a PVC snapshot for
point-in-time cluster-level recovery before destructive changes:

```bash
kubectl -n kbridge apply -f - <<EOF
apiVersion: snapshot.storage.k8s.io/v1
kind: VolumeSnapshot
metadata:
  name: kbridge-control-plane-data-$(date +%Y%m%d)
spec:
  source:
    persistentVolumeClaimName: kbridge-control-plane-data
EOF
```

## Upgrades

### Helm upgrade

[Back up](#backup) first, then:

```bash
# Production install: pass the values file again, without --reuse-values
helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
  -n kbridge --version 0.4.0-alpha.1 -f values-control-plane.yaml

# Quick start (installed with --set only): save the values you set, then pass them
helm get values kbridge-control-plane -n kbridge -o yaml > cp-values.yaml
helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
  -n kbridge --version 0.4.0-alpha.1 -f cp-values.yaml
rm cp-values.yaml
```

From 0.3.1-alpha.1, follow
[Upgrading from 0.3.1-alpha.1](../CHANGELOG.md#upgrading-from-031-alpha1) in
the changelog instead: two bootstrap values are renamed, and each cluster's
agent is replaced by the connector.

- **Pass your values, not `--reuse-values`.** `--reuse-values` keeps the old
  chart's defaults as well as your values, so on a new chart version the image
  tag does not change and a value the new chart added is missing. From
  0.3.0-alpha.1 that upgrade fails with
  `nil pointer evaluating interface {}.enabled`. The
  [production install](production-install.md)'s values file, or the values
  `helm get values` saved, holds only what you set, so the new chart's
  defaults, its image tag included, apply.
- **`cp-values.yaml` holds the JWT secret and admin password** the quick start
  set with `--set`, so the commands delete it.
- **Pin the chart version** rather than overriding the image tag. From a
  clone, use `./charts/control-plane` in place of the `oci://…` reference.
- **Back up before every upgrade.** Schema migrations run on startup and add
  tables and columns, with no manual SQL; they are irreversible without a
  restore.
- **No rolling upgrade with SQLite.** SQLite allows only one writer, so the
  chart refuses `replicaCount` above 1. The chart uses the `Recreate`
  strategy, so the old pod stops before the new one starts. Every restart of
  the control plane (an upgrade, a `helm upgrade` that changes `rbac.policy`,
  `kubectl rollout restart`) makes `kb` fail for about 30 s: the old pod
  gives the connectors' streams up to 15 s to close, then the new pod starts
  and each connector registers again. A command sent meanwhile exits 14
  (`connector is disconnected`) or 16 (the connection was reset); retry it.

### Upgrading connectors

Upgrade the control plane first, then the connectors, one cluster at a time. In
each target cluster:

```bash
helm get values kbridge-connector -n kbridge -o yaml > connector-values.yaml
helm upgrade kbridge-connector oci://ghcr.io/why-xn/charts/kbridge-connector \
  -n kbridge --version 0.4.0-alpha.1 -f connector-values.yaml
rm connector-values.yaml
kubectl -n kbridge rollout status deploy/kbridge-connector
kb clusters list                     # the cluster's STATUS is connected again
```

The first command saves the values you set at install, so the upgrade keeps
them and takes the new chart's defaults, including its image tag. The file
holds the connector token if you set `controlPlane.token`, so the commands delete
it. From a clone, use `./charts/connector` in place of the `oci://…` reference.

The control plane works with connectors one release older, so each cluster keeps
working while its connector waits; upgrade every connector before the next control
plane upgrade. A 0.3.1-alpha.1 agent is the exception: it cannot connect to a
0.4.0-alpha.1 control plane, and is replaced, not upgraded, as
[the changelog](../CHANGELOG.md#upgrading-from-031-alpha1) describes. The upgrade
rolls the connector pod the same way a [token rotation](#connector-token-rotation)
does: the new pod takes the cluster over as soon as it registers, and a stream
the old pod serves ends with it.

## Certificate renewal

```bash
kubectl -n kbridge get certificate kbridge-control-plane-tls -o jsonpath='{.status.renewalTime}'
kubectl -n kbridge rollout restart deploy/kbridge-control-plane
```

The control plane reads its TLS certificate only when it starts. When
cert-manager renews the Secret, restart the control plane before the old
certificate expires, or users and connectors get `x509: certificate has expired`.
`renewalTime` is when cert-manager replaces the Secret: restart after that
time and before the old certificate's `notAfter`
(`-o jsonpath='{.status.notAfter}'`). After you add a host to the
Certificate's `dnsNames`, restart the same way once cert-manager reissues it.

The restart is a short outage: the chart uses the `Recreate` strategy, so the
old pod stops before the new one is ready. Open shells, `logs -f` streams and
port-forwards end, connectors reconnect, and one-shot commands fail with exit
14 for a few seconds. Do it in a quiet moment before `notAfter`.

## Connector-Token Rotation

Rotate in three steps: issue the new token, give it to the connector, then
revoke the old one. In that order the cluster stays connected.

**1. Issue the new token:**

```bash
kb admin connector-tokens create --cluster <cluster-name>
# Note the kbc_... value: it is shown only once.
```

**2. Give it to the connector**, the same way the connector was installed.

Inline token (`controlPlane.token`): the upgrade changes the config Secret,
which restarts the connector.

```bash
helm get values kbridge-connector -n kbridge -o yaml > connector-values.yaml
helm upgrade kbridge-connector oci://ghcr.io/why-xn/charts/kbridge-connector \
  -n kbridge --version 0.4.0-alpha.1 \
  -f connector-values.yaml --set controlPlane.token=<new-token>
rm connector-values.yaml
```

The file keeps the connector's other values and holds the old token, so the
commands delete it (not `--reuse-values`: see [Helm upgrade](#helm-upgrade)).

Existing Secret (`controlPlane.existingSecret`, `kbridge-connector-secrets` in the
[production guide](production-install.md)): update it, then restart the connector.

```bash
kubectl -n kbridge create secret generic kbridge-connector-secrets \
  --from-literal=token=<new-token> \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n kbridge rollout restart deploy/kbridge-connector
```

**3. Check the connector reconnected, then revoke the old token:**

```bash
kubectl -n kbridge rollout status deploy/kbridge-connector
kb clusters list                                     # STATUS back to connected
kb admin connector-tokens list --cluster <cluster-name>  # the old token's ID
kb admin connector-tokens revoke <old-token-id>
```

To tell the tokens apart, match the `PREFIX` column against the first 13
characters of the old `kbc_...` value (still in the connector's previous Secret
or values), or pick the token whose last use stopped: `last_used_at` in
`GET /api/v1/admin/connector-tokens` and Last Used on the console's Connector Tokens
screen. The new token's last use is the connector's registration just now.

Revoke only after the connector is back on the new token: revocation disconnects
any connector still using the old one at once, and that connector stops
(CrashLoopBackOff) until it gets a new token.

If the control plane's `auth.token_pepper` (or `jwt_secret` with an empty
`token_pepper`) is rotated, all existing connector tokens and user tokens become
invalid: re-issue the connector tokens, and `kb admin users token rotate` each
token user. See [Rotating the control plane's secrets](#rotating-the-control-planes-secrets).

### What happens to the connector during rotation

Each rotation rolls the connector pod (hot rotation, with no reconnect, is not
implemented). That costs no outage:

- **The new pod serves the cluster as soon as it registers.** The old one,
  once replaced, stands by until Kubernetes stops it: it does not exit or
  register again while the new connector is connected, so it does not take
  the cluster back.
- **If the new connector dies or disconnects first**, the standing-by
  connector registers again within 30 s and serves the cluster.
- **A command running on the old pod finishes there**, within the pod's
  termination grace period (`terminationGracePeriodSeconds`, 30 s by
  default). A longer one is killed with the pod and fails with
  `connector shut down while the command was running; retry it`.
- **A stream the old pod serves** (`logs -f`, `exec -it`, `port-forward`) ends
  when it stops.
- **Run one connector replica per cluster** (`replicaCount: 1`, the chart
  default). A replaced connector that is never stopped exits after 10 minutes
  with `replaced by a newer connector and never stopped: exiting`; Kubernetes
  restarts it and it takes the cluster over, so two replicas for one cluster
  swap it about every 10 minutes.

## User-Token Rotation

```bash
kb admin users token rotate deploy-bot@example.com --grace 1h
# New token for deploy-bot@example.com.
#
#   kbu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
#
# Store it now: it cannot be retrieved again. An AI agent or CI job signs in with:
#   KBRIDGE_URL=https://kbridge.example.com
#   KBRIDGE_TOKEN=kbu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
#
# The token expires at 2026-12-31 21:20 UTC.
# The old token (kbu__jyn) stops working at 2026-12-01 22:20 UTC.
```

A user token (an AI agent's or a CI job's) always expires, 30 days after it is
issued by default. Rotate it before then and put the new token where the job
reads `KBRIDGE_TOKEN` or `KBRIDGE_TOKEN_FILE`. The old token keeps working for
the grace period, 24 hours by default, so the job does not stop while you
deploy the new one.

- `--grace` takes whole hours from `0h` to `168h`; `0h` ends the old token at
  once. The old token never outlives its own expiry.
- `--expires-in-days` sets the new token's expiry, 1 to 365, 30 by default.
- Rotating again during a grace period ends the older token at once: at most
  two tokens work at a time.
- `kb admin users list` shows each user's sign-in, and during a grace period
  when the old token ends:
  `token (expires 2026-12-31), old token ends 2026-12-01 22:20 UTC`.
  `token_last_used_at` and `retiring_token_ends_at` in
  `GET /api/v1/admin/users`, and the console's Users screen, show whether the
  new one is in use.

Revoke is the emergency stop, for a token that leaked. It ends every token of
the account at once; the account and its roles stay, and a rotate issues a
new token:

```bash
kb admin users token revoke deploy-bot@example.com
# Every token of deploy-bot@example.com is revoked. Issue a new one with 'kb admin users token rotate deploy-bot@example.com'.
```

The AI agent's next command exits 11. Sessions and streams already open
(`kb logs -f`, `kb exec -i`, `kb port-forward`) are not closed; they end on
their own. In the console, the same actions are
**Rotate** and **Revoke** on the user's row in **Users**.

## Rotating the control plane's secrets

The control plane reads `jwt_secret`, `token_pepper` and `admin_password`
once, when it starts. With `auth.existingSecret`, edit that Secret and restart
the control plane yourself: the chart's checksum annotation covers only a
Secret the chart renders, so a change to your own Secret restarts nothing.

```bash
kubectl -n kbridge patch secret kbridge-control-plane-secrets --type merge \
  -p "{\"stringData\":{\"jwt_secret\":\"$(openssl rand -hex 32)\"}}"
kubectl -n kbridge rollout restart deploy/kbridge-control-plane
kubectl -n kbridge rollout status deploy/kbridge-control-plane
```

Without `existingSecret`, pass the new value to `helm upgrade` with your
values ([Helm upgrade](#helm-upgrade)); the upgrade restarts the control
plane. Either way the restart is a short outage, as in
[Certificate renewal](#certificate-renewal).

| Secret | What the rotation ends |
|---|---|
| `jwt_secret` | Every access token. `kb` and the console get a new one with their refresh token, so users do not notice while it is valid. With `token_pepper` empty it also ends every connector token and user token, as below |
| `token_pepper` | Every connector token and every user token, at once. `kb admin connector-tokens list` and `kb admin users list` still show them as not revoked. Issue each cluster a new connector token ([Connector-Token Rotation](#connector-token-rotation)) and `kb admin users token rotate` each token user, then revoke the old connector tokens |
| `admin_password` | Nothing: it only seeds the admin account when that account does not exist. Change the admin's password as [security.md](security.md#1-change-the-admin-password) describes |

## RBAC sync

```bash
kb admin rbac status
# CLUSTER   VERSION   STATE    ERRORS  REPORTED
# prod      426e2298  in sync  0       2026-11-05T20:09:44Z
# staging   1c9b07aa  drift    1       2026-11-05T20:09:41Z
#     binding kbridge-developer-admin: clusterRole admin is outside this cluster's accessCeiling (connector chart value accessCeiling.clusterRoles); ask the cluster owner to raise it
```

Each connector keeps its cluster's RoleBindings for `kbridge:<email>` users in
step with the policy's `clusterAccess` (see
[rbac.md](rbac.md#cluster-bindings-clusteraccess)). It reconciles when it
starts, when a heartbeat (every 30s) brings a new policy version, about 2s
after any `kbridge`-labelled binding changes in the cluster, and every
`sync.interval` (default `60s`, env `KBRIDGE_SYNC_INTERVAL`). A new, disabled
or deleted user, or a policy edit once the control plane has loaded it,
therefore reaches each cluster within 30 s, at the next heartbeat. Until then
the cluster answers that user's commands with `Error from server (Forbidden)`
and exit code 1.

| State | Meaning |
|-------|---------|
| `in sync` | The connector's last report is for the current policy and every binding applied |
| `drift` | The last report is for an older policy version (wait one heartbeat), or some bindings could not be applied; the errors say which |
| `unreported` | The connector has not reported yet, or is older than this feature |

Someone editing a managed binding by hand is not drift for long: the connector
puts it back within a few seconds. Common errors:

- `clusterRole <name> is outside this cluster's accessCeiling`: policy binds a
  ClusterRole the connector chart's `accessCeiling.clusterRoles` does not list.
  The cluster owner adds it with `helm upgrade`, or you change the policy.
- any other `403` on create or update: the binding is in a namespace outside
  `accessCeiling.namespaces`, or is cluster-wide while
  `accessCeiling.clusterWide` is false. Raise that value with `helm upgrade`,
  or change the policy.
- `namespace "<ns>" is reserved for the kbridge connector`: policy names the
  connector's own namespace or a `protectedNamespaces` entry. Remove it from the
  policy; the connector never writes there.
- `exists and is not managed by kbridge`: a binding with the same name was
  made by hand. Delete it and the connector creates its own.
- `name is not a valid kubernetes name`: the role or ClusterRole name cannot
  form a binding name (capitals, `_`, `:`). Rename the role.

The ceiling is the connector chart's `accessCeiling`; see
[security.md](security.md#binding-kbridge-users-in-the-cluster) for the
permissions it renders.

## Uninstall

Remove the connectors first, then the control plane.

1. **Back up** ([Backup](#backup)).
2. **In each target cluster, remove the connector and the bindings it made.**
   Helm does not remove those bindings, and a cluster-admin binding left for a
   `kbridge:` user is usable by anything that may impersonate that name.
   Where the control plane runs in the same namespace, as in the quick start,
   skip the last line: deleting the namespace takes the control plane with it.

   ```bash
   helm uninstall kbridge-connector -n kbridge
   kubectl delete clusterrolebindings -l app.kubernetes.io/managed-by=kbridge
   kubectl delete rolebindings -A -l app.kubernetes.io/managed-by=kbridge
   kubectl -n kbridge delete secret kbridge-connector-secrets --ignore-not-found
   kubectl delete namespace kbridge
   ```

3. **Remove the control plane.** To reinstall later with the same data, run
   only the first line:

   ```bash
   helm uninstall kbridge-control-plane -n kbridge
   ```

   To remove kbridge for good, delete the data, then everything around it:

   ```bash
   kubectl -n kbridge delete pvc kbridge-control-plane-data
   kubectl -n kbridge delete secret kbridge-control-plane-secrets kbridge-control-plane-tls --ignore-not-found
   kubectl -n kbridge delete certificate kbridge-control-plane-tls --ignore-not-found
   kubectl delete namespace kbridge
   ```

4. **Remove what you created beside the charts**: a LoadBalancer Service, an
   ingress-nginx `tcp-services` entry for port 9090 (production install), DNS
   records, and the `kb` config on each machine (`kb logout`, then
   `rm ~/.kbridge/config.yaml`).

### What `helm uninstall` keeps

- **The control plane's PVC**, `kbridge-control-plane-data`, which holds every
  user, token and audit row: the chart marks it
  `helm.sh/resource-policy: keep`. Deleting the PVC, or the namespace it is in,
  deletes the data.
- **In each target cluster**: every binding the connector made (labelled
  `app.kubernetes.io/managed-by=kbridge`, named `kbridge-<role>-<clusterRole>`:
  ClusterRoleBindings such as `kbridge-admin-cluster-admin` and
  `kbridge-viewer-view`, and RoleBindings in each namespace a role binds), the
  Secret `kbridge-connector-secrets` and the `kbridge` namespace you created.
- **On the control plane's cluster**: `kbridge-control-plane-secrets`,
  `kbridge-control-plane-tls` and its cert-manager Certificate, and the
  namespace.

### Reinstalling on the kept data

A reinstall with the same release name in the same namespace uses the PVC
again: users, their passwords and the audit log come back.

- **Give it the same `auth.jwtSecret`** (and `auth.tokenPepper`, if set), or
  keep them in an `auth.existingSecret`: the chart's own Secret does not stay.
  With a new one every connector token and user token stops working, and the
  connectors go into `CrashLoopBackOff` with `invalid connector token`.
- **`auth.adminPassword` is ignored** on a reinstall; the admin keeps the
  password it had.

## Known Limitations

High availability, throughput, metrics, mutual TLS and the port-forward idle
timeout are in [security.md](security.md#scale-and-operations), with the other
[known limits](security.md#known-limits).

## Next

- [Onboard a user](admin.md#onboard-a-user): accounts, roles and first passwords.
- [CLI reference](cli.md): what users run.
- [README](../README.md): back to the start.
