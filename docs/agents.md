# Using kb from an AI agent or CI

An AI agent, or a CI job, is an ordinary kbridge user. It has an account, the
policy gives it roles, and every command it runs is checked and recorded under
its email, the same as for a person. The one difference is how it signs in: a
person uses a password, an AI agent uses a **user token**.

With two environment variables set, `kb` runs with no `kb login`, no prompt,
and nothing written to disk. When kbridge stops a command, the exit code and
an optional JSON error say why, so the AI agent knows what to do next without
reading prose.

This page is for the admin who sets it up. The short version for the AI agent
itself is [Give these instructions to your AI agent](#give-these-instructions-to-your-ai-agent).

## Create the account

Pick one email per AI agent or job, so the audit log tells them apart. It
takes about two minutes, in the CLI or in the console.

### With the CLI

Signed in as the kbridge admin:

```bash
kb admin users create --email deploy-bot@example.com --name "Deploy bot" --token
# Created user "deploy-bot@example.com" (a1b4ae77-daa1-43bb-92b5-adcc2ea59930).
#
#   kbu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
#
# Store it now: it cannot be retrieved again. An AI agent or CI job signs in with:
#   KBRIDGE_URL=https://kbridge.example.com
#   KBRIDGE_TOKEN=kbu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
#
# The token expires at 2026-12-31 21:18 UTC.
# Cluster access starts within a minute of creating the user.
```

The token is shown once. It expires after 30 days; set 1 to 365 with
`--expires-in-days`. A token user has no password, and a password user cannot
be given a token: to change how an account signs in, delete it in the
console's **Users** screen (**Delete**) or with
`DELETE /api/v1/admin/users/{id}` (there is no `kb` command for it), and
create it again.

### In the console

Open the [admin console](console.md), go to **Users**, and click **New User**.
Fill in Name and Email, keep **Token, for an AI agent** selected, pick when the
token expires (7, 30, 90 or 365 days), and click **Create User**. A dialog
shows the token once, with the two `export` lines to hand over. Copy them
before you close it.

### Give it a role

Until a binding names it, the account holds the policy's `default` role
(`viewer` in the default policy: read-only). Give it the roles it needs the
same way as for a person; see [Onboard a user](admin.md#onboard-a-user),
step 2. Give it only what its task needs. A role may list resources by any of
kubectl's names (`deploy`, `deployments`), and the AI agent may type any of
them; see [Resource names](rbac.md#resource-names). Any role with a rule on
a cluster admits `kb version`, `api-resources`, `api-versions`, `explain`,
`auth can-i` and `auth whoami` there.

**Access starts within a minute.** The connector binds a new user, and
applies a policy change, on its next sync (`sync.interval` in the cluster
connector's chart, 60 s by default). Until then the cluster refuses the account's
requests, even reads, with kubectl's own error and exit code 1:

```text
Error from server (Forbidden): pods is forbidden: User "kbridge:deploy-bot@example.com" cannot list resource "pods" in API group "" in the namespace "default"
```

`kb admin rbac status` shows `in sync` once the bindings are there. The AI
agent cannot tell this Forbidden from a lasting one by its message, and does
not know how old its account is, so the instruction file says: on a Forbidden
from the cluster (exit 1, no JSON error), wait 30 s and retry once; if it is
still Forbidden, it is permanent (the cluster's own RBAC, the role's
[`clusterAccess`](rbac.md#cluster-bindings-clusteraccess)): stop and report it.

## Hand over two variables

Give the AI agent the control plane URL and the token, as environment
variables, through your secret store or CI secrets:

```bash
export KBRIDGE_URL=https://kbridge.example.com
export KBRIDGE_TOKEN=kbu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
kb whoami
# deploy-bot@example.com (Deploy bot)
# Signs in with: token (expires 2026-12-31 21:18 UTC)
# Roles: viewer, developer
# Access: cluster prod-us-east, namespaces team-a, read-write
# Access: cluster *, namespaces *, read-only
```

Install `kb` where the AI agent runs as for anyone else; see
[CLI installation](installation.md#cli-installation).

- `KBRIDGE_TOKEN_FILE=/path/to/token` reads the token from a file instead, for
  a mounted Secret. Set one of the two, not both. The file must be a regular
  file of at most 4 KiB; anything else exits 10 (`usage`).
- With a token from the environment, `kb` reads and writes no config file and
  does not create `~/.kbridge`. `kb login` and `kb logout` say the token is
  the sign-in and exit 0 without asking anything.
- Never put a token on a command line: it would show in process lists and
  shell history.
- Use an `https://` URL. With an `http://` `KBRIDGE_URL` whose host is not
  loopback (`localhost`, `127.0.0.0/8`, `::1`), the token crosses the network
  unencrypted, and `kb` prints one `warning:` line on stderr before it sends
  it. The command still runs.

## Pick a cluster on every command

With no config file there is no "current cluster". Name it per command with
`--cluster`, or for a whole job with `KBRIDGE_CLUSTER`:

```bash
kb get pods -n team-a --cluster staging
KBRIDGE_CLUSTER=staging kb get pods -n team-a
```

`--cluster` wins over `KBRIDGE_CLUSTER`. It can go anywhere before a `--`;
after it the words belong to the remote command, so
`kb exec web -- tool --cluster x` passes `--cluster x` to `tool`. Because
nothing is shared on disk, several AI agents, or one AI agent on several tasks,
can run `kb` at the same time against different clusters. When a task names
no cluster, the AI agent runs `kb clusters list -o json`: if exactly one
cluster is `connected` it uses that one and says so in its report; otherwise
it stops and reports the names. A `disconnected` cluster cannot be used: every
command on it exits 14. `kb clusters use` writes the config file, so with a
token it is refused and tells you to use `--cluster` instead. When `--cluster`
is given twice, the last one wins.

## Find out what it may do

```bash
kb whoami -o json
```

```json
{
  "email": "deploy-bot@example.com",
  "name": "Deploy bot",
  "sign_in": "token",
  "roles": [
    "viewer",
    "developer"
  ],
  "default_role": false,
  "access": [
    {
      "cluster": "prod-us-east",
      "namespaces": [
        "team-a"
      ],
      "level": "read-write"
    },
    {
      "cluster": "*",
      "namespaces": [
        "*"
      ],
      "level": "read-only"
    }
  ],
  "token_expires_at": "2026-12-31T21:18:51Z"
}
```

`access` is a summary of the kbridge policy: `read-write` means some rule
there may write, not that every resource may be written, and the namespaces
of several roles on one cluster are merged. `kb auth can-i` answers for the
cluster's own RBAC only, and kbridge can still refuse the command (exit 12).
A command must pass both. When in doubt, run it once: a refusal changes
nothing and is recorded. To ask the cluster:

```bash
kb auth can-i delete pods -n team-a --cluster staging
# yes
```

`kb auth can-i` prints `no` and exits 1 when the answer is no. It checks the
cluster's RBAC only; the kbridge policy can still refuse the command.

`kb clusters list`, `kb status`, `kb whoami`, and the `kb admin` list commands
take `-o json`. kubectl commands take kubectl's own `-o json`. On a one-shot
command stdout holds only kubectl's stdout; its warnings and errors
(`No resources found`, a deprecation warning, `Error from server`) are on
stderr, so `kb get pods -n team-a -o json | jq` parses. On a stream
(`logs -f`, `get -w`) the two arrive mixed on stdout.

## When kbridge stops a command

The exit code says who stopped the command. 0 is success. 10 to 16 mean
kbridge stopped it. Any other code is the command's own: kubectl's, or the
remote command's under `kb exec`.

| Exit | `kind` | What happened | What the AI agent should do |
|---|---|---|---|
| 10 | `usage` | `kb` itself was called wrong, a setting is missing or invalid (a `KBRIDGE_URL` that is malformed or reaches no kbridge API), or a step on its own machine failed (an editor that fails, a manifest file that cannot be read) | fix the command or the setting; do not retry it unchanged |
| 11 | `unauthenticated` | no token, an empty `KBRIDGE_TOKEN`, or the token is wrong, expired or revoked | stop; a person must give it a new token |
| 12 | `denied` | the kbridge policy does not allow a resource or namespace the command names, or an object of its manifest | do not retry; report the message to a person, or remove the objects it lists from the manifest |
| 13 | `refused` | a rule kbridge applies to everyone: a command or flag kubectl v1.31 does not have, a protected namespace, a blocked flag or verb, a manifest kbridge cannot read one way only | do not retry unchanged; no role change unblocks it. Fix what the message names (a spelling, a manifest line, a flag) or report it |
| 14 | `cluster_unavailable` | the cluster is unknown (`"retryable":false`: check the name with `kb clusters list`), or its connector is not connected | retry later, or fix the cluster name |
| 15 | `timeout` | the command ran out of time | retry once; if it times out again, report it |
| 16 | `unavailable` | the control plane cannot be reached or failed, or its certificate is not trusted (`"retryable":false`, the message names `SSL_CERT_FILE`) | retry later when `retryable` is true; otherwise report it |

Set `KBRIDGE_ERROR_FORMAT=json` and a failure kbridge produced is one JSON
object, the last line on stderr. Warning lines (a plain-http URL, `-t`
without a terminal, an unreadable config file) may come before it:

```bash
KBRIDGE_ERROR_FORMAT=json kb delete pod x -n default
# {"error":{"kind":"denied","message":"permission denied: delete pods in namespace \"default\" on cluster \"staging\" is not allowed for deploy-bot@example.com; ask a kbridge admin to extend your role","retryable":false}}
echo $?
# 12
```

A command that ran and failed prints kubectl's stderr unchanged and no JSON
object, so a JSON error means kbridge stopped it:

```bash
KBRIDGE_ERROR_FORMAT=json kb get pod nosuch -n team-a
# Error from server (NotFound): pods "nosuch" not found
echo $?
# 1
```

Without the variable the same failure is one `Error: <message>` line; the exit
codes are the same either way. Read `kind`, never the message text: the
messages are written for people and may change.

Some things an AI agent tends to type are refused for everyone, whatever
its role: a mistyped command or a flag kubectl v1.31 does not have (the
message suggests the spelling), `--raw` (name the object with a kubectl
command instead), `create token` (kbridge never hands out a cluster
credential), the `edit` verb, `apply edit-last-applied` and `--edit` (use
`kb apply -f -`), and `port-forward` other than as `kb port-forward`. Write
`-n` before `--`, since after it nothing is a flag.
[rbac.md](rbac.md#refused-for-everyone) has the full list.

A manifest is checked object by object, each as its own kind: a role on
deployments can apply a Deployment, and a manifest with one object the role
does not cover is refused whole (exit 12), naming each such object; nothing
is applied.

Other messages you will see:

```text
{"error":{"kind":"refused","message":"namespace \"kbridge\" is reserved for the kbridge connector","retryable":false}}
{"error":{"kind":"refused","message":"flag --kubeconfig is not allowed: kbridge manages the cluster connection","retryable":false}}
{"error":{"kind":"refused","message":"flag --raw is not allowed: it sends a request to any API path, past kbridge's policy; use the kubectl command for the object instead, such as 'kb get pods -n <namespace>'","retryable":false}}
{"error":{"kind":"refused","message":"the manifest in dup.yaml, line 5: the key \"name\" twice in one mapping; YAML forbids duplicate keys, remove one","retryable":false}}
{"error":{"kind":"refused","message":"unknown flag --frob for kubectl get: kbridge passes on only the flags kubectl v1.31 has; its flags are listed at https://kubernetes.io/docs/reference/kubectl/generated/kubectl_get/","retryable":false}}
{"error":{"kind":"denied","message":"permission denied: the manifest has objects the role of deploy-bot@example.com does not cover on cluster \"staging\": apply secrets in namespace \"team-a\"; nothing was applied: remove these objects from the manifest, or ask a kbridge admin to extend your role","retryable":false}}
{"error":{"kind":"cluster_unavailable","message":"cluster \"nope\" not found: run 'kb clusters list' to see the clusters","retryable":false}}
{"error":{"kind":"timeout","message":"command execution timed out","retryable":true}}
{"error":{"kind":"unauthenticated","message":"the token from the environment was refused: invalid or expired token; set a new user token in KBRIDGE_TOKEN","retryable":false}}
```

### Limits to know

- **Kinds are reliable for one-shot commands.** On a stream (`kb logs -f`,
  `kb get -w`, `kb exec -i`/`-it`, `kb port-forward`), a refusal or timeout
  that happens in the connector looks like the command's own failure:
  kubectl's exit code and message, no JSON error. For example
  `kb get secrets -A -w` prints
  `Error from server (Forbidden): reading secrets across all namespaces is not allowed through kbridge (get secrets)`
  and exits 1. Failures the control plane sees itself (not signed in, policy
  denial, a protected namespace, cluster unavailable) are classified on
  streams too.
- **Exit codes 10 to 16 can collide** with a remote command's own exit code
  under `kb exec`: `kb exec web -- sh -c 'exit 12'` exits 12. Use the JSON
  error as the signal there.
- **A one-shot command that times out or is refused returns only the error.**
  Output kubectl printed before that is not returned. Raising
  `KBRIDGE_TIMEOUT` does not get a hung command through; run it with
  `kb exec -i` instead.
- **A pipe hides `kb`'s exit code**: in `kb describe pod x | tail` the shell
  reports `tail`'s. Use `set -o pipefail`, or redirect to a file.
- **Copy a file out with `kb exec -i`**, which streams byte for byte:
  `kb exec -i web -- cat /data/dump > dump`. A large file can stop with
  `Error: canceled` (exit 16), never a silently short file. It is reliable
  only for small files, up to around 5 MB. For a larger one, compress it in
  the pod first, `kb exec -i web -- gzip -c /data/dump > dump.gz`, or copy it
  in pieces, and always compare `kb exec web -- sha256sum` of the file with
  the copy. A one-shot command (no `-i`) returns at most 3 MiB of output: one
  that prints more is stopped at once and refused (exit 13, `output is larger
  than 3 MiB for a one-shot command`); use `-i`, or narrow the query.
- **`KBRIDGE_TIMEOUT`** (a duration from `1s` to `5m`, default `5m`) bounds
  one-shot commands only, the wait for a free slot included. Streams have no
  deadline. A cluster runs at most 4 one-shot commands at once, from all users
  together, so run anything slow in a pod with `kb exec -i`; a command that
  finds no free slot within its `KBRIDGE_TIMEOUT` exits 15 with
  `the cluster is busy`. A kubectl verb cannot use `kb exec -i`: give
  `kb rollout status` and `kb wait` a `--timeout` of 60s or less, for example
  `kb rollout status deploy/web -n team-a --timeout=60s`. A cluster runs four
  ordinary commands at a time, and a command that waits holds one of them for
  up to 5 minutes. If it times out, report the state and stop, or check again
  later; never leave it waiting.
  Killing `kb` stops its command on the connector, or drops it if it has not
  started yet, but not a process that command started in a container:
  `kb exec web -- sleep 600` leaves `sleep` running after a timeout or a kill.
  A one-shot `kb` writes nothing until its command ends, so a reader that
  goes away (a closed pipe) is noticed only then. See
  [cli.md](cli.md#running-commands).

### No terminal

`kb` never waits for input that cannot arrive:

- `kb edit` needs a terminal. Without one it exits 10: change the manifest and
  run `kb apply -f -`.
- `kb exec -it` with no terminal on stdin prints
  `warning: no terminal on stdin, running without -t` and runs as `kb exec -i`.
- `kb login` with no terminal and no input fails at once (exit 10) instead of
  prompting.

## Rotate and revoke

A user token always expires, so rotate it before then:
`kb admin users token rotate deploy-bot@example.com` issues a new one and keeps
the old one working for a grace period, 24 hours by default, so the AI agent
does not stop while you deploy the new token.
`kb admin users token revoke deploy-bot@example.com` ends every token of the
account at once, and the AI agent's next command exits 11. Revoking a token
or deleting the user does not close sessions and streams already open
(`kb logs -f`, `kb exec -i`, `kb port-forward`): they end on their own.
[User-Token Rotation](operations.md#user-token-rotation) has the options, the
output and the console's buttons.

## User tokens and connector tokens

A user token (`kbu_…`) signs in a user. A connector token (`kbc_…`) connects a
cluster. Neither works in the other's place:

- `kb` with a connector token in `KBRIDGE_TOKEN` exits 11 before it sends
  anything:
  `Error: this is a connector token: it connects a cluster and cannot be used to sign in`.
- The API answers a connector token with `401`
  `{"error":"this is a connector token: it connects a cluster and cannot be used to sign in","kind":"unauthenticated"}`,
  and `kb` shows that message: with a token from the environment, a `401`
  always carries the API's own words, never advice to run `kb login`.
- A connector started with a user token is refused at registration:
  `registration rejected: this is a user token: it signs in a user and cannot connect a cluster`.

A token user cannot use the admin console or `kb admin`, sign in with a
password, or create tokens. `KBRIDGE_TOKEN` is for user tokens: a password
user's session access token also signs in there, but expires within the
hour and is never refreshed, so it is not supported for unattended use.

## What an AI agent must never do

- Ask for a kubeconfig, or use any cluster credential other than its token.
  kbridge exists so that it never holds one.
- Retry a `denied` or `refused` command, or try variations of it to get
  around the refusal. Report the message to a person instead. Doing what the
  message itself says (fix the spelling it suggests, fix the manifest at the
  line it names, remove the objects it lists) is a correction, not a retry.
- Loop on `unauthenticated`: a person must act.
- Put its token on a command line, in a file others can read, or in its
  output.

## Give these instructions to your AI agent

[kb-agent-instructions.md](assets/kb-agent-instructions.md) is a short text
written to the AI agent. Put it in the AI agent's context, with the two
variables in its environment, and it has what it needs: how to pick a
cluster, how to find out what it may do, and what to do when kbridge stops a
command.

## Settings

Every setting `kb` reads from the environment, highest precedence first: the
`--cluster` flag, then these variables, then the config file.

| Variable | Meaning |
|---|---|
| `KBRIDGE_URL` | control plane URL |
| `KBRIDGE_TOKEN` | user token; with it `kb` reads and writes no config file |
| `KBRIDGE_TOKEN_FILE` | file holding the user token, instead of `KBRIDGE_TOKEN` |
| `KBRIDGE_CLUSTER` | cluster for every command; `--cluster` wins |
| `KBRIDGE_CLI_CONFIG` | config file path, instead of `~/.kbridge/config.yaml` |
| `KBRIDGE_TIMEOUT` | one-shot command timeout, `1s` to `5m` |
| `KBRIDGE_ERROR_FORMAT` | `json` for the JSON error; unset for text |

See the [CLI reference](cli.md) and [configuration](configuration.md#cli-kbridgeconfigyaml).
