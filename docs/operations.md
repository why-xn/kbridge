# Operations Guide

Day-2 operations for kbridge: backup, upgrades, token rotation, troubleshooting,
and known limitations.

---

## Backup & Restore (SQLite)

The control plane stores all state in a single SQLite file at `/data/kbridge.db`
(the path set by `persistence.dbPath` in the Helm chart, defaulting to
`/data/kbridge.db`).

The image has no `sqlite3`, and a copy of a live WAL-mode database is not
consistent, so backup and restore stop the control plane for a moment and work
through a helper pod that mounts its PVC. The commands assume the release
`kbridge-control-plane` in namespace `kbridge`.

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

---

## Upgrades

### Helm upgrade

Back up first (see above). `--reuse-values` keeps what was set with `--set`;
the [production install](production-install.md) also keeps a values file,
which every upgrade passes again:

```bash
# Production install:
helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
  -n kbridge --version 0.3.1-alpha.1 \
  --reuse-values -f values-control-plane.yaml

# Quick start (installed with --set only):
helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
  -n kbridge --version 0.3.1-alpha.1 \
  --reuse-values
```

The chart's `--version` and its default `image.tag` move together, so pin the
chart version rather than overriding the image tag. From a clone, use
`./charts/control-plane` in place of the `oci://…` reference.

- Schema migrations run automatically on startup via `createSchema` in
  `internal/controlplane/migrations.go`. New tables and columns are added; no manual
  SQL required.
- **Back up before every upgrade.** Schema changes are additive but irreversible
  without a restore.
- **No rolling upgrade with SQLite.** SQLite allows only one writer; running two
  control plane replicas simultaneously will corrupt the database. The chart uses
  the `Recreate` strategy, so the old pod stops before the new one starts.
  Expect a brief downtime (seconds) during pod replacement.

---

## Certificate renewal

The control plane reads its TLS certificate only when it starts. When
cert-manager renews the Secret, restart the control plane before the old
certificate expires, or users and connectors get `x509: certificate has expired`:

```bash
kubectl -n kbridge get certificate kbridge-control-plane-tls -o jsonpath='{.status.renewalTime}'
kubectl -n kbridge rollout restart deploy/kbridge-control-plane
```

`renewalTime` is when cert-manager replaces the Secret: restart after that
time and before the old certificate's `notAfter`
(`-o jsonpath='{.status.notAfter}'`).

## Connector-Token Rotation

Hot rotation (no reconnect) is not implemented; each rotation rolls the connector
pod. That costs no outage: the new pod serves the cluster as soon as it
registers, and the old one, once replaced, stands by until Kubernetes stops it
(it does not exit or register again while the new connector is connected, so it
does not take the cluster back). If the new connector dies or disconnects first, the
standing-by connector registers again within 30 s and serves the cluster. A
command running on the old pod finishes there, within the pod's termination
grace period (`terminationGracePeriodSeconds`, 30 s by default); a longer one
is killed with the pod and fails with `connector shut down while the command was
running; retry it`. A stream the old pod serves (`logs -f`, `exec -it`,
`port-forward`) ends when it stops. A replaced connector that is never stopped
exits after 10 minutes with `replaced by a newer connector and never stopped:
exiting`; Kubernetes restarts it and it takes the cluster over, so two
replicas for one cluster swap it about every 10 minutes. Run one connector replica
per cluster (`replicaCount: 1`, the chart default). Issue the new token first:

```bash
kb admin connector-tokens create --cluster <cluster-name>
# Note the kbc_... value: it is shown only once.
```

Then give it to the connector, the same way the connector was installed.

Inline token (`controlPlane.token`): the upgrade changes the config Secret,
which restarts the connector.

```bash
helm upgrade kbridge-connector oci://ghcr.io/why-xn/charts/kbridge-connector \
  -n kbridge --version 0.3.1-alpha.1 \
  --reuse-values --set controlPlane.token=<new-token>
```

Existing Secret (`controlPlane.existingSecret`, `kbridge-connector-secrets` in the
[production guide](production-install.md)): update it, then restart the connector.

```bash
kubectl -n kbridge create secret generic kbridge-connector-secrets \
  --from-literal=token=<new-token> \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n kbridge rollout restart deploy/kbridge-connector
```

Then check the connector reconnected and revoke the old token:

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
token user.

## User-Token Rotation

A user token (an AI agent's or a CI job's) always expires, 30 days after it is
issued by default. Rotate it before then; the old token keeps working for the
grace period, so the job never stops:

```bash
kb admin users token rotate deploy-bot@example.com --grace 24h
# Note the kbu_... value: it is shown only once.
```

Put the new token where the job reads `KBRIDGE_TOKEN` or `KBRIDGE_TOKEN_FILE`.
`kb admin users list` shows when the old token ends; `token_last_used_at` and
`retiring_token_ends_at` in `GET /api/v1/admin/users`, and the console's Users
screen, show whether the new one is in use. If a token leaks, revoke instead:
`kb admin users token revoke <email>` ends every token of the account at once.
See [agents.md](agents.md#rotate-and-revoke).

---

## RBAC sync

Each connector keeps its cluster's RoleBindings for `kbridge:<email>` users in
step with the policy's `clusterAccess` (see
[rbac.md](rbac.md#cluster-bindings-clusteraccess)). It reconciles when it
starts, when a heartbeat (every 30s) brings a new policy version, about 2s
after any `kbridge`-labelled binding changes in the cluster, and every
`sync.interval` (default `60s`, env `KBRIDGE_SYNC_INTERVAL`). A policy edit or
a new, disabled or deleted user therefore reaches each cluster within about
30s.

```bash
kb admin rbac status
# CLUSTER   VERSION   STATE    ERRORS  REPORTED
# prod      426e2298  in sync  0       2026-11-05T20:09:44Z
# staging   1c9b07aa  drift    1       2026-11-05T20:09:41Z
#     binding kbridge-developer-admin: clusterRole admin is outside this cluster's accessCeiling (connector chart value accessCeiling.clusterRoles); ask the cluster owner to raise it
```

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

---

## Troubleshooting Runbook

| Symptom | Check | Resolution |
|---------|-------|------------|
| **Connector won't connect** | gRPC port 9090 reachable from connector pod? | `kubectl -n kbridge exec deploy/kbridge-connector -- nc -zv <control-plane-host> 9090` |
| | TLS CA mismatch? | Verify connector `control_plane.tls.ca_file` matches the cert served by the control plane |
| | Token invalid or revoked? | `kb admin connector-tokens list` — the connector's token `PREFIX` must be listed with `REVOKED` `false`; a token created with `--expires-in-days` also has an `expires_at` (`GET /api/v1/admin/connector-tokens`) that must be in the future. Issue a new one if not |
| | `kb clusters list` shows "disconnected"? | Check connector logs: `kubectl -n kbridge logs deploy/kbridge-connector -f` |
| **401 from `kb`** (exit code 11) | Access token expired? | `kb` auto-refreshes; if the refresh token is also expired, run `kb login` |
| | `KBRIDGE_TOKEN` set? | The user token is wrong, expired or revoked: `kb admin users list` shows its state; rotate to issue a new one. A connector token there is refused with `this is a connector token` |
| | `not signed in to <url>: the stored session is for another control plane`? | `KBRIDGE_URL` names another control plane than `kb login` did; unset it, or run `kb login` against it |
| | `jwt_secret` rotated on the control plane? | Password users are refreshed silently while their refresh token is valid. Connectors and token users are what break: with `auth.token_pepper` empty, connector tokens and user tokens are keyed by `jwt_secret`, so every connector is rejected with `invalid connector token` and crash-loops, and every `KBRIDGE_TOKEN` gets exit 11. Set a dedicated `token_pepper` before rotating, or afterwards re-issue every connector token and `kb admin users token rotate` each token user |
| **TLS errors** | Certificate mismatch? | Verify the SAN on the cert covers the hostname the connector/CLI uses; regenerate with `make certs` for dev. `certificate has expired` while the Secret is fresh: restart the control plane ([Certificate renewal](#certificate-renewal)) |
| | Self-signed or private-CA cert rejected by CLI? | Add the CA to the system trust store, or on Linux run `kb` with `SSL_CERT_FILE=/path/to/ca.crt`. `insecure_skip_verify: true` in `~/.kbridge/config.yaml` is for a development control plane only |
| **`kb` says `cluster "<name>": connector is disconnected`** (`503` on the API) | Connector pod down? | `kubectl -n kbridge get pod -l app.kubernetes.io/name=kbridge-connector` |
| | Connector disconnected? | `kubectl -n kbridge logs deploy/kbridge-connector --tail=50`; check for reconnect loop |
| | Connector heartbeat stale? | Exec probe reads `/tmp/kbridge-connector-healthy`; check `kubectl -n kbridge describe pod <connector-pod>` events |
| **A new user gets `Error from server (Forbidden)`** | Created, or bound, less than a minute ago? | The connector binds users on its next sync (`sync.interval`, 60 s by default); wait for `in sync` in `kb admin rbac status` |
| **429 Too Many Requests** | Concurrent session limit hit? | Default `streams.max_concurrent=50`; increase in `control-plane.yaml` or reduce concurrent users |

---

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
# {"status":"healthy","version":"v0.3.1-alpha.1"}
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

The connector runs one-shot commands (`get`, `apply`, `exec` without `-it`, ...)
one at a time, so a long one delays the others on the same cluster, for every
user, until it ends. Interactive exec, `logs -f`, `get -w` and `port-forward`
run on the connector's stream and are not delayed.

View connector logs:

```bash
kubectl -n kbridge logs deploy/kbridge-connector -f
```

---

## Known Limitations

| Area | Limitation |
|------|------------|
| **High availability** | SQLite is single-replica only — no HA or multi-writer support. Running more than one control plane replica will corrupt the database. PostgreSQL is not yet supported (SQLite only). |
| **Throughput** | `SetMaxOpenConns(1)` serializes all database access. Under heavy concurrent load, commands queue behind DB writes. This is a deliberate trade-off for SQLite correctness; a future PostgreSQL driver would remove it. |
| **Observability** | No Prometheus metrics endpoint. Operational visibility is limited to structured stdout logs and the audit log. |
| **Mutual TLS** | Only server-authenticated TLS is supported (control plane presents a certificate; clients verify it). Client certificates (mTLS) are not yet implemented. |
| **Port-forward idle timeout** | `kb port-forward` sessions have no idle timeout. A session with no traffic will hold the tunnel open indefinitely until Ctrl-C or pod restart. A proxy in front of the control plane may still close it; see [production install](production-install.md#why-not-an-http-ingress). |

## Next

- [Onboard a user](admin.md#onboard-a-user): accounts, roles and first passwords.
- [CLI reference](cli.md): what users run.
- [README](../README.md): back to the start.
