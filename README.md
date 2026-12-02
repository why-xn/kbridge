<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/kbridge-logo-dark.svg">
  <img src="docs/assets/kbridge-logo.svg" alt="kbridge" width="320">
</picture>

![CI](https://github.com/why-xn/kbridge/actions/workflows/ci.yml/badge.svg)
![Release](https://img.shields.io/github/v/release/why-xn/kbridge?include_prereleases)
![Go](https://img.shields.io/github/go-mod/go-version/why-xn/kbridge)
![License](https://img.shields.io/badge/license-Apache%202.0-blue)

A lightweight access gateway that lets you manage multiple Kubernetes clusters from a central control plane, without needing to distribute kubeconfig files, open inbound firewall rules, or set up VPN access.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/demo.gif">
  <img src="docs/assets/demo-light.gif" alt="A developer logs in, sees two clusters, lists and scales pods in team-a, is refused secrets in kube-system and told who can help; the admin sees both clusters in sync, reads the same secrets, and audits every attempt">
</picture>

> **Status: alpha** (`v0.3.1-alpha.1`). Config keys, the RBAC policy schema,
> and REST API paths may change between releases, and it is not yet recommended
> for unattended production use.

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture.gif">
  <img src="docs/assets/architecture-light.gif" alt="Animated: both connectors dial out to the control plane; an allowed command is checked, runs on the staging cluster as kbridge:dev@example.com and is audited; a refused command stops at the control plane and is audited too">
</picture>

1. **Each cluster runs a small connector** that dials out to the control plane over
   gRPC. No inbound port is opened and no kubeconfig leaves the cluster.
2. **You run `kb` with kubectl syntax.** The CLI sends your login token and the
   command to the control plane.
3. **The control plane checks the command**: role rules decide first, then
   guardrails may refuse it, demand a reason, or require an approved grant
   (guardrails and grants: next release). Nothing reaches a cluster without
   passing this one chokepoint.
4. **The connector runs kubectl as you.** kubectl holds no credential of its own; it
   goes through a loopback proxy in the connector that impersonates
   `kbridge:<your email>`, so the cluster's RBAC and its own audit log see the
   user, not the connector. The connector keeps RoleBindings in step with the policy.
5. **The result comes back and the attempt is recorded**, whether it ran or was
   refused: user, cluster, command, and outcome, in the kbridge audit log.

One-shot commands are queued and polled by the connector. `logs -f`, `exec -it`, and
port-forward run over one persistent stream between connector and control plane and
HTTP/2 streams between CLI and control plane. See
[docs/architecture.md](docs/architecture.md) for the request lifecycle, the
transports, the authorization pipeline, and the trust model.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/console.gif">
  <img src="docs/assets/console-light.gif" alt="The read-only admin console at the control plane root: each cluster's connection and RBAC sync state, the audit log of every command attempt with its filters, connector tokens, and users with their roles">
</picture>

The kbridge admin account also gets a read-only web console at the control
plane root (`/`); see [docs/console.md](docs/console.md).

## Start here

### Run your own kbridge

kbridge is self-hosted: you run the control plane and a connector in each
cluster. Follow the [Helm quick start](docs/installation.md#quick-start-helm-one-cluster).
It puts the control plane and a connector on one cluster (kind works) in about
20 minutes, and ends on a refused command and its audit entry.

### You are taking it to production

1. [Production install](docs/production-install.md): Secrets, TLS, more clusters.
2. [Security hardening](docs/security.md): the checklist before users arrive.
3. [Onboard a user](docs/admin.md#onboard-a-user): the first users, their roles
   and their first password.
4. [Operations](docs/operations.md): backup, upgrades, troubleshooting.

### You have a kbridge account

Your admin gave you a control plane URL, an email and a password. Install
`kb` (Linux or macOS):

```bash
curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/master/install.sh | sh
```

The first login asks for the control plane URL and saves it in
`~/.kbridge/config.yaml`:

```bash
kb login
# Control plane URL: https://kbridge.example.com
# Email: you@example.com
# Password:
# Login successful.
kb clusters list
kb clusters use <cluster>
kb get pods -n <namespace>
```

If login fails with `x509: certificate signed by unknown authority`, your
control plane uses a private CA: get the CA file from your admin and run
`export SSL_CERT_FILE=/path/to/ca.crt` (Linux), or add it to your system trust
store. The export lasts only for that shell: add it to your shell profile
(`~/.bashrc`, `~/.zshrc`) so every new terminal has it. If an admin chose your
first password, [change it](docs/cli.md#change-your-password) now. Then read the
[CLI reference](docs/cli.md), including
[when a command is refused](docs/cli.md#when-a-command-is-refused).

## Problem

Giving an engineer access to a Kubernetes cluster usually means handing out a
kubeconfig or exposing the API server. That creates four problems that compound
with every new cluster, team, and environment.

- **Credential sprawl.** Every developer needs a kubeconfig for every cluster.
  Distributing, rotating, and revoking those credentials does not scale, and a
  credential on a laptop is a credential that can leak.
- **Network exposure.** Cluster API servers sit behind firewalls, so granting
  access means a VPN, a bastion, or a public endpoint. Each one is more attack
  surface to maintain.
- **Standing access, and no way to stop a mistake.** Permissions are granted
  once and kept forever, and Kubernetes RBAC decides only whether a *verb* on a
  *resource* is allowed. It cannot tell `delete pod api-0` from
  `delete pod --all`, so a single mistaken command reaches the cluster and the
  first anyone knows of it is the outage.
- **Records that do not answer the question.** Reconstructing who did what means
  stitching together logs from several clusters, and a shared credential makes
  the cluster's own audit log name the credential rather than the person.

The same applies to automation and AI agents: give one its own kbridge account
and it holds no cluster credential, and every command it runs is checked
against its role and recorded under its name.

## Solution

kbridge puts a **control plane** between people and clusters. Nobody holds
cluster credentials: the user runs a CLI, each cluster runs a small connector that
dials *outbound*, and every command is checked before it is forwarded. No inbound
ports, no kubeconfig distribution, no VPN.

1. **Control plane (`kbridge-control-plane`)** authenticates the user, decides
   whether the command may run, routes it, and records the outcome. The one place
   access is granted and revoked.
2. **Cluster connector (`kbridge-connector`)** runs inside each cluster, opens an
   outbound gRPC connection, runs approved commands with kubectl as the
   requesting user, and returns the result. Because it dials out, no firewall
   change is needed, and because it holds the credentials, the control plane
   never does.
3. **CLI (`kb`)** speaks REST to the control plane with familiar kubectl syntax,
   so `kb get pods` works with no local credentials and no network path to the
   cluster.

What that changes:

| Problem | What kbridge does |
|---|---|
| Credential sprawl | Users authenticate to the control plane; cluster credentials never leave the connector, and access is revoked centrally |
| Network exposure | The connector dials out, so no inbound port, bastion, or VPN is required |
| Standing access | Just-in-time grants: request a role for a bounded window with a reason, someone approves, and it expires on its own *(next release)* |
| Mistakes reaching the cluster | Guardrails evaluate the command before it is forwarded, so a destructive operation is refused rather than recorded *(next release)* |
| Records that do not answer the question | One audit log across every cluster: who ran which command where, and whether it ran. Commands run as the user, so the cluster's own audit log names them too. *(Next release: the reason and the approval that admitted each command.)* |

**Security in brief.** Users never hold a cluster credential; only the connector
does. Commands run as `kbridge:<email>` through impersonation, so the
cluster's RBAC and audit log see the person. Every attempt, allowed or
refused, is in the kbridge audit log. See [docs/security.md](docs/security.md)
and an [example policy](docs/rbac.md#example).

See the [roadmap](https://github.com/why-xn/kbridge/blob/master/ROADMAP.md)
on `master` for what is shipped, in progress, and planned.

## Guardrails and just-in-time access

### Guardrails

> **Not yet released.** Not in v0.3.1-alpha.1, which ignores these keys and
> commands. It ships in the next release.

Roles decide what a person may touch. Guardrails decide whether a *particular
command* should run, and are evaluated after the roles so they can only take
access away. Because kbridge sees the command rather than just the API call, a
guardrail can tell `delete pod api-0` from `delete pod --all`, and `apply` from
`apply --dry-run=server` — distinctions cluster-side RBAC cannot express.

```yaml
guardrails:
  # Some commands should never run in production.
  - name: no-bulk-delete-in-prod
    match:
      clusters: ["prod-*"]
      verbs: ["delete"]
      args: ["--all"]
    action: deny
    message: "bulk delete is not allowed in production"

  # Others are fine, but must be justified. args_not exempts a dry run.
  - name: prod-writes-need-a-reason
    match:
      clusters: ["prod-*"]
      verbs: ["apply", "delete", "edit", "patch", "scale"]
      args_not: ["--dry-run*"]
    action: require-reason
```

A `require-reason` guardrail is satisfied with the `--reason` flag, and the
justification is stored on the audit entry:

```bash
kb delete pod api-0 --reason "INC-4521 rolling back bad deploy"
```

Test a policy before shipping it — both commands read the file directly, so they
run in CI, and `test` exits non-zero when the command would be refused:

```bash
kb policy validate -f configs/rbac.yaml
kb policy test -f configs/rbac.yaml -u alice@corp.com -c prod-eu -- delete ns payments
```

### Just-in-time access

> **Not yet released.** Not in v0.3.1-alpha.1, which ignores these keys and
> commands. It ships in the next release.

Guardrails can also require that someone *else* says yes. A `require-approval`
guardrail is satisfied only by a time-boxed grant, so nobody changes production
alone and the access disappears on a timer instead of lingering.

```yaml
guardrails:
  - name: prod-workload-delete-needs-approval
    match:
      clusters: ["prod-*"]
      resources: ["deployments", "statefulsets"]
      verbs: ["delete"]
    action: require-approval
```

```bash
# Ask
kb request prod-eu --duration 2h --reason "INC-4521 rolling back bad deploy"
kb grants                                    # yours, with time remaining

# Decide (admin)
kb admin grants list --status pending
kb admin grants approve <id> --note "paged, go ahead"
kb admin grants revoke <id>                  # end one early
```

Point `grants.notify` at a Slack, Google Chat, or JSON webhook and every request
lands where approvers already are, with the approve command in the message.

A pending request grants nothing — the clock starts at approval, not at request
time — and self-approval is refused by default. Every step is audited, and a
command an approval admitted carries the same grant ID, so one query returns the
request, the decision, and everything run under it.

## Documentation

| | Guide | Contents |
|---|---|---|
| **Use** | [CLI reference](docs/cli.md) | Every command; what to do when one is refused |
| | [Admin console](docs/console.md) | The read-only web console at the control plane root |
| **Install** | [Installation](docs/installation.md) | Helm quick start; CLI, Docker, from source |
| | [Production install](docs/production-install.md) | Secrets, TLS, and connectors in other clusters |
| **Operate** | [Admin guide](docs/admin.md) | Onboard a user, connector tokens, audit logs |
| | [RBAC](docs/rbac.md) | Policy file format, cluster bindings, guardrails and just-in-time access (next release), reloading |
| | [Security hardening](docs/security.md) | Hardening checklist, two-layer authorization, limits |
| | [Operations](docs/operations.md) | Backup, upgrades, token rotation, troubleshooting |
| **Reference** | [Configuration](docs/configuration.md) | Every option and environment variable, incl. TLS |
| | [API reference](docs/api.md) | All HTTP endpoints |
| | [Architecture](docs/architecture.md) | Request lifecycle, command transports, authorization pipeline, data and trust models |

## License

[Apache License 2.0](LICENSE)
