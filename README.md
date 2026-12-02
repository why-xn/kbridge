<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/kbridge-logo-dark.svg">
  <img src="docs/assets/kbridge-logo.svg" alt="kbridge" width="320">
</picture>

![CI](https://github.com/why-xn/kbridge/actions/workflows/ci.yml/badge.svg)
![Release](https://img.shields.io/github/v/release/why-xn/kbridge?include_prereleases)
![Go](https://img.shields.io/github/go-mod/go-version/why-xn/kbridge)
![License](https://img.shields.io/badge/license-Apache%202.0-blue)

**Give your team and your AI agents kubectl, not kubeconfigs.**

kbridge sits between them and your Kubernetes clusters. Nobody holds a
cluster credential: every command is checked against a role, run as the
person who sent it, and recorded. Clusters dial out, so there is no VPN and
no inbound firewall rule.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/demo.gif">
  <img src="docs/assets/demo-light.gif" alt="A developer logs in, sees two clusters, lists and scales pods in team-a, is refused secrets in kube-system and told who can help; the admin sees both clusters in sync, reads the same secrets, and audits every attempt">
</picture>

## Try it

One command sets up a demo on your machine, with no prompts:

```bash
curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/v0.4.0-alpha.1/scripts/try.sh | sh
```

- **It needs** Docker (running), [kind](https://kind.sigs.k8s.io/), Helm 3.8+,
  `kubectl`, `curl` and `tar`, and installs nothing else outside its directory.
- **It creates** two kind clusters, `kbridge-demo-staging` (the control plane
  and a connector) and `kbridge-demo-prod` (a second connector), and puts
  everything else in `~/kbridge-demo`: `kb`, its sign-in, the generated
  passwords. Your own kubeconfig and `~/.kbridge` are not touched.
- **It ends** with `kb` signed in as a developer who may change `staging` and
  only read `prod`, and prints the line that puts `kb` on your `PATH`, five
  commands to try, and the admin console's address and password.
- **Remove it** with `sh ~/kbridge-demo/try.sh down`, which deletes the
  script's copy too.

To see each part instead, follow the
[step-by-step quick start](docs/installation.md#quick-start-helm-one-cluster).

> **Status: alpha** (`v0.4.0-alpha.1`). Config keys, the RBAC policy schema,
> and REST API paths may change between releases, and it is not yet recommended
> for unattended production use.

## Why

Giving an engineer access to a Kubernetes cluster usually means handing out a
kubeconfig or exposing the API server. That creates three problems that compound
with every new cluster, team, and environment:

| Problem | What kbridge does |
|---|---|
| **Credential sprawl.** Every developer needs a kubeconfig for every cluster. Distributing, rotating, and revoking them does not scale, and a credential on a laptop can leak. | Users authenticate to the control plane; cluster credentials never leave the connector, and access is revoked centrally |
| **Network exposure.** Cluster API servers sit behind firewalls, so access means a VPN, a bastion, or a public endpoint, each more attack surface to maintain. | The connector dials out, so no inbound port, bastion, or VPN is required |
| **Records that do not answer the question.** Finding who did what means stitching together logs from several clusters, and a shared credential makes the cluster's audit log name the credential, not the person. | One audit log across every cluster: who ran which command where, and whether it ran. Commands run as the user, so the cluster's own audit log names them too |

The same holds for automation and AI agents: give one its own kbridge
account, and it holds no cluster credential while every command it runs is
checked against its role and recorded under its name. See
[Using kb from an AI agent or CI](docs/agents.md).

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture.gif">
  <img src="docs/assets/architecture-light.gif" alt="Animated: both connectors dial out to the control plane; an allowed command is checked, runs on the staging cluster as kbridge:dev@example.com and is audited; a refused command stops at the control plane and is audited too">
</picture>

kbridge has three parts:

| Part | What it does |
|---|---|
| **CLI (`kb`)** | Speaks REST to the control plane with kubectl syntax, so `kb get pods` works with no local credentials and no network path to the cluster |
| **Control plane (`kbridge-control-plane`)** | Authenticates the user, decides whether the command may run, routes it, and records the outcome: the one place access is granted and revoked. It never holds a cluster credential |
| **Connector (`kbridge-connector`)** | Runs inside each cluster, opens an outbound gRPC connection, runs approved commands with kubectl as the requesting user, and returns the result. Because it dials out, no firewall change is needed |

A command goes through five steps:

1. **Each cluster runs a small connector** that dials out to the control plane over
   gRPC. No inbound port is opened and no kubeconfig leaves the cluster.
2. **You run `kb` with kubectl syntax.** The CLI sends your login token and the
   command to the control plane.
3. **The control plane checks the command**: the role rules decide whether it
   runs, and guardrails may refuse it, demand a reason, or require an approved
   grant (guardrails and grants: next release). Nothing reaches a cluster
   without passing this one chokepoint.
4. **The connector runs kubectl as you.** kubectl holds no credential of its own; it
   goes through a loopback proxy in the connector that impersonates
   `kbridge:<your email>`, so the cluster's RBAC and its own audit log see the
   user, not the connector. The connector keeps RoleBindings in step with the policy.
5. **The result comes back and the attempt is recorded**, whether it ran or was
   refused: user, cluster, command, and outcome, in the kbridge audit log.

The security model is in [docs/security.md](docs/security.md), and an
[example policy](docs/rbac.md#example) shows what a role looks like.

The kbridge admin account also gets a web console at the control plane root
(`/`) to see clusters, the audit log and roles, and to manage users and
tokens; see [docs/console.md](docs/console.md).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/console.gif">
  <img src="docs/assets/console-light.gif" alt="The admin console: both clusters connected and in sync; the audit log filtered to one user, with a refused command's details; connector tokens, which are for clusters, not people; users with how each signs in, one token flagged as expiring and one rotating; a new user for an AI agent created with its token shown once; and the roles from the policy">
</picture>

## Start here

### Try it on one cluster

kbridge is self-hosted: you run the control plane and a connector in each
cluster. The [Helm quick start](docs/installation.md#quick-start-helm-one-cluster)
puts both on one cluster (kind works), and ends on a
refused command and its audit entry.

### You are taking it to production

1. [Production install](docs/production-install.md): Secrets, TLS, more clusters.
2. [Security hardening](docs/security.md): the checklist before users arrive.
3. [Onboard a user](docs/admin.md#onboard-a-user): the first users, their roles
   and their first password.
4. [Operations](docs/operations.md): backup, upgrades, troubleshooting.

### You are setting up an AI agent or a CI job

It gets its own account and signs in with a user token from two environment
variables; the exit code says why kbridge stopped a command. See
[Using kb from an AI agent or CI](docs/agents.md).

### You have a kbridge account

Your admin gave you a control plane URL, an email and a password.

1. Install `kb` (Linux or macOS):

   ```bash
   curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/master/install.sh | sh
   ```

2. Log in and run a command. The first login asks for the control plane URL,
   your email and your password, and saves the URL in `~/.kbridge/config.yaml`:

   ```bash
   kb login
   kb clusters list
   kb clusters use <cluster>
   kb get pods -n <namespace>
   ```

3. If an admin chose your first password,
   [change it](docs/cli.md#change-your-password) now.

If login fails with `x509: certificate signed by unknown authority`, your
control plane uses a private CA. Get the CA file from your admin, then either
add it to your system trust store, or (Linux) add this line to your shell
profile (`~/.bashrc`, `~/.zshrc`) so every terminal has it:

```bash
export SSL_CERT_FILE=/path/to/ca.crt
```

Next: the [CLI reference](docs/cli.md), including
[when a command is refused](docs/cli.md#when-a-command-is-refused).

See the [roadmap](https://github.com/why-xn/kbridge/blob/master/ROADMAP.md)
on `master` for what is shipped, in progress, and planned.

## Guardrails and just-in-time access

### Guardrails

> **Not yet released.** Not in v0.4.0-alpha.1. It ships in the next release.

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

> **Not yet released.** Not in v0.4.0-alpha.1. It ships in the next release.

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
| | [AI agents and CI](docs/agents.md) | Run `kb` unattended with a user token; exit codes and JSON errors |
| | [Admin console](docs/console.md) | The web console at the control plane root |
| **Install** | [Installation](docs/installation.md) | Helm quick start; CLI, Docker, from source |
| | [Production install](docs/production-install.md) | Secrets, TLS, and connectors in other clusters |
| **Operate** | [Admin guide](docs/admin.md) | Onboard a user, token users, connector tokens, audit logs |
| | [RBAC](docs/rbac.md) | Policy file format, cluster bindings, guardrails and just-in-time access (next release), reloading |
| | [Security hardening](docs/security.md) | Hardening checklist, two-layer authorization, limits |
| | [Operations](docs/operations.md) | Backup, upgrades, token rotation, troubleshooting |
| **Reference** | [Configuration](docs/configuration.md) | Every option and environment variable, incl. TLS |
| | [API reference](docs/api.md) | All HTTP endpoints |
| | [Architecture](docs/architecture.md) | Request lifecycle, command transports, authorization pipeline, data and trust models |

## License

[Apache License 2.0](LICENSE)
