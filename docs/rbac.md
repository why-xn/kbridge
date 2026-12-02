# RBAC Policy Reference

kbridge authorization is **declarative**: a single YAML policy file defines roles
and who they apply to. The file is pointed to by `rbac.policy_file` in
`control-plane.yaml`. A change to the mounted file, or a `SIGHUP`, reloads it in
place within 10 s of reaching the disk; a change through Helm restarts the
control plane, and `kb` fails for about a minute while the old pod stops and
the connector reconnects — see
[Reloading](#reloading) below. When `rbac.policy_file` is empty, enforcement is
disabled and every authenticated user is allowed.

Authentication (who you are) is separate from authorization (what you can do):
identity comes from the JWT; permissions come from this file.

## Structure

```yaml
default: viewer          # optional: role for any user with no matching binding
                         # (a bound user holds only their binding's roles)

roles:
  - name: <role-name>
    rules:
      - clusters:   ["<pattern>", ...]
        namespaces: ["<pattern>", ...]
        resources:  ["<pattern>", ...]
        verbs:      ["<verb>", ...]   # or ["*"]
    clusterAccess:                    # optional: what the connector binds in the cluster
      - clusters:    ["<pattern>", ...]
        clusterRole: <ClusterRole name>
        namespaces:  ["<namespace>", ...]   # or clusterWide: true, not both

bindings:
  - subject: <email-or-pattern>   # matched against the JWT email
    roles: ["<role-name>", ...]
```

A request is **allowed if any rule of any of the user's roles matches**. A rule
matches when the request's cluster, namespace, and resource each match at least
one pattern in the corresponding list, and the verb is in `verbs` (or `verbs`
contains `*`).

### Patterns

`*` is a wildcard matching any sequence of characters. Examples:
`*` (anything), `dev-*` (matches `dev-cluster`), `*-prod`, `app-*-svc`.
Subjects support the same wildcards, e.g. `*@dev.corp.com`.

Resources match the word typed in the command, with no short names or
singulars: `resources: ["pods"]` admits `kb get pods` but not `kb get pod` or
`kb get po`. List each form your users type, or use `*`.

### How a kubectl command maps to a request

| Part | Derived from |
|------|--------------|
| cluster | the target cluster (`kb clusters use`) |
| verb | the first kubectl arg (`get`, `delete`, `apply`, …) |
| resource | the resource type; `pods` for `logs`/`exec`/`cp`/etc.; `foo/name` → `foo`; empty for commands that take a manifest (`apply -f`, `create -f`, `delete -f`, `replace -f`), which only a rule with `resources: ["*"]` admits |
| namespace | `-n`/`--namespace`; `*` for `-A`/`--all-namespaces`; else `default` |

The refusal for a manifest command names only the verb and namespace, for
example `permission denied: apply in namespace "default" on cluster "dev" is
not allowed for dev@corp.com; ask a kbridge admin to extend your role`. It
does not say that only `resources: ["*"]` admits it.

A flag that takes a value must be written `--flag=value` when it comes before
the resource, or be placed after it: kbridge reads an unknown `--flag value`
before the resource as taking a value, so `kb get --sort-by pods secrets` is
checked as `secrets`, and `kb get --no-headers pods` has no resource and is
refused by a role that lists resources.

Only the flags before `--` count, as for kubectl: in
`kb exec web -n team-a -- grep -n x /f` the namespace is `team-a`, and in
`kb get pods -- -n team-a` it is `default`. A `--` that the flag just before
it could take as its value is refused (`flag --sort-by must be written as
--sort-by=<value> before --`); write that flag with `=` or move it.

## Example

```yaml
default: viewer

roles:
  - name: admin
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["*"]
    clusterAccess:
      - clusters: ["*"]
        clusterRole: cluster-admin
        clusterWide: true

  - name: developer
    rules:
      - clusters: ["dev-*", "staging"]
        namespaces: ["*"]
        resources: ["pods", "deployments", "services", "configmaps"]
        verbs: ["get", "list", "watch", "describe", "logs", "exec"]
    clusterAccess:
      - clusters: ["dev-*", "staging"]
        clusterRole: view
        clusterWide: true

  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get", "list", "watch", "describe", "logs"]
    clusterAccess:
      - clusters: ["*"]
        clusterRole: view
        clusterWide: true

bindings:
  - subject: admin@corp.com
    roles: ["admin"]
  - subject: "*@dev.corp.com"
    roles: ["developer"]
```

With this policy: `admin@corp.com` can do anything; anyone at `dev.corp.com`
gets developer access on dev/staging; everyone else falls back to read-only
`viewer`. Every user with no binding holds `default`; a bound user holds only
their roles, so the `dev.corp.com` users above cannot read prod. List the
default role in a binding (`roles: ["viewer", "developer"]`) if its users
should keep it. Without `clusterAccess` the cluster refuses the user even
where `rules` allow, so every role needs one: `view` above lets developers
read; for `exec` they also need a role such as `edit` bound in the namespaces
they work in (see [Cluster bindings](#cluster-bindings-clusteraccess)). The chart's default policy and `configs/rbac.yaml` give `admin` a
cluster-wide `cluster-admin` binding and `viewer` a cluster-wide `view` binding,
so a fresh install works without edits. Keep a binding for your seeded admin
(`auth.admin_email`, `admin@kbridge.local` by default) when you replace that
policy: an admin with no binding falls back to `default` like anyone else, so
here it holds read-only `viewer`, keeps `kb admin`, and loses write access.

## Cluster bindings (`clusterAccess`)

`rules` decide what kbridge lets a user ask for. The cluster then checks the
same request again as the user `kbridge:<email>` (see
[security.md](security.md#two-layer-authorization)), so that user also needs
Kubernetes RBAC. `clusterAccess` says what that RBAC is, and each cluster's
connector creates and maintains it.

```yaml
roles:
  - name: developer
    rules:
      - clusters: ["*"]
        namespaces: ["team-a"]
        resources: ["*"]
        verbs: ["*"]
    clusterAccess:
      - clusters: ["dev-*"]
        clusterRole: edit
        namespaces: ["team-a"]
  - name: viewer
    rules: [...]
    clusterAccess:
      - clusters: ["*"]
        clusterRole: view
        clusterWide: true
```

| Field | Meaning |
|-------|---------|
| `clusters` | Patterns (with `*`) for the clusters this entry applies to |
| `clusterRole` | An existing ClusterRole to bind, such as `view` or `edit`. Required |
| `namespaces` | Literal namespace names (no patterns). One RoleBinding per namespace. Each must already exist in the target cluster; the connector does not create it |
| `clusterWide` | `true` for one ClusterRoleBinding instead. Exactly one of `namespaces` or `clusterWide` must be set; the policy fails to load otherwise |

What the connector creates:

- **Name:** `kbridge-<role>-<clusterRole>`, e.g. `kbridge-developer-edit` as a
  RoleBinding in `team-a` and `kbridge-viewer-view` as a ClusterRoleBinding.
  The name must be a valid Kubernetes name, so a role name with capitals or
  underscores, or a ClusterRole such as `system:...`, is refused by the connector
  (`name is not a valid kubernetes name`).
- **Subjects:** the users `kbridge:<email>` of every active kbridge user who
  holds the role, through a binding or, when no binding matches them,
  `default`. Patterns in `bindings` match
  users that exist in kbridge; creating, disabling or deleting a user changes
  the binding. Unbound users, who hold the role through `default`, get its
  `clusterAccess` too, so keep the default role's `clusterAccess` narrow.
- **Label:** `app.kubernetes.io/managed-by=kbridge`. The connector deletes labelled
  `kbridge-` bindings that policy no longer asks for, and never touches a
  binding without the label (an unlabelled one with the same name is reported
  as `exists and is not managed by kbridge`).

What the connector refuses, reported per binding in `kb admin rbac status`:

- a namespace that does not exist in the cluster, reported as
  `binding kbridge-developer-edit: reading namespace "team-a": ... 404 namespaces "team-a" not found`
  for a ClusterRole other than `view`, and as
  `... /namespaces/team-b/rolebindings: 404 namespaces "team-b" not found` for
  `view`. Create it (`kubectl create namespace <ns>`, labelled as below for
  anything but `view`) and the connector binds on its next sync;
- any namespace it protects: its own (release) namespace and the chart's
  `protectedNamespaces` (`namespace "<ns>" is reserved for the kbridge connector`);
- a name without the `kbridge-` prefix, or a subject that is not a `kbridge:`
  user;
- anything above the chart's `accessCeiling`: Kubernetes answers `403` for a
  ClusterRole, namespace or cluster-wide binding the connector's ServiceAccount
  may not grant. A ClusterRole outside `accessCeiling.clusterRoles` is
  reported as `binding <name>: clusterRole <clusterRole> is outside this
  cluster's accessCeiling (connector chart value accessCeiling.clusterRoles); ask
  the cluster owner to raise it`. See [operations.md](operations.md#rbac-sync);
- any ClusterRole other than `view` in a namespace that does not enforce Pod
  Security `baseline` or `restricted`. A role that can create pods could mount
  the node's disk with a `hostPath` pod and read the connector's token there. The
  connector reads the namespace's `pod-security.kubernetes.io/enforce` label before
  it writes the binding; `privileged`, no label, or a level set only on `warn`
  or `audit` is refused with
  `namespace "<ns>" must enforce pod-security baseline or restricted before <clusterRole> can be granted there`.
  Label the namespace and the connector binds on its next sync (within the chart's
  `sync.interval`, 60s by default):

  ```bash
  kubectl label ns <ns> pod-security.kubernetes.io/enforce=baseline
  ```

  If a namespace stops enforcing, the connector deletes the binding it made there
  on its next sync and reports the same refusal. A namespace the connector may not
  read (403) or that is gone (404) also loses the binding, reported as the read
  error (`reading namespace "<ns>": ...`). Any other read failure, such as an
  API server outage, leaves the binding as it is and reports the error.

  `view` is exempt: it cannot create pods. Cluster-wide bindings are not
  checked; see [security.md](security.md#known-limits).

A ClusterRoleBinding covers every namespace, including the protected ones. The
connector's proxy refuses every request whose path names a protected namespace,
and the cluster-wide Secret list, but a cluster-wide list of other kinds still
includes their objects: `kb get pods -A` lists the pods in protected
namespaces too.

## Reloading

A change to the file is reloaded within 10 s of reaching the disk, with no
restart:

- **File watch and poll** — the control plane reloads on a filesystem event for
  the policy file, and also re-reads the file every 10 s and reloads when its
  content changed. The poll covers what events miss: Kubernetes ConfigMap
  mounts (updated by a symlink swap) and filesystems such as 9p/NFS or WSL
  `/mnt/*` that do not deliver inotify events. Kubernetes takes up to a minute
  to copy an edited ConfigMap into the pod; the reload follows once it lands.
- **Helm** — the control-plane chart renders `rbac.policy` into a ConfigMap,
  and a `helm upgrade` that changes `rbac.policy` restarts the control plane
  (`Recreate`), so the new policy applies once the new pod is ready; `kb`
  fails for about a minute in between (the old pod's shutdown grace, then the
  connector reconnecting). Keep the other values when you upgrade, because a plain
  `helm upgrade` resets everything passed with `--set` at install, secrets
  included:

  ```bash
  helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
    -n kbridge --version 0.4.0-alpha.1 --reuse-values --set-file rbac.policy=policy.yaml
  ```

  or pass `--reuse-values -f` with your values file, as in
  [Onboard a user](admin.md#onboard-a-user).
- **SIGHUP** — sending `SIGHUP` to the control plane process reloads the policy
  at once from the file as it is on disk (it does not hurry a ConfigMap edit).
Use the PID of the control plane you mean; `pidof kbridge-control-plane`
lists every control plane on the host:

  ```bash
  kill -HUP <pid>                                                          # host process
  kubectl -n kbridge exec deploy/kbridge-control-plane -- kill -HUP 1      # in a pod
  ```

A reload that fails to parse or validate is logged and the previous policy
stays active, so a bad edit never takes down enforcement. That holds for the
file paths above. Through Helm the control plane is restarted, so a bad
`rbac.policy` keeps the new pod from starting: `helm upgrade` reports
`deployed`, the pod logs `loading rbac policy: …` and crash-loops until the
value is fixed and upgraded again. A direct edit of the rendered ConfigMap
reloads the same way as a file, and the next `helm upgrade` overwrites it.

## Operational notes

- Denied commands return `403` and are recorded in the audit log with status
  `denied` — useful for spotting over-broad expectations.
- Validation runs at load time: a binding or `default` that names an undefined
  role is rejected.
- `default` applies only to users no binding matches; a bound user does not
  inherit it. Keep it least-privilege (or omit it to deny unbound users
  entirely).
- A policy change reaches each cluster within one connector heartbeat (30s) plus a
  reconcile; `kb admin rbac status` shows when it has.
