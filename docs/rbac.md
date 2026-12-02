# RBAC Policy Reference

kbridge authorization is **declarative**: a single YAML policy file defines roles
and who they apply to. The file is pointed to by `rbac.policy_file` in
`control-plane.yaml`. A change to the file reloads without a restart; a change
through Helm restarts the control plane (see [Reloading](#reloading)). When
`rbac.policy_file` is empty, enforcement is disabled and every authenticated
user is allowed.

Authentication (who you are) is separate from authorization (what you can do):
identity comes from the JWT; permissions come from this file.

- [A role has two halves](#a-role-has-two-halves): `rules` and `clusterAccess`
- [Structure](#structure): the file format, patterns, and how a command maps
  to a request
- [Refused for everyone](#refused-for-everyone): what no role unblocks
- [Example](#example): a working policy and how to apply it
- [Cluster bindings](#cluster-bindings-clusteraccess): what the connector
  creates and refuses
- [Reloading](#reloading): how a change takes effect

## A role has two halves

A role says what kbridge allows and what the cluster allows:

- **`rules`**: the commands kbridge lets the role's users send, checked on the
  control plane.
- **`clusterAccess`**: the Kubernetes RBAC the connector binds to the same users,
  `kbridge:<email>`, checked by the API server.

A command runs only when both say yes. Take `dev@example.com` with the
[example](#example) policy below:

```text
kb get secrets -n default
  1. control plane: does a rule of dev's roles allow get secrets in default?
       no  -> Error: permission denied: ... ask a kbridge admin to extend your role
       yes (viewer allows get on any resource)
  2. API server, as kbridge:dev@example.com: does a binding allow it?
       no  -> Error from server (Forbidden): secrets is forbidden: User "kbridge:dev@example.com" cannot list resource "secrets" ...
       yes -> the output comes back
  Either way, kb admin audit records the attempt.
```

Here step 1 passes and step 2 refuses: `viewer`'s rules allow `get` on any
resource, but its `clusterAccess` binds the ClusterRole `view`, which does not
include Secrets. In `team-a`, where `developer` binds `edit`, the same command
works. A role without `clusterAccess` is refused at step 2 for everything.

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
  - subject: <email-or-pattern>   # matched against the account's email, ignoring case
    roles: ["<role-name>", ...]
```

A command makes one request for each resource it names and for each object
of a manifest it sends (see
[below](#how-a-kubectl-command-maps-to-a-request)), and runs only if **every
request is allowed by some rule of the user's roles**. A rule matches a
request when the request's cluster, namespace, and resource each match at
least one pattern in the corresponding list, and the verb is in `verbs` (or
`verbs` contains `*`).

Which roles a user holds:

- **A bound user holds only the roles of the bindings that match them.** They
  do not also get `default`, so list it in the binding to keep it (the
  [example](#example) gives `dev@example.com` both `viewer` and `developer`).
- **A user no binding matches holds `default`.** Keep it least-privilege, or
  omit it to deny unbound users entirely.
- **A binding or `default` that names an undefined role** is rejected when the
  policy loads.

### Patterns

`*` is a wildcard matching any sequence of characters. Examples:
`*` (anything), `dev-*` (matches `dev-cluster`), `*-prod`, `app-*-svc`.
Subjects support the same wildcards, e.g. `*@dev.corp.com`.

Resources are matched by kubectl's own names, so `resources: ["pods"]`, `["po"]`
and `["pod"]` are the same rule; see [Resource names](#resource-names).

### How a kubectl command maps to a request

kbridge reads the command the way kubectl v1.31, the connector's kubectl,
will run it, with kubectl's own list of commands and of each command's flags
([Flags](#flags)):

| Part | Derived from |
|------|--------------|
| cluster | `--cluster`, else `KBRIDGE_CLUSTER`, else the cluster `kb clusters use` picked |
| verb | the first word of the kubectl command (`get`, `delete`, `rollout`, …). Flags written before it count too: `kb -n team-a get pods` is checked in `team-a` |
| resources | every resource the command names, every one it makes kubectl create or read, and the kind of each object of its manifest; see the next sections |
| namespace | the last `-n`/`--namespace` before a real `--`; `*` for `-A`/`--all-namespaces`; else `default`. A manifest's objects are each checked in their own namespace ([Manifests](#manifests--f)) |

The denial names the first request that is not allowed, by the resource's
plural:

```text
Error: permission denied: get secrets in namespace "team-a" on cluster "prod-us-east" is not allowed for dev@example.com; ask a kbridge admin to extend your role
```

A request with no resource (`cluster-info`, `auth reconcile` without a
manifest, a `rollout` or `set` subcommand kbridge does not map) is admitted
only by `resources: ["*"]`, and its denial names only the verb and namespace:
`permission denied: cluster-info in namespace "default" …`.

`version`, `api-resources`, `api-versions`, `explain`, `auth can-i` and
`auth whoami` name no object and show nothing a role protects: the cluster's
version and API, and what the cluster lets the caller do. Any role with a rule
on the cluster admits them, in any namespace, whatever its verbs and
resources. A user with no rule on the cluster is denied with
`permission denied: version needs a role on cluster "prod-us-east", and dev@example.com has no access to cluster "prod-us-east"; ask a kbridge admin for one`.

#### Resource names

A built-in resource is one resource under each of kubectl's names for it: the
plural, the singular, the short name and the kind. `resources: ["deployments"]`,
`["deploy"]` and `["Deployment"]` are the same rule, and each admits
`kb get deploy`, `kb get deployment` and `kb get deployments/web`. A `*`
pattern is matched against the plural: `deploy*` matches deployments, and
`sv*` does not match `svc`. Any other word, such as a custom resource
(`widgets`), a dotted name (`deployments.apps`) or `all`, matches only as
written; when the plain name of a denied dotted name is allowed, the denial
ends `(a rule matches a resource name as written: try "deployments")`.
`kb whoami`, the console and the policy file show the rules as written.

Every resource a command names is checked, and every one must be allowed:

| Command | Checked |
|---|---|
| `kb get pods,svc` | pods and services |
| `kb get pod/a secret/b` | pods and secrets |
| `kb get pod/a -- secret/b` | pods and secrets: after `--` kubectl reads the words as resources, for every verb but `exec`, `attach`, `run` and `debug`, whose words after `--` are the container's command |
| `kb set env deploy/web --from=secret/db`, `kb create job j --from=cronjob/c` | the `--from` object too |

#### Verbs that act on other objects

| Command | Checked as |
|---|---|
| `logs`, `exec`, `attach`, `port-forward` | pods, whatever the argument names |
| `rollout status\|restart\|undo\|history\|pause\|resume TYPE/NAME` | TYPE |
| `set image\|env\|resources\|selector\|serviceaccount\|subject TYPE/NAME` | TYPE; `set env --resolve` also secrets and configmaps |
| `top pod`, `top node` | pods, nodes |
| `certificate approve\|deny` | certificatesigningrequests |
| `cordon`, `uncordon` | nodes |
| `drain` | nodes and pods, in all namespaces (`*`) |
| `debug NAME`, `debug TYPE/NAME` | pods; with `TYPE/NAME` also TYPE |
| `run` | pods; with `--expose` also services |
| `expose TYPE NAME` | TYPE and services |
| `autoscale TYPE NAME` | TYPE and horizontalpodautoscalers |
| `auth can-i …`, `auth whoami` | admitted by any role on the cluster (see above) |
| `auth reconcile -f FILE` | each object of the manifest, as the verb `apply` ([Manifests](#manifests--f)): it writes them, so the `auth` verb does not admit it; without a manifest, `apply` with no resource |
| `cluster-info` | no resource; `cluster-info dump` in all namespaces, so only a role with `resources: ["*"]` and `namespaces: ["*"]` may run it (`admin` in the default policy) |
| any command with `-f` | each object of the manifest as its own kind, in its own namespace ([Manifests](#manifests--f)), and any resource the command line names too (`expose -f svc.yaml` also needs services) |
| `rollout` or `set` with another subcommand | no resource |

#### Flags

kbridge reads flags with kubectl v1.31's own tables: the global options and
each command's own flags, under every spelling kubectl takes (`-n x`, `-nx`,
`-n=x`, `--namespace=x`, clusters such as `-it`). So a flag works in any
position kubectl takes it, before or after the verb or the resource, written
`--flag value` or `--flag=value`.

- **A flag kubectl v1.31 does not have for that command is refused**, for
  everyone (exit 13), wherever it is written:
  `unknown flag --frob for kubectl get: kbridge passes on only the flags kubectl v1.31 has; its flags are listed at https://kubernetes.io/docs/reference/kubectl/generated/kubectl_get/`.
  So is a value flag with no value after it (`flag -n needs a value`).
- **A value flag takes the next word, whatever it is**, as in kubectl:
  `kb create rolebinding x --clusterrole=view --field-manager -n team-a` gives
  `--field-manager` the value `-n` and is checked in `default`, the namespace
  kubectl would use, not in `team-a`.
- **After a real `--` nothing is a flag**, as in kubectl. Put `-n` before
  `--`: `kb get pod/x -- secret/y -n team-a` is checked, and run, in
  `default`. A `--` that the flag just before it would take as its value is
  refused (`flag --sort-by must be written as --sort-by=<value> before --`),
  and so is a `--` before the command
  (`the command must come before "--": kubectl reads no command after it`).

#### Manifests (`-f`)

`kb` reads `-f` files, directories and URLs on your machine and sends their
content as `-f -` (only where kubectl reads `-f` as `--filename`, and never
the words after `--`; see [cli.md](cli.md#running-commands)). When a command
reads `-f -`, whatever its verb, kbridge parses the manifest and checks every
object in it: the objects in a `List` and in any object with `items` count
one by one. Each object is one request: the command's verb, the object's kind
as a resource, and its namespace, or the command's namespace when it names
none. So a role on deployments can `kb apply -f deploy.yaml`, and
`kb delete -f app.yaml` needs `delete` on every kind in the file.

- **A built-in kind** is the built-in resource, under any of its names:
  `kind: Deployment` is checked as deployments.
- **Any other kind** matches a rule that lists its lower-cased kind or that
  word's plural, alone or with the `apiVersion`'s group: `kind: Widget` of
  `example.com/v1` is admitted by `widgets`, `widget`, `widgets.example.com`
  or a pattern such as `widget*`, and not by `widgets.other.io`.
- **A cluster-scoped built-in kind** (Namespace, ClusterRole, Node, …) is
  checked in the command's namespace, as `kb get nodes` is, whatever
  `metadata.namespace` it claims: kubectl ignores it.
- **An object with no `kind`** is admitted only by `resources: ["*"]`.

kbridge sends all of a manifest or none of it. When the role does not cover
some objects, nothing is sent, and one denial (exit 12) lists each of them:

```text
Error: permission denied: the manifest has objects the role of deploy-bot@example.com does not cover on cluster "prod-us-east": apply secrets in namespace "team-a", apply roles in namespace "team-a"; nothing was applied: remove these objects from the manifest, or ask a kbridge admin to extend your role
```

For `delete -f` the tail reads `nothing was deleted: …`; for a read such as
`get -f` or `diff -f` it is only `remove these objects from the manifest, or
ask a kbridge admin to extend your role`.

A resource the command line itself names keeps its own check, and is
reported first. `kb edit` needs `get` and `apply` on the object's kind.

kubectl then receives kbridge's own copy of exactly the objects that were
checked, one YAML document each. Comments are not forwarded. A manifest
kbridge cannot read one way only is refused for everyone (exit 13), with the
file and line to fix
(`the manifest in dup.yaml, line 5: the key "name" twice in one mapping; YAML forbids duplicate keys, remove one`):

- content that does not parse to the end, such as JSON documents run together
  without `---`, a document that is not an object, or UTF-16 text;
- a duplicate key anywhere;
- an explicit YAML tag anywhere (`!!str`, `!!binary`, a bare `!`, a `%TAG`
  directive): write the plain value;
- `kind`, `metadata`, `items`, `name` or `namespace` written as an alias or
  reached through a merge key (`<<`);
- a namespace that is not a plain namespace name, including an unquoted word
  YAML reads as a non-string, such as `yes`, `no`, `on`, `off` or a number:
  quote it.

Stdin sent with a command that does not read `-f -` has no effect on the
check, and kubectl ignores it. `kb` refuses `-f` together with `-w`
(`watching resources given with -f is not supported; name the resources
instead`, exit 10).

#### Refused for everyone

No role unblocks these:

| Refused | Why | Instead |
|---|---|---|
| a command or flag kubectl v1.31 does not have (`kb gte pods`, `--frob`) | kbridge checks a command only as kubectl reads it, and kubectl would look for a plugin or guess | the spelling the message suggests (`unknown command "gte": did you mean "kb get"?`), or `kubectl <command> --help` |
| `port-forward` other than through `kb port-forward` | on the one-shot or stream path kubectl would listen on the connector pod | `kb port-forward`, which listens on your machine ([cli.md](cli.md#kb-port-forward-pod-localremote-)) |
| `attach` other than through `kb attach -i` | on the one-shot path it never ends, and every other one-shot command on the cluster waits behind it | `kb attach -i POD`, or `kb logs -f POD` to watch the output ([cli.md](cli.md#running-commands)) |
| `--raw`, on any verb | it sends a request to any API path, past the policy | the kubectl command for the object, such as `kb get pods -n <ns>` |
| `create token` | it returns a service account token, a cluster credential | none: kbridge never hands a user one |
| the `edit` verb, `apply edit-last-applied`, `--edit` | they start an editor on the connector | `kb edit`, which edits on your machine |
| `cluster-info dump --output-directory` | it writes files on the connector | leave it out: the dump goes to stdout |
| `cp` | it reads and writes files through the connector | `kb exec -i POD -- cat FILE > FILE` copies a file out |
| one-shot output over 3 MiB | the result travels in one message | `kb exec -i`, which streams, or a narrower query |
| connection and file flags (`--kubeconfig`, `--server`, `--from-file`, `-k`, …), `-f` other than `-` on the API, the verbs `proxy`, `plugin`, `config`, `kustomize` | they change the connection or read files on the connector | see [security.md](security.md#layer-2--the-connector-what-kubectl-can-actually-do). `kb` itself refuses `-k` before sending anything, as a usage error (exit 10) that says to pipe `kubectl kustomize` into `kb apply -f -`; the control plane refuses it (13) from any other client |
| anything in a protected namespace, a manifest object in one included | the connector reserves it; the control plane refuses it before the policy, so no role is asked about it (`namespace "kbridge" is reserved for the kbridge connector`) | see [security.md](security.md#layer-2--the-connector-what-kubectl-can-actually-do) |
| the cluster-wide secrets list, the node proxy | the connector refuses them | see [security.md](security.md#layer-2--the-connector-what-kubectl-can-actually-do) |

What this checking does not cover is in
[security.md](security.md#known-limits).

## Example

This policy works as written on the [quick start](installation.md#quick-start-helm-one-cluster)
cluster, `prod-us-east`. It gives `dev@example.com` (the user from the quick
start's step 5) the whole of one namespace, `team-a`, and read access
everywhere else:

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
      - clusters: ["prod-us-east"]
        namespaces: ["team-a"]
        resources: ["*"]
        verbs: ["*"]
    clusterAccess:
      - clusters: ["prod-us-east"]
        clusterRole: edit
        namespaces: ["team-a"]

  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get", "list", "watch", "describe", "logs", "auth"]
    clusterAccess:
      - clusters: ["*"]
        clusterRole: view
        clusterWide: true

bindings:
  - subject: admin@kbridge.local
    roles: ["admin"]
  - subject: dev@example.com
    roles: ["viewer", "developer"]
```

Apply it in four steps:

1. **Create the namespace and make it enforce Pod Security `baseline`.** The
   connector binds only in a namespace that exists, and binds `edit` only where
   Pod Security is enforced (see [below](#cluster-bindings-clusteraccess)):

   ```bash
   kubectl create namespace team-a
   kubectl label ns team-a pod-security.kubernetes.io/enforce=baseline
   ```

2. **Load the policy.** Save it as `policy.yaml` and upgrade the control plane
   with it, passing the values the quick start set with `--set` so its
   secrets are kept:

   ```bash
   helm get values kbridge-control-plane -n kbridge -o yaml > cp-values.yaml
   helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
     -n kbridge --version 0.4.0-alpha.1 -f cp-values.yaml --set-file rbac.policy=policy.yaml
   rm cp-values.yaml
   kubectl -n kbridge rollout status deploy/kbridge-control-plane
   ```

   `cp-values.yaml` holds the JWT secret and admin password, so the commands
   delete it. Not `--reuse-values`: see [Helm upgrade](operations.md#helm-upgrade).
   The upgrade restarts the control plane, and the quick start's
   `kubectl port-forward` stays attached to the old pod: start it again.

3. **Wait for `in sync`** (within 30 s; see [RBAC sync](operations.md#rbac-sync)):

   ```bash
   kb admin rbac status
   # CLUSTER       VERSION   STATE    ERRORS  REPORTED
   # prod-us-east  fe53cfc1  in sync  0       2026-11-20T00:17:37Z
   ```

   Skipped step 1? The row shows `drift` and the error under it says what is
   missing: `reading namespace "team-a": … not found` without the namespace,
   or `namespace "team-a" must enforce pod-security baseline or restricted before edit can be granted there (kubectl label ns team-a pod-security.kubernetes.io/enforce=baseline)`
   without the label.

4. **Try it as the developer:**

   ```bash
   kb logout
   kb login        # as dev@example.com
   kb create deployment web --image=nginx -n team-a
   # deployment.apps/web created
   kb create deployment web --image=nginx -n default
   # Error: permission denied: create deployments in namespace "default" on cluster "prod-us-east" is not allowed for dev@example.com; ask a kbridge admin to extend your role
   ```

With this policy:

- `admin@kbridge.local` can do anything;
- `dev@example.com` can do anything in `team-a` and read elsewhere. A bound
  user holds only their roles, so the binding lists `viewer` next to
  `developer` to keep it;
- everyone else holds `default`, read-only `viewer`.

When you write your own policy:

- **Give every role a `clusterAccess`.** Without one the cluster refuses the
  user even where `rules` allow. The chart's default policy and
  `configs/rbac.yaml` give `admin` a cluster-wide `cluster-admin` binding and
  `viewer` a cluster-wide `view` binding, so a fresh install works without
  edits.
- **Keep a binding for your seeded admin** (`auth.admin_email`,
  `admin@kbridge.local` by default) when you replace that policy. An admin
  with no binding falls back to `default` like anyone else: here it would hold
  read-only `viewer`, keep `kb admin`, and lose write access.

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
| `requiresGrant` | **Next release.** `true` binds only the role's users who hold an approved, unexpired [grant](#just-in-time-access) for the cluster and namespace. See [Grant-gated bindings](#grant-gated-bindings) |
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

| Refused | Reported as | Fix |
|---|---|---|
| a namespace that does not exist in the cluster | `binding kbridge-developer-edit: reading namespace "team-a": ... 404 namespaces "team-a" not found` for a ClusterRole other than `view`; `... /namespaces/team-b/rolebindings: 404 namespaces "team-b" not found` for `view` | Create it (`kubectl create namespace <ns>`, labelled as [below](#pod-security-for-roles-that-can-create-pods) for anything but `view`); the connector binds on its next sync |
| any namespace it protects: its own (release) namespace and the chart's `protectedNamespaces` | `namespace "<ns>" is reserved for the kbridge connector` | Remove it from the policy |
| a name without the `kbridge-` prefix, or a subject that is not a `kbridge:` user | | |
| anything above the chart's `accessCeiling`: Kubernetes answers `403` for a ClusterRole, namespace or cluster-wide binding the connector's ServiceAccount may not grant | for a ClusterRole outside `accessCeiling.clusterRoles`: `binding <name>: clusterRole <clusterRole> is outside this cluster's accessCeiling (connector chart value accessCeiling.clusterRoles); ask the cluster owner to raise it` | See [operations.md](operations.md#rbac-sync) |
| any ClusterRole other than `view` in a namespace that does not enforce Pod Security `baseline` or `restricted` | `namespace "<ns>" must enforce pod-security baseline or restricted before <clusterRole> can be granted there` | Label the namespace ([below](#pod-security-for-roles-that-can-create-pods)) |

### Pod Security for roles that can create pods

A role that can create pods could mount the node's disk with a `hostPath` pod
and read the connector's token there. So the connector binds any ClusterRole
other than `view` only in a namespace that enforces Pod Security `baseline` or
`restricted`. Label the namespace, and the connector binds on its next sync
(within the chart's `sync.interval`, 60s by default):

```bash
kubectl label ns <ns> pod-security.kubernetes.io/enforce=baseline
```

- **What counts:** the connector reads the namespace's
  `pod-security.kubernetes.io/enforce` label before it writes the binding.
  `privileged`, no label, or a level set only on `warn` or `audit` is refused.
- **If a namespace stops enforcing**, the connector deletes the binding it made
  there on its next sync and reports the same refusal.
- **A namespace the connector may not read (403) or that is gone (404)** also
  loses the binding, reported as the read error
  (`reading namespace "<ns>": ...`). Any other read failure, such as an API
  server outage, leaves the binding as it is and reports the error.
- **`view` is exempt**: it cannot create pods.
- **Cluster-wide bindings are not checked**; see
  [security.md](security.md#known-limits).

### Protected namespaces and cluster-wide bindings

A ClusterRoleBinding covers every namespace, including the protected ones. The
connector's proxy refuses every request whose path names a protected namespace,
and the cluster-wide Secret list, but a cluster-wide list of other kinds still
includes their objects: `kb get pods -A` lists the pods in protected
namespaces too.

## Guardrails

> **Not yet released.** Not in v0.4.0-alpha.1. It ships in the next release.

Role rules answer "may this person touch this resource at all?". Guardrails
answer a narrower question: "is *this particular command* one we want run right
now?" They are evaluated **after** the role rules and can only take access away,
never grant it, so a command a role does not permit is denied before any
guardrail is consulted.

Guardrails exist because kbridge sees the command, not just the API call. It can
tell `delete pod api-0` from `delete pod --all`, and `apply` from
`apply --dry-run=server`, which cluster-side RBAC cannot express.

```yaml
guardrails:
  - name: no-prod-namespace-delete     # required, unique
    description: Optional prose for humans reading the file.
    match:
      clusters:   ["prod-*"]           # omit a field to match anything
      namespaces: ["*"]
      resources:  ["namespaces", "ns"]
      verbs:      ["delete"]
      args:       ["--all"]            # every pattern must match some argument
      args_not:   ["--dry-run*"]       # no pattern may match any argument
    action: deny                       # deny | require-reason
    message: "deleting namespaces in production is not allowed"
    exempt: ["breakglass@corp.com"]    # subject patterns that skip this rule
```

**Evaluation order.** Guardrails are checked in file order and the **first one
that matches decides**. Put the most specific first.

**Empty means any.** This is the opposite of a role rule, where an empty list
grants nothing. A guardrail that names only `verbs` applies to every cluster,
namespace, and resource — which is usually what you want, but check your
`clusters` scoping before deploying a broad one.

### Actions

| Action | Effect |
|---|---|
| `deny` | The command is refused. `403`, audit status `blocked`. |
| `require-reason` | Refused **unless** the caller supplied `--reason`. With a reason it runs, and the reason is stored on the audit entry. |
| `require-approval` | Refused **unless** someone else has approved a time-boxed grant covering it. See [Just-in-time access](#just-in-time-access). |

A reason is self-asserted; an approval is not. Use `require-reason` where you
want the record, and `require-approval` where you want a second pair of eyes.

A reason must be at least 8 characters after trimming (so `INC-4521` qualifies)
and is truncated at 512. Users supply it with the `--reason` flag, which kbridge
strips before the command reaches kubectl:

```bash
kb delete pod api-0 --reason "INC-4521 rolling back bad deploy"
kb apply -f app.yaml --reason="scaling for the launch"
```

The flag works on every command path: one-shot, streaming, `exec -it`,
`port-forward`, and `edit`.

### Matching on arguments

`args` and `args_not` match raw command tokens with the same `*` wildcards used
elsewhere. A token written as `--flag=value` matches both the whole token and
the bare `--flag`, so `args_not: ["--dry-run"]` catches `--dry-run=server`.
`args_not` reads only the tokens before a real `--`, the ones kubectl takes as
its own flags: `kb apply -f app.yaml -- --dry-run=server` is not a dry run, so
it is not exempt.

Use `args` to catch a dangerous *form* of an otherwise ordinary verb, and
`args_not` to carve out a safe one:

```yaml
  # delete is fine; delete --all is not
  - name: no-bulk-delete
    match:
      clusters: ["prod-*"]
      verbs: ["delete"]
      args: ["--all"]
    action: deny

  # mutations need a reason, but a server-side dry run changes nothing
  - name: prod-writes-need-a-reason
    match:
      clusters: ["prod-*"]
      verbs: ["apply", "delete", "edit", "patch", "scale"]
      args_not: ["--dry-run*"]
    action: require-reason
```

### Exemptions

`exempt` lists subject patterns (same wildcards as bindings) that skip the
guardrail. A break-glass identity still produces a full audit trail — it is
exempt from the block, not from the record.

### Testing a policy before you ship it

`kb policy` reads a policy file directly, with no control plane involved, so it
runs in CI against a proposed change:

```bash
# structural check: unknown roles, duplicate names, bad actions
kb policy validate -f configs/rbac.yaml

# ask how one command would be ruled on
kb policy test -f configs/rbac.yaml -u alice@corp.com -c prod-eu -- delete ns payments
```

`test` exits `0` when the command would be allowed and `1` otherwise, so it can
gate a merge. It prints the parsed request alongside the verdict, which is the
fastest way to see why a guardrail did or did not fire.

### Resource spelling

A command's resources are read the way role rules read them (see
[Resource names](#resource-names)): `deploy`, `deployment` and `deployments`
are one resource, and each pattern in `resources` is matched by its canonical
name. A guardrail also tolerates other singular and plural spellings and a
group-qualified name, so one written for `deployments` catches
`delete deployments.apps api` too. These extra spellings apply to guardrails
only: a guardrail can only take access away, so it must not miss a command a
rule admits.

A guardrail is checked against every resource a command names
(`delete pod/a deploy/b`), and a command that takes a manifest (`apply -f`,
`delete -f`) object by object, as the role rules are (see
[Manifests](#manifests--f)): each object's kind is its resource and its
namespace the namespace. A guardrail on `resources: ["namespaces"]` and
`verbs: ["delete"]` fires on `kb delete -f ns.yaml`.

## Just-in-time access

> **Not yet released.** Not in v0.4.0-alpha.1. It ships in the next release.

A `require-approval` guardrail is satisfied only by an **approved, unexpired
grant**: a time-boxed permission one person requests and another approves.

```
kb request  ──▶  pending  ──▶  kb admin grants approve  ──▶  approved
                                                                │
                                              expires on its own │ or kb admin grants revoke
                                                                ▼
                                                          no longer admits
```

### Asking for access

```bash
kb request prod-eu --duration 2h --reason "INC-4521 rolling back bad deploy"
kb request prod-eu --namespace payments --reason "INC-4521 investigating"
kb grants                    # your requests and how long each has left
```

A request needs a reason of at least 8 characters. Omitting `--duration` uses
`grants.default_duration`; anything above `grants.max_duration` is refused. A
pending request grants nothing, and carries no expiry — the clock starts at
approval, not at request time.

### Deciding

```bash
kb admin grants list --status pending
kb admin grants approve <id> --note "paged, go ahead"
kb admin grants approve <id> --duration 30m     # shorten the window
kb admin grants deny <id> --note "use the runbook instead"
kb admin grants revoke <id>                     # end an approved grant early
```

Approving your own request is refused unless `grants.allow_self_approval` is on.
A grant can be decided once; a second decision returns `409`. Revocation takes
effect immediately, and works on a pending grant too.

### Scope

A grant covers a cluster and, optionally, one namespace. Both are glob patterns,
so a grant for `prod-*` covers every production cluster while one for `prod-eu`
with namespace `payments` covers nothing else.

### Grant-gated bindings

A guardrail decides what kbridge forwards; the cluster still checks the user's
own RBAC. To make a grant open the cluster too, mark the `clusterAccess` entry
`requiresGrant`:

```yaml
roles:
  - name: on-call
    rules:
      - clusters: ["prod-*"]
        namespaces: ["payments"]
        resources: ["*"]
        verbs: ["*"]
    clusterAccess:
      - clusters: ["prod-*"]
        clusterRole: edit
        namespaces: ["payments"]
        requiresGrant: true
guardrails:
  - name: prod-writes-need-approval
    match:
      clusters: ["prod-*"]
      namespaces: ["payments"]
      verbs: ["delete", "apply", "create", "patch", "scale"]
    action: require-approval
```

The connector maintains `kbridge-on-call-edit-grant` in `payments`: its subjects
are the `on-call` users whose approved grant covers that cluster and namespace,
and nobody while no grant is live. Approval adds the user within one heartbeat
and reconcile; expiry or revocation removes them the same way, with no event
needed, since the control plane recomputes the desired bindings on every
heartbeat. The lag is one heartbeat (30 s) plus the connector's `sync.interval`
(60 s by default), so cluster access can outlive an expired grant by up to
about 90 s. If the control plane cannot read its grants, connectors keep their
current bindings and report the error. A user with a grant but without the
role is not bound.

A grant's reach follows its scope: a grant with no namespace, or with `*`,
covers every gated entry on the matching clusters, including `clusterWide`
ones, in every role the user holds; a grant naming a namespace never opens a
`clusterWide` entry. Scope grants narrowly when a role has several gated
entries. Two `clusterAccess` entries that would produce the same binding name
with a different meaning (`on-call` + `edit` gated, and `on-call-edit` +
`grant`) are refused when the policy loads.

### Configuration

```yaml
grants:
  max_duration: 8h              # ceiling on any single grant
  default_duration: 1h          # used when a request names no duration
  allow_self_approval: false    # a second pair of eyes is the point
```

Both durations are optional: leaving them unset falls back to these values, so a
config written before just-in-time access existed keeps working.

### Notifications

A request nobody sees is a request nobody approves. `grants.notify` lists
webhooks that receive every lifecycle event, so a new request lands in the
channel where approvers already are:

```yaml
grants:
  notify:
    - url: https://hooks.slack.com/services/T000/B000/xxxx
      format: slack
    - url: https://chat.googleapis.com/v1/spaces/AAA/messages?key=...
      format: google-chat
    - url: https://automation.example.com/kbridge
      format: json
      secret: "..."                 # HMAC-SHA256 of the body in X-Kbridge-Signature
      events: [grant-requested]     # default: all four events
```

| Format | Sends | Use for |
|---|---|---|
| `slack` | `text` + `blocks`, mrkdwn | Slack incoming webhooks |
| `google-chat` | `text` | Google Chat incoming webhooks |
| `json` | the structured `GrantEvent` | Teams via Power Automate, PagerDuty, your own automation |

The chat message for a new request ends with the exact `kb admin grants approve
<id>` command, so acting on it is a paste. Decision events name who decided and
their note.

Delivery is asynchronous and never fails the request that triggered it: a
timeout is 5 seconds, a failure is retried once, and both are logged. In-flight
deliveries are flushed on shutdown.

For `json` hooks with a `secret`, verify the sender by recomputing the HMAC:

```go
mac := hmac.New(sha256.New, []byte(secret))
mac.Write(body)
ok := hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(r.Header.Get("X-Kbridge-Signature")))
```

Chat webhooks cannot check a signature, so none is sent to them.

**Keep the URL out of the config file.** A Slack or Google Chat webhook URL is a
credential: anyone holding it can post to the channel. Both `url` and `secret`
accept a `_file` variant, and an env override indexed by the hook's position,
with the same precedence as every other secret (`_FILE` env, then env, then
file, then inline):

```yaml
grants:
  notify:
    - url_file: /run/secrets/slack-webhook-url
      format: slack
    - url: https://automation.example.com/kbridge
      format: json
      secret_file: /run/secrets/kbridge-notify-secret
```

```bash
KBRIDGE_GRANTS_NOTIFY_0_URL_FILE=/run/secrets/slack-webhook-url
KBRIDGE_GRANTS_NOTIFY_1_SECRET=...
```

Approving from inside the chat message is not yet supported: incoming webhooks
are one-way. That needs a Slack app with interactive components, which is the
natural follow-up.

### Audit

Every step is recorded: `grant-requested`, `grant-approved`, `grant-denied`, and
`grant-revoked`, each carrying the grant ID. Commands a grant admitted carry the
same `grant_id`, so `GET /api/v1/admin/audit?grant_id=<id>` returns the request,
the decision, and everything run under it.

## Reloading

How a policy change takes effect depends on how the control plane gets the
file:

| How | Takes effect | Restarts the control plane |
|---|---|---|
| Edit the file, or the ConfigMap it is mounted from | within 10 s of the file reaching the disk | no |
| `helm upgrade` with a changed `rbac.policy` | once the new pod is ready; `kb` fails for about 30 s in between | yes |
| Send `SIGHUP` | at once, from the file as it is on disk | no |

- **File watch and poll.** The control plane reloads on a filesystem event for
  the policy file, and also re-reads the file every 10 s and reloads when its
  content changed. The poll covers what events miss: Kubernetes ConfigMap
  mounts (updated by a symlink swap) and filesystems such as 9p/NFS or WSL
  `/mnt/*` that do not deliver inotify events. Kubernetes takes up to a minute
  to copy an edited ConfigMap into the pod; the reload follows once it lands.
  A direct edit of the ConfigMap the chart renders reloads the same way, and
  the next `helm upgrade` overwrites it.
- **Helm.** The control-plane chart renders `rbac.policy` into a ConfigMap,
  and a `helm upgrade` that changes `rbac.policy` restarts the control plane
  (`Recreate`). `kb` fails for about 30 s in between
  ([why](operations.md#helm-upgrade)). Pass the values you set at
  install, because a plain `helm upgrade` resets everything passed with
  `--set`, secrets included: use the commands in [Example](#example), step 2,
  or pass `-f` with your values file, as in
  [Onboard a user](admin.md#onboard-a-user). Not `--reuse-values`: see
  [Helm upgrade](operations.md#helm-upgrade).
- **SIGHUP.** Sending `SIGHUP` to the control plane process reloads the policy
  at once from the file as it is on disk (it does not hurry a ConfigMap edit).
  Use the PID of the control plane you mean; `pidof kbridge-control-plane`
  lists every control plane on the host. On a host, `kill -HUP <pid>`; in a
  pod:

  ```bash
  kubectl -n kbridge exec deploy/kbridge-control-plane -- kill -HUP 1
  ```

**A bad edit never takes down enforcement.** A reload from the file that fails
to parse or validate is logged, and the previous policy stays active. Through
Helm the control plane is restarted instead, so a bad `rbac.policy` keeps the
new pod from starting: `helm upgrade` reports `deployed`, the pod logs
`loading rbac policy: …` and crash-loops until the value is fixed and upgraded
again.

## Operational notes

- Denied commands return `403` and are recorded in the audit log with status
  `denied`: useful for spotting over-broad expectations. Commands a guardrail
  stopped are recorded as `blocked` (next release), which separates "you never
  had this access" from "you have it, but not for this command".
- Validation runs at load time: a binding or `default` that names an undefined
  role is rejected, as is a guardrail with no name, a duplicate name, or an
  action other than `deny`, `require-reason` or `require-approval` (next
  release).
- A policy change reaches each cluster within one connector heartbeat (30s) plus a
  reconcile; `kb admin rbac status` shows when it has.
