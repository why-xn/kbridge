# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.4.0-alpha.1] - 2026-12-01

The in-cluster component is now the **connector**, AI agents and CI jobs run
`kb` with a user token, failures kbridge produces have their own exit codes,
and the policy checks every object a command names. A 0.3.1 agent cannot
connect to this control plane: follow
[Upgrading from 0.3.1-alpha.1](#upgrading-from-031-alpha1).

### Added

#### AI agents and CI

- **AI agents and CI jobs run `kb` with a user token.** A token user is an
  ordinary kbridge user (same roles, policy check, impersonation and audit)
  that signs in with a user token (`kbu_…`) instead of a password. With
  `KBRIDGE_URL` and `KBRIDGE_TOKEN` (or `KBRIDGE_TOKEN_FILE`) set, `kb` needs
  no `kb login`, asks nothing, and reads and writes no config file. See
  [docs/agents.md](docs/agents.md), and
  [kb-agent-instructions.md](docs/assets/kb-agent-instructions.md) for a text
  to give the AI agent.
- **Token users and their tokens.** `kb admin users create --token
  [--expires-in-days N]`, `kb admin users token rotate <email> [--grace 24h]
  [--expires-in-days N]` and `kb admin users token revoke <email>`. A token
  expires after 1 to 365 days (30 by default); rotation keeps the old token
  working for the grace period (0 to 168 hours, 24 by default), never past its
  own expiry; revoke ends every token of the account at once. `kb admin users
  list` gains a `SIGN-IN` column. API: `token` and `expires_in_days` on
  `POST /api/v1/admin/users`, `POST` and `DELETE
  /api/v1/admin/users/{id}/token`, and `sign_in` and the `token_*` fields on
  `GET /api/v1/admin/users`. See [docs/api.md](docs/api.md#admin--users).
- **Exit codes and a JSON error for failures kbridge produced**: 10 `usage`,
  11 `unauthenticated`, 12 `denied`, 13 `refused`, 14 `cluster_unavailable`,
  15 `timeout`, 16 `unavailable`. `KBRIDGE_ERROR_FORMAT=json` prints the
  failure as one JSON object on stderr. A command that ran and failed keeps
  kubectl's or the remote command's own exit code. API error bodies, and the
  new `X-Kbridge-Error-Kind` stream trailer, carry the same `kind`. See
  [docs/cli.md](docs/cli.md#exit-codes).
- **`--cluster` and `KBRIDGE_CLUSTER`** pick the cluster per command or per
  shell, so parallel runs need no `kb clusters use`.
- **`KBRIDGE_TIMEOUT`** (`1s` to `5m`) bounds one-shot commands.
- **`KBRIDGE_CLI_CONFIG`** points `kb` at another config file. It is not
  `KBRIDGE_CONFIG`, which the control plane and connector read for their own
  file, so `kb login` never writes a session into a server's config.
- **`kb whoami`** shows the account, how it signs in, its roles and what they
  allow, from the new `GET /api/v1/me`.
- **`-o json`** on `kb clusters list`, `kb status`, `kb whoami`,
  `kb admin users list` and `create`, `kb admin users token rotate`,
  `kb admin connector-tokens list`, `kb admin audit` and `kb admin rbac status`.

#### Console

- **The console manages users and tokens.** The Users screen creates a person
  or an AI agent, rotates and revokes user tokens and deletes users; the
  Connector Tokens screen creates and revokes connector tokens. A new token is
  shown once, in a dialog that opens as soon as the token is created and stays
  until the admin closes it, also when the list fails to reload or the session
  ends. See [docs/console.md](docs/console.md).
  - A cluster waiting for its connector, and the token dialog, show the
    namespace, Secret and `helm install … --set controlPlane.existingSecret`
    commands to copy; for a cluster that already had a token the dialog shows
    how to replace it.
  - A user token expiring within 7 days is flagged, Rotate warns when it ends
    a token still in its grace, and a token typed as the password is never
    sent.
  - A cluster disconnected by a revoked token says `token revoked`, and
    tables drop columns on narrow windows.
- **A Roles screen** shows each role in the loaded policy, from the new
  `GET /api/v1/admin/policy`.

#### Commands and API

- **Binary one-shot output arrives byte for byte.** `kb exec web -- cat
  file.gz > file.gz` used to come back altered (every byte that is not UTF-8
  replaced); the response gains an optional `output_bytes` with the raw
  stdout when it is not UTF-8, which `kb` prints. See
  [docs/api.md](docs/api.md#post-apiv1clustersnameexec).
- **One-shot output is capped at 3 MiB, and more is refused at once.** Output
  over 4 MiB used to be lost: the connector could not send its result, and
  `kb` waited the whole timeout and exited 15. Now the connector kills a
  one-shot command at its 3 MiB of stdout and stderr and `kb` exits 13
  (`refused`): `output is larger than 3 MiB for a one-shot command; narrow the query, or
  to copy a file run 'kb exec -i POD -- cat FILE > FILE' and check it with 'kb
  exec POD -- sha256sum FILE'`. The `kb cp` refusal says to copy with
  `kb exec -i` too. A very large file can stop with `Error:
  canceled` (exit 16): retry, compress or split it, and compare checksums. See
  [docs/cli.md](docs/cli.md#running-commands).
- **`stderr` in the one-shot response.** `POST /api/v1/clusters/{name}/exec`
  returns kubectl's stderr in a new optional `stderr` field; `output` holds
  its stdout only. See [docs/api.md](docs/api.md#post-apiv1clustersnameexec).
- **`kb port-forward --address`** binds the given addresses (IP addresses or
  `localhost`, comma separated) on your machine. See
  [docs/cli.md](docs/cli.md#kb-port-forward-pod-localremote-).
- **Admin actions are logged** by the control plane, with the admin who did
  them: users created and deleted, user tokens created, rotated and revoked,
  and connector tokens created and revoked. A token is named only by its
  prefix. See [docs/security.md](docs/security.md).

### Changed

#### Renamed: agent is now connector

- **The in-cluster component is now the connector.** The binary, image and
  chart are `kbridge-connector`, the command is `kb admin connector-tokens`,
  the API is `/api/v1/admin/connector-tokens`, and the console screen is
  Connector Tokens. New connector tokens start with `kbc_`. The control plane
  renames its token table on first start and keeps every token.
  [Upgrading](#upgrading-from-031-alpha1) lists every old name.

#### Exit codes and messages

- **A one-shot command that times out exits 15**, and is audited as
  `timeout`, whether the connector killed it or never answered. It used to
  exit 1 and was audited as `failed`. kubectl's output from before the timeout
  is not returned.
- **A refusal by the connector's loopback proxy is a refusal.** A one-shot
  command into a protected namespace, a cluster-wide secrets read, the node
  proxy or `create token` now prints `Error: <reason>` and exits 13; it used
  to print kubectl's `Error from server (Forbidden)` and exit 1. Inside a
  stream it still looks like kubectl's own failure.
- **A local error in `kb` exits 10**, not 1.
- **A command whose connector went away mid-command exits 14**
  (`cluster_unavailable`), with `Error: connector disconnected` or its JSON
  object: a one-shot command, a stream, an interactive `kb exec` or
  `kb attach`, and `kb port-forward` alike. An interactive session cut
  without an exit status exits 16 (`unavailable`); it used to exit 0.
- **Setup mistakes are not reported as outages.**
  - The control plane URL (`KBRIDGE_URL`, the config file, the `kb login`
    prompt) loses trailing slashes. One without `http://` or `https://` is a
    usage error (exit 10) naming where it came from.
  - A URL that answers `404 page not found` (a wrong path), or with a web
    page, is exit 10 saying "the control plane URL ... is probably wrong",
    where it used to be exit 16 or a false `cluster not found`. `https://` to
    a control plane that speaks plain http exits 10 and says to use
    `http://`.
  - An unknown cluster, in `kb clusters use` too (which used to exit 10), is
    exit 14 `cluster_unavailable` with `"retryable":false`; a disconnected one
    stays retryable.
  - A certificate `kb` does not trust is exit 16 with `"retryable":false`,
    naming `SSL_CERT_FILE`.
  - Reaching the control plane gives up after `KBRIDGE_TIMEOUT` (10 s at most)
    as exit 16, not 15 after 30 s.
  - A manifest URL `kb apply -f` cannot fetch exits 10 with
    `reading manifest <url>: ...` instead of blaming the control plane as a
    retryable 16.
  - `KBRIDGE_TOKEN` or `KBRIDGE_TOKEN_FILE` set but empty is exit 11 naming
    the variable, and no longer falls back to `kb login` or creates
    `~/.kbridge`. `kb login` prompts on stderr and creates `~/.kbridge` only
    when it saves a session, so a login with no terminal and no input leaves
    nothing.
- **A refused `KBRIDGE_TOKEN` shows the API's message.** With a token from the
  environment, a `401` says the token was refused, with the API's reason (a
  connector token, or an invalid or expired token), and to set a new user
  token in `KBRIDGE_TOKEN`. It used to say to run `kb login`, which does not
  apply. Still exit 11, `unauthenticated`.
- **An unknown command is refused with a "did you mean"**: `kb logn` says
  `did you mean "kb login" or "kb logs"?` (exit 13). It used to be sent to
  kubectl and denied with "ask a kbridge admin to extend your role". `kb`
  refuses locally, before it reads a file or sends anything, what the control
  plane would refuse.
- **An unknown flag says what was probably meant and where the flags are
  listed**: `did you mean --namespace?` for a near miss, and the kubectl
  reference page of the command, instead of `kubectl get --help`, which an
  AI agent with only `kb` cannot run. `kb port-forward --help`,
  `kb attach --help` and `kb exec --help` show kb's own forms, and
  `kb --help` lists the exit codes and links the agents page.
- **A manifest error names the file and its real line**
  (`the manifest in dup.yaml, line 5: …`); it used to say stdin and give a
  line one too high.
- **A port-forward kubectl cannot open says why**: a missing pod ends with
  kubectl's `Error from server (NotFound): pods "nope" not found` after
  `did not establish all ports`, where it used to give no reason.
- **Every API error carries `kind`**, the auth endpoints' 400s and 403s, the
  admin endpoints and `/api/v1/me` included, and a body that cannot be read
  says what is wrong with it (`invalid request: cluster_name is required`)
  instead of a bare `invalid request`. `POST /api/v1/admin/users/{id}/token`
  takes no body for its defaults. See [docs/api.md](docs/api.md).
- **Clearer refusals**: an admin call by anyone else says
  `only the kbridge admin account can do this: sign in as it (auth.admin_email) with its password`;
  a wrong current password on change-password is `401` `unauthenticated`
  `the current password is wrong: nothing was changed`; `GET
  /api/v1/admin/clusters` adds `token_revoked`; a 0.3.1 agent that dials the
  control plane is logged with what to do.
- **Control characters are escaped** as `\xNN` in every error message `kb`
  prints and in `kb admin audit` cells (tab and newline too there).

#### How kbridge reads a command

- **kbridge reads a command line as kubectl v1.31 does**, with kubectl's own
  tables of commands and of each command's flags. A flag kubectl v1.31 does
  not have for that command is refused (exit 13) wherever it is written,
  naming the flag. The rule that an unknown flag before the resource needs a
  `*` role, and its `(write flags as --flag=value or put them after the
  resource)` advice, are gone; boolean flags before the resource work, and a
  value flag takes the next word as kubectl does. `-v N` is read as the log
  level wherever it is written. See [docs/rbac.md](docs/rbac.md#flags).
- **The policy knows kubectl's resource names.** A role's `resources` and the
  command's resource are both read by the resource's plural, so a role that
  lists `deployments` now admits `kb get deploy`, `kb get deployment` and
  `kb get Deployment`, and one that lists `deploy` or `po` keeps working and
  admits the other spellings. A `*` pattern is matched against the plural:
  `deploy*` matches, `sv*` no longer matches `svc`. Custom resources, dotted
  names such as `deployments.apps`, and `all` still match only as written.
  `kb get pods,svc` checks pods and services. Denials name the plural. The
  policy file, `kb whoami` and the console show the rules as written. See
  [docs/rbac.md](docs/rbac.md#resource-names).
- **Every object of a manifest is checked as its own kind**: the command's
  verb, the object's resource and its namespace. A role on deployments can now
  `kb apply -f deploy.yaml`, which used to need `resources: ["*"]`. If one
  object is not covered, nothing is applied: one denial (exit 12) names each
  such object and ends `nothing was applied: remove these objects from the
  manifest, or ask a kbridge admin to extend your role` (`nothing was
  deleted` for `delete`, only the advice for a read). A custom kind matches
  a rule that lists its lower-cased kind or plural, with or without the
  group; a cluster-scoped kind is checked in the command's namespace, as
  `get nodes` is. `kb edit` needs `get` and `apply` on the kind. See
  [docs/rbac.md](docs/rbac.md#manifests--f).
- **kubectl receives kbridge's copy of a manifest.** A manifest sent with
  `-f -` (or `kb apply -f file`) reaches kubectl as kbridge's own YAML, one
  document per object, with each value written as you wrote it. Comments are
  not forwarded, and a `List` arrives as its items. A manifest with a
  duplicate key, with an explicit YAML tag (`!!str`, `!!binary`, the bare
  `!`, a `%TAG` directive), written in UTF-16, or that does not parse to the
  end, is refused (exit 13) with the line to fix. JSON's `\/` escape is read
  as `/`.
- **`-f` is uploaded only where kubectl reads it as `--filename`**, before a
  real `--`: in `kb exec web -- tail -f app.log` the words reach the
  container untouched and no local file is read. `-fFILE`, `-f=FILE` and
  `-Rf DIR` are uploaded. `-h`, `-k` and `-w` after `--` belong to the
  container command too.
- **The policy reads past a subcommand**, and the policy verb is still the
  verb (`rollout`, `set`), not the subcommand. These used to be checked
  against the subcommand or the name (`status`, `image`, `node-1`), which only
  `resources: ["*"]` admitted; an unknown subcommand still needs `*`. Now:
  - `rollout status|restart|undo|history|pause|resume` and
    `set image|env|resources|selector|serviceaccount|subject` check the
    resource after the subcommand; `set env --resolve` also checks secrets and
    configmaps;
  - `top pod|node` checks pods or nodes, `certificate approve|deny` checks
    certificatesigningrequests, `cordon` and `uncordon` check nodes, and
    `drain` checks nodes and pods in every namespace (`*`);
  - `run` checks pods (and services with `--expose`), `debug` checks pods
    (and the type of `debug TYPE/NAME`), `expose` also services and
    `autoscale` also horizontalpodautoscalers;
  - `auth reconcile` is checked as `apply` on the objects of its manifest.

  See [docs/rbac.md](docs/rbac.md#verbs-that-act-on-other-objects).
- **Orientation commands work for anyone with a role on the cluster.**
  `version`, `api-resources`, `api-versions`, `explain`, `auth can-i` and
  `auth whoami` name no object, so any role with a rule on the cluster admits
  them in any namespace; the default `viewer` used to be denied all but the
  `auth` ones. A user with no role on the cluster is told so, not denied
  `version in namespace "default"`. A denied dotted name
  (`deployments.apps`) whose plain name is allowed says to try the plain
  name. See [docs/rbac.md](docs/rbac.md#how-a-kubectl-command-maps-to-a-request).
- **`kb whoami` and the console show the default `viewer` as `read-only`.**
  The `auth` verb counts as reading now that `auth reconcile` is checked as
  `apply`; it used to show every role that lists `auth` as `read-write`.
- **A reserved namespace is refused for everyone before the policy**: exit 13
  `namespace "kbridge" is reserved for the kbridge connector`, on one-shot
  commands, streams, exec and port-forward, a manifest object's namespace
  included. A non-admin used to get exit 12 and "ask a kbridge admin to
  extend your role", which no role can do. The connector reports the
  namespaces at registration; an older connector's own refusal still applies.
- **The raw `edit` verb, `apply edit-last-applied` and `--edit` are
  refused** with a pointer to `kb edit`, which is unchanged. `--edit=false`
  is still accepted.

#### Commands, streams and sessions

- **kubectl's stderr is on `kb`'s stderr** for one-shot commands, so
  `kb get -o json | jq` parses whatever kubectl warns. `kb edit` keeps
  warnings out of the editor's buffer. Streams (`logs -f`, `get -w`) still
  carry both on stdout.
- **A one-shot command stops when its client goes away, and one user's slow
  command no longer holds everyone's.**
  - When `kb` is stopped or killed, the control plane tells the connector (a
    `CancelStream` naming the command), which kills its kubectl; the attempt
    is audited as `canceled`. A process the command started in a container
    still keeps running.
  - The connector runs up to 4 one-shot commands at once instead of one: a
    killed `kb exec ... -- tail -f /dev/null` used to hold every user's
    one-shot commands on that cluster for 5 minutes.
  - A command waits for a free slot in the control plane, which hands a
    connector no more than 4 at once. One whose client goes away or whose
    timeout passes while it waits is dropped and never starts, and a caller
    that gets no slot within its `KBRIDGE_TIMEOUT` exits 15 with
    `the cluster is busy: ...` at that timeout. The connector also drops a
    command it was handed whose cancel or timeout comes before a slot is free.
  - A connector before v0.4.0 ignores the cancel and still runs one at a
    time.

  See [docs/cli.md](docs/cli.md#running-commands).
- **A connector told to stop no longer drops a command it was being handed.**
  A command the connector was fetching as it got SIGTERM (the old pod of a
  rollout) was already marked running by the control plane but never ran, so
  its caller waited for the connector to go away; the connector now finishes
  the fetch and runs the command before it exits.
- **`port-forward` runs only as `kb port-forward`.** `-n` works before or
  after the verb in any spelling; any other flag, or a line without a pod and
  a port, is a usage error (exit 10) with the form it runs. The control plane
  refuses `port-forward` on `/exec` and `/stream`.
- **`kb attach` runs only as `kb attach -i POD`** (or `-it`), on the
  interactive path, with `-n` and `-c` and no command. Without `-i` it went
  the one-shot path, never ended, and held every user's one-shot commands on
  that cluster for 5 minutes. The control plane refuses `attach` on `/exec`
  and `/stream` (exit 13, with `kb logs -f POD` to watch the output), and
  `/exec/attach` takes `verb=attach`. See
  [docs/cli.md](docs/cli.md#running-commands).
- **Interactive `kb exec` reads `-n` and `-c` as kubectl does**, before or
  after the verb (`kb -n team exec -it web -- sh`, `-itn team`). A flag the
  interactive path does not carry, or a missing command after `--`, is a
  usage error (exit 10) with the form it runs, instead of being dropped or
  sent as a raw 400.
- **`kb edit` needs a terminal**, and says to use `kb apply -f -` without one.
  `kb exec -it` with no terminal on stdin runs as `-i` with a warning, and
  `kb login` with no terminal and no input fails at once.

#### Sign-in, accounts and audit

- **`kb login` stores the control plane URL it signed in to**, and a stored
  session is sent only to that control plane: with `KBRIDGE_URL` set to
  another one, `kb` reports not signed in.
- **`kb logout` revokes the session where it was issued**, the URL in the
  config file, also when `KBRIDGE_URL` names another control plane. It used
  to clear the local copy and leave the refresh token valid on the server.
- **`kb` warns before sending a token or session over plain http** to a host
  that is not loopback: one `warning:` line on stderr; the command still
  runs.
- **The seeded admin and the last active admin cannot be deleted or
  disabled**: `409` with what to do instead. Either used to lock every admin
  out.
- **Emails are stored lower-cased and compared ignoring case**, at sign-in,
  user creation and in policy `bindings` subjects; a second account that
  differs only by case is refused. The audit `user` and `namespace` filters
  ignore case. A malformed email or an all-space password is a `400` with
  the rule, and a new cluster name must be a DNS label.
- **Silently ignored admin input is refused**: `--expires-in-days 0` for a
  user token (it meant 30) and `--expires-in-days` without `--token` (it
  meant nothing) exit 10; `kb admin audit --limit` below 1 exits 10, and an
  unknown `--status` (or `status=` on `GET /api/v1/admin/audit`) is a 400
  naming the valid ones instead of an empty list; an email longer than 254
  characters is a 400.
- **A command kbridge refuses for everyone is audited `refused`**, as its
  `kind` says, instead of `denied`, which now means only the policy said no
  (and is what the users page counts). `kb admin audit --status refused` and
  the console's Refused tab filter them. An interactive session's row shows
  the kubectl line as it ran (`attach -i web -c app`), flags included.

#### Configuration and charts

- **The control plane reads its config file strictly**: an unknown or
  misspelt key stops it at start, naming the key and its line, instead of
  being dropped. It also refuses `database.driver` other than `sqlite`, an
  empty `database.path`, a negative `streams.max_concurrent` or
  `audit.retention_days`, a non-positive `audit.cleanup_interval`, and an
  `auth.refresh_token_expiry` shorter than `auth.access_token_expiry`; a
  database it cannot open names the path. See
  [docs/configuration.md](docs/configuration.md).
- **The connector reads its config file strictly too**: an unknown or
  misspelt key stops it at start, naming the key and its line. It refuses a
  `control_plane.url` that is not `host:port`, and with no token it names
  `KBRIDGE_CONNECTOR_TOKEN`, not `CONNECTOR_TOKEN`.
- **The connector chart requires a token.** `controlPlane.token` defaults to
  empty instead of `change-me`, and the chart refuses to render without it
  or `controlPlane.existingSecret`, saying how to create one; an install
  without a token used to render and then fail registration. The values
  `cluster.kubernetesVersion`, `nodeCount`, `region` and `provider`, which
  the connector never read and now would refuse, are gone.
- **The control plane chart refuses `replicaCount` above 1** (SQLite allows
  one writer; two replicas split the connectors and failed commands at
  random), and **keeps the data volume on `helm uninstall`**
  (`helm.sh/resource-policy: keep`). See
  [docs/operations.md](docs/operations.md#uninstall).
- **`/api/v1/clusters/{name}/stream`, `/api/v1/auth/logout` and
  `/api/v1/auth/change-password` take at most 1 MiB**, as `/exec` does;
  `/stream` also ignores `stdin`: a stream gives kubectl none.

### Security

- **User tokens and connector tokens never cross.** The API, by lookup, refuses a
  connector token as a sign-in, `kb` refuses one in `KBRIDGE_TOKEN` before
  sending anything, and a connector's registration refuses a user token; each
  refusal says which kind of token it saw. A token user cannot sign in with a
  password, refresh a session, change a password, use the console or
  `/api/v1/admin/*`, or create tokens. Every bad user token gets the same
  `401`, and only its prefix is logged, and only for a value shaped like a
  kbridge token: a free-text bootstrap token or a pasted password is logged
  with no part of it. See
  [docs/security.md](docs/security.md#user-tokens-for-ai-agents-and-ci).
- **A password needs at least 12 characters**, enforced by the API wherever
  it sets one: creating a user, `PUT /api/v1/admin/users/{id}` and
  change-password. An empty or shorter one is a `400`. The bootstrap
  `admin_password` still only gets a startup warning below 8 characters.
- **`POST /api/v1/admin/connector-tokens` refuses a negative `expires_in_days`**,
  which used to mean a token that never expires, and one above 3650, which
  could overflow into a token born expired. `kb` now sends any non-zero
  `--expires-in-days` (connector-token create, user create, token rotate), so a
  negative value is refused instead of silently meaning "never" or the
  default.

#### What v0.3.0-alpha.1 and v0.3.1-alpha.1 were exposed to

In each case below a user could get past kbridge's own policy check. The
cluster's own RBAC still applied, because every command runs as the user.
Each is fixed in this release.

- **Words after `--`.** kubectl reads them as resources for every verb but
  `exec`, `attach`, `run` and `debug`, and kbridge did not check them:
  `get pod/a -- secret/db` printed the secret and `delete pod/a --
  secret/db` deleted it. They are checked now; no flag after `--` is read.
- **`--raw` and `create token`.** `get --raw`, any verb's `--raw`, reached any
  API path whatever the namespace, and `create token` returned a service
  account token, a cluster credential. Both are refused now, for everyone.
- **`cluster-info dump`** reads objects and logs across namespaces but was
  checked against one namespace. It is now checked against every namespace
  (`*`), so only a role on every namespace and every resource may run it
  (`admin` in the default policy); anyone else is denied. Plain
  `cluster-info` is unchanged.
- **Flags before the verb were not read**: in `kb -n kube-system delete pods
  x` the policy checked the verb `-n` and not the namespace kubectl ran in.
  The verb is now the first word that is not a flag, and flags before it
  count.
- **A value flag could move the namespace.** A value flag kbridge did not know
  could take `-n` as its value: `create rolebinding --field-manager -n team-a`
  was checked in `team-a` while kubectl ran it in the namespace before. It is
  now checked where kubectl runs it.
- **`port-forward` on the one-shot path.** `port-forward` with a flag `kb` did
  not read, `--address 0.0.0.0` among them, fell through to the one-shot
  path, where kubectl listened on the connector pod until the timeout: a
  tunnel into the target, made as the user, open to any pod that could reach
  the connector. The control plane refuses `port-forward` there now, and `kb`
  never sends one there.
- **Manifest kinds were not checked.** Manifest objects were checked only for
  their namespace, against no resource: a role with `resources: ["*"]` in
  `team-a` could apply a Secret, a Role or a Namespace object there as freely
  as a Deployment. Each object is now checked as its own kind.
- **`auth reconcile`** was checked under its subcommand word, so any role with
  the `auth` verb and `resources: ["*"]` (the default `viewer`) passed
  kbridge's check for writing RBAC. It is now checked as the verb `apply` on
  each object of its manifest, so the default `viewer` is denied by kbridge
  (exit 12), and only a role that may `apply` those kinds (Roles,
  RoleBindings, …) in their namespaces passes. `auth can-i` and `auth whoami`
  only ask, and stay under `auth`.
- **Raw control characters in `kb admin audit`.** It printed other users'
  command text raw: an escape sequence in a command could write to the
  admin's clipboard, hide a row, or forge one with a newline. Control
  characters are now escaped.
- **Sessions outlived their account.** A session JWT kept passing kbridge's
  check until it expired: a deleted or disabled user ran commands for up to
  an hour, and after a database restore an admin token for an account that no
  longer existed still reached the admin API. Every session request now reads
  its account, and a refresh for a disabled account is refused. Sessions and
  streams already open end on their own.
- **Stdin manifests could move the namespace kubectl acted in.** kubectl
  received the client's manifest bytes, and kbridge's parser and kubectl's
  could disagree, so kubectl could act in a namespace that was never checked:
  through `items` on a non-List kind, a duplicate `namespace` key, a second
  JSON document, or a tagged key. Only `apply`, `create`, `replace`, `delete`
  and `patch` had their manifests checked, and stdin sent without `-f -`,
  which kubectl ignores, moved the check to the manifest's namespace. Now:
  - manifests on stdin are parsed by kbridge and checked object by object,
    and kubectl receives kbridge's own serialisation of exactly the objects
    that were checked, never the bytes the client sent, whenever the command
    reads stdin with `-f -` (as `kb` sends `-f` files), for every verb;
  - an object with `items`, whatever its `kind`, stands for its items; each
    object's namespace is checked, and the flag namespace for an object that
    names none;
  - a manifest that two YAML parsers could read differently is refused: one
    that does not parse to the end (for example JSON documents run together),
    a duplicate key, a document that is not an object, `kind`, `metadata` or
    `items` written through a merge key or an alias, a namespace that is not a
    plain namespace name, or an explicit YAML tag anywhere (`!!binary`,
    `!!str`, the bare `!`, a `%TAG` directive, …): kubectl decodes a tagged
    key, so `!!binary bmFtZXNwYWNl` is its `namespace`;
  - stdin a command does not read no longer affects the check.

The raw `edit` verb, below, is accepted in those releases too.

#### Also fixed in this release

- **Each `TYPE/NAME` is checked.** `kb get pod/a secret/b` was checked as
  `pods` only. Now each `TYPE/NAME` argument is checked, and the command is
  denied naming the first one the role does not allow.
- **A word an unknown flag may have taken as its value** before the resource
  was not checked: `get --show-kind secrets.v1. pods db2` printed the secret.
  kbridge now reads every flag with kubectl v1.31's own tables and refuses
  any flag not in them.
- **The object a `--from` value names** (`set env`, `create job`) is checked.
- **A mistyped command made kubectl look for a plugin**, and its error could
  quote the connector's own kubectl arguments (`--server`, the per-command
  `--token`). kbridge refuses the command, and the connector removes those
  arguments from kubectl's stderr.
- **`cluster-info dump --output-directory` wrote files on the connector**; the
  flag is refused, and the dump goes to stdout.
- **The raw `edit` verb, `apply edit-last-applied`, and `--edit` on `create`
  and `replace` started an editor process on the connector.** They are
  refused; `kb edit` edits on your machine and never sends them.
- **Responses that carry a session or a token could be cached.** Every
  `/auth/*` and `/api/v1/*` response is now `Cache-Control: no-store`.
- **`/api/v1/auth/logout`, `/api/v1/auth/change-password` and `/stream` read
  a request body of any size**; they now take at most 1 MiB, like every other
  route that reads a JSON body.

### Upgrading from 0.3.1-alpha.1

**What breaks.** The in-cluster component is renamed from agent to connector:
its chart, image, command, gRPC service, environment variables and wire
protocol. A 0.3.1 agent cannot talk to a 0.4.0 control plane, so there is no
in-place upgrade of the in-cluster part: upgrade the control plane, then
replace the agent with the connector in each cluster. Each cluster is
unreachable through kbridge from the control plane upgrade until its
connector is installed.

**Before you start**, check what can break scripts and saved values:

- **Exit codes.** A refusal, a timeout or a cluster kbridge cannot reach used
  to exit 1; `kb` now exits 10 `usage`, 11 `unauthenticated`, 12 `denied`,
  13 `refused`, 14 `cluster_unavailable`, 15 `timeout`, 16 `unavailable`
  ([docs/cli.md](docs/cli.md#exit-codes)). A command that ran keeps its own
  exit code.
- **`kb edit` needs a terminal**; a script that piped into it should use
  `kb apply -f -`. `kb exec -it` with no terminal on stdin runs as `-i`, with
  a warning.
- **A first or changed password needs at least 12 characters**, also when an
  admin sets or resets one. Existing passwords keep working.
- **The admin console can now change things**: an admin signed in there can
  create and delete users and create, rotate and revoke tokens. Check who can
  reach it, or turn it off ([docs/console.md](docs/console.md#turn-it-off)).
- **`--cluster` is now kb's flag**: before a `--`, it picks the kbridge
  cluster and is no longer passed to kubectl
  ([docs/cli.md](docs/cli.md#--cluster-and-kbridge_cluster)).
- **Rotating `jwt_secret` while `token_pepper` is empty** now also invalidates
  every user token, as it already did connector tokens: after such a
  rotation, rotate each token user's token as well as re-issuing every
  connector token. Setting `token_pepper` later has the same effect
  ([docs/security.md](docs/security.md#2-set-a-dedicated-token_pepper)).
- **A 0.3.1 `kb` keeps working against a 0.4.0 control plane**, so users can
  update at their own pace, except `kb admin agent-tokens`
  (`server returned 404: 404 page not found`). It no longer shows kubectl's
  stderr on one-shot commands, warnings and kubectl's own errors such as
  `Error from server (NotFound)` included, only the exit code: the control
  plane now sends stderr in a field the 0.3.1 `kb` does not read.
- **Saved values and config files are checked harder.** An unknown key in
  `control-plane.yaml` or in a connector's own config file (the 0.3.1
  `cluster.region`, `provider`, `kubernetes_version` and `node_count` among
  them), `replicaCount` above 1 in the control plane chart's values, or a
  connector install with neither `controlPlane.token` nor
  `controlPlane.existingSecret`, now fails the start or the `helm upgrade`:
  remove the key, set `replicaCount: 1`, or pass the token. The charts' own
  rendered configs use only known keys.
- **`helm uninstall kbridge-control-plane` keeps the data volume** now; to
  drop the data, delete the PVC `kbridge-control-plane-data`
  ([docs/operations.md](docs/operations.md#uninstall)).

Then follow these steps in order.

1. **Back up `kbridge.db`** ([docs/operations.md](docs/operations.md#backup)).
   On first start the control plane renames the `agent_tokens` table to
   `connector_tokens` and the `clusters.agent_id` column to `connector_id`,
   keeping every row. A 0.3.1 control plane started on the upgraded database
   comes up healthy and Ready, then answers `500` `{"error":"internal error"}`
   on users, tokens and clusters (its log says `no such column: agent_id`):
   a healthy pod does not mean a rollback worked. Going back means restoring
   the backup; see [Rolling back](#rolling-back-to-031-alpha1).

2. **Upgrade the control plane** with the values you set, never with
   `--reuse-values`, which keeps the old chart's defaults, its image tag
   included.

   1. A production install has its values file. For the quick start
      (installed with `--set` only), save the values you set:

      ```bash
      helm get values kbridge-control-plane -n kbridge -o yaml > cp-values.yaml
      ```

   2. If the values set `bootstrap.agentToken` or `bootstrap.agentCluster`,
      rename them to `bootstrap.connectorToken` and
      `bootstrap.connectorCluster`: the new chart ignores the old names.
      Outside Helm, the config keys `bootstrap.agent_token` and
      `bootstrap.agent_cluster` are now `bootstrap.connector_token` and
      `bootstrap.connector_cluster`. Keep `jwt_secret` and `token_pepper` as
      they were.
   3. Upgrade with those values:

      ```bash
      # Production install
      helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
        -n kbridge --version 0.4.0-alpha.1 -f values-control-plane.yaml

      # Quick start
      helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
        -n kbridge --version 0.4.0-alpha.1 -f cp-values.yaml
      rm cp-values.yaml   # it holds the JWT secret and admin password
      ```

   A `kubectl port-forward` to the control plane, as in the quick start,
   stays attached to the old pod, and `kb` fails with `EOF` through it:
   restart it once the new pod is ready.

3. **In each cluster, replace the agent with the connector.**

   1. Save the agent's values:

      ```bash
      helm get values kbridge-agent -n kbridge -o yaml > connector-values.yaml
      ```

   2. If the saved values set `image`, delete it: the image changes from
      `ghcr.io/why-xn/kbridge-agent` to `ghcr.io/why-xn/kbridge-connector`.
      The chart's other values keep their names, so the rest applies as it is.
   3. Remove the agent and install the connector with the same values:

      ```bash
      helm uninstall kbridge-agent -n kbridge
      helm install kbridge-connector oci://ghcr.io/why-xn/charts/kbridge-connector \
        -n kbridge --version 0.4.0-alpha.1 -f connector-values.yaml
      kb clusters list   # STATUS back to connected
      ```

   Keep `connector-values.yaml`, the 0.3.1 agent's values, until the upgrade
   is verified: rolling back reinstalls the agent with it. It may hold the
   agent token, so delete it afterwards. Nothing else needs doing:

   - **The existing token keeps working.** The control plane finds a token by
     its HMAC, not by its prefix, so a `kbat_` token minted by 0.3.1 still
     connects its cluster, as long as `jwt_secret` and `token_pepper` are
     unchanged. A new `kbc_` token (`kb admin connector-tokens create`) is
     optional.
   - **A Secret you created for `controlPlane.existingSecret`**
     (`kbridge-agent-secrets` in the 0.3.1 production guide) is not removed by
     `helm uninstall` and keeps working. The docs now call it
     `kbridge-connector-secrets`; renaming it is optional.
   - **The role bindings the agent made stay.** `helm uninstall` does not
     remove them, and the connector adopts the same ones: those labelled
     `app.kubernetes.io/managed-by=kbridge`, with the same names. Nothing to
     do.
   - **Outside Helm:** the binary and command are `kbridge-connector`, the
     config file is `configs/connector.yaml`, and `KBRIDGE_AGENT_TOKEN` and
     `KBRIDGE_AGENT_TOKEN_FILE` are `KBRIDGE_CONNECTOR_TOKEN` and
     `KBRIDGE_CONNECTOR_TOKEN_FILE` (`AGENT_TOKEN` is `CONNECTOR_TOKEN`).

4. **Install the 0.4.0 `kb`** ([docs/installation.md](docs/installation.md#cli-installation)).
   Renamed for admins and scripts, with no aliases: `kb admin agent-tokens` is
   `kb admin connector-tokens`, `/api/v1/admin/agent-tokens` is
   `/api/v1/admin/connector-tokens`, and the console's Agent Tokens screen is
   Connector Tokens.

#### Rolling back to 0.3.1-alpha.1

Anything written since the backup is lost: audit rows, users, tokens and
password changes.

1. **Put the 0.3.1 control plane back**, then restore the backup under it:

   ```bash
   helm history kbridge-control-plane -n kbridge     # the 0.3.1 revision
   helm rollback kbridge-control-plane <revision> -n kbridge
   ```

   Then [restore](docs/operations.md#restore) the backup from step 1: start
   the helper pod, restore the archive, scale the control plane back to 1.
   Restoring first and rolling back after would start the 0.4.0 pod on the
   restored database, which migrates it again.

2. **In each cluster, put the agent back** with the values saved in step 3:

   ```bash
   helm uninstall kbridge-connector -n kbridge
   helm install kbridge-agent oci://ghcr.io/why-xn/charts/kbridge-agent \
     -n kbridge --version 0.3.1-alpha.1 -f connector-values.yaml
   kb clusters list   # STATUS back to connected
   rm connector-values.yaml
   ```

## [0.3.1-alpha.1] - 2026-11-19

### Upgrading from 0.3.0-alpha.1

Do not upgrade with `--reuse-values`. It keeps the 0.3.0-alpha.1 chart's
defaults, so the control-plane upgrade fails with

```
Error: UPGRADE FAILED: template: kbridge-control-plane/templates/secret.yaml:37:25: executing "kbridge-control-plane/templates/secret.yaml" at <.Values.ui.enabled>: nil pointer evaluating interface {}.enabled
```

and the agent upgrade succeeds but keeps running the
`kbridge-agent:v0.3.0-alpha.1` image. Pass the values you
set at install instead, control plane first. With a values file, use
`-f values-control-plane.yaml`; installed with `--set` only, as in the quick
start:

```bash
helm get values kbridge-control-plane -n kbridge -o yaml > cp-values.yaml
helm upgrade kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
  -n kbridge --version 0.3.1-alpha.1 -f cp-values.yaml
rm cp-values.yaml    # it holds the JWT secret and admin password

helm get values kbridge-agent -n kbridge -o yaml > agent-values.yaml
helm upgrade kbridge-agent oci://ghcr.io/why-xn/charts/kbridge-agent \
  -n kbridge --version 0.3.1-alpha.1 -f agent-values.yaml
rm agent-values.yaml # it holds the agent token
```

Users stay logged in and the agent reconnects. See
[docs/operations.md](docs/operations.md#upgrades).

### Added

- **Admin console at the control plane root.** A read-only web view for admins: cluster
  connection and policy sync, the audit log with filters and CSV export, agent
  tokens, and users with their roles and access. It loads nothing from outside
  the control plane and is served with a strict Content-Security-Policy.
  `ui.enabled` (default `true`, env `KBRIDGE_UI_ENABLED`, chart `ui.enabled`)
  turns it off. See [docs/console.md](docs/console.md).
- **Audit API filters `namespace` and `command`.** `namespace` matches exactly;
  `command` is a case-insensitive substring. See [docs/api.md](docs/api.md#admin--audit).
- **`GET /api/v1/admin/clusters`** lists every known cluster with its status,
  last heartbeat, and whether an agent ever connected.
- **`GET /api/v1/admin/users` adds** `roles`, `default_role`, `access`,
  `last_command`, `last_cluster`, `last_command_at`, and `denied_7d`.
- **`GET /health` also returns `version`.**

### Changed

- **Audit entries record the namespace kbridge enforced.** It comes from the
  command's `-n`/`--namespace` (any form), else `default`, and is `*` for
  `-A`. It used to be the namespace the client sent, which was empty for a
  plain `kb get pods` and could differ from where the command ran.
- **The docs are reorganised for new users.** The README is a front door
  with a "Start here" for each kind of reader; the installation guide leads
  with the Helm quick start and ends on a refused command and its audit
  entry; the admin guide has an "Onboard a user" task; the CLI guide explains
  what to do when a command is refused. The security guide's agent Helm
  snippets now use the chart's `controlPlane` key.
- **The production guide reaches the control plane through a TCP load
  balancer, not an HTTP Ingress.** An HTTP (L7) Ingress breaks `kb exec -i/-it`
  and `kb port-forward` and cuts `kb logs -f` at its idle timeout. The guide
  now serves TLS from the control plane behind a LoadBalancer Service, with
  TLS passthrough as the option for clusters that keep ingress-nginx. If you
  installed from the earlier guide, see
  [Moving from an HTTP Ingress](docs/production-install.md#moving-from-an-http-ingress).

### Security

- **The namespace check reads only the flags kubectl reads.** The control
  plane took the last `-n`/`--namespace`/`-A` anywhere in the command, even
  after the `--` that ends kubectl's own flags, so a user allowed only in
  `team-a` could run `kb exec pod -n kube-system -- grep -n team-a /x` (checked
  against `team-a`, run in `kube-system`). This bypassed kbridge's namespace
  rule; Kubernetes RBAC still applied, since commands run impersonated as the
  user. The check now stops at a real `--`, and a `--` that the flag before it
  could take as its value is refused for every verb (write that flag as
  `--flag=value`). `kb` also read `-n` after `--` and sent it as the
  namespace to run in, so `kb exec web -- grep -n web /f` ran in `web` and
  `kb get pods -- -n x` in `x`; it now reads only kubectl's own
  `-n`/`--namespace` (`-n x`, `-nx`, `--namespace=x`) before `--`. Affects
  v0.3.0-alpha.1.
- **The control plane no longer runs with the chart's placeholder JWT
  secret.** The control-plane chart shipped `auth.jwtSecret:
  "change-me-in-production-at-least-32-chars"` and the control plane accepted
  it, so an install that never set `auth.jwtSecret`, or a `helm upgrade -f
  values.yaml` without `--reuse-values`, signed user tokens and keyed agent
  tokens (when `tokenPepper` is empty) with a public value. The chart now
  defaults `auth.jwtSecret` to empty and refuses to render without
  `auth.jwtSecret` or `auth.existingSecret`, or with the old placeholder; the
  control plane refuses the placeholder at startup, like the development
  default. With `auth.existingSecret` the chart no longer writes a
  `jwt_secret` into its config Secret. If affected: set `auth.jwtSecret` to
  `openssl rand -hex 32` or use `auth.existingSecret`, upgrade, then re-issue
  agent tokens if `tokenPepper` was empty.

## [0.3.0-alpha.1] - 2026-11-06

### Added

- **The agent keeps cluster RBAC in step with kbridge policy.** A role's new
  `clusterAccess` list names the ClusterRole its users get, in which
  namespaces or cluster-wide. Each agent creates the `kbridge-<role>-<clusterRole>`
  bindings for the role's `kbridge:<email>` users, labelled
  `app.kubernetes.io/managed-by=kbridge`, puts them back within seconds when
  edited by hand, and deletes them when policy or the user goes away. It never
  writes in its own or a protected namespace and only binds `kbridge:` users.
  See [docs/rbac.md](docs/rbac.md#cluster-bindings-clusteraccess).
- **The agent grants a role that can create pods only where Pod Security is
  enforced.** A namespaced binding to any ClusterRole but `view` needs the
  namespace labelled `pod-security.kubernetes.io/enforce=baseline` (or
  `restricted`); otherwise `kb admin rbac status` shows the refusal and the
  label command, and a grant already made there is deleted. The agent chart grants `get` on namespaces for this, and a new
  `sync.interval` value (default `60s`) sets how often it re-checks. See
  [docs/rbac.md](docs/rbac.md#cluster-bindings-clusteraccess).
- **Agent chart `accessCeiling`** caps what the agent may bind: by default the
  ClusterRoles `view`, `edit` and `cluster-admin`, in any non-protected
  namespace and cluster-wide. Kubernetes refuses anything above it. The default
  policies map `admin` to `cluster-admin` and `viewer` to `view` cluster-wide,
  and the agent ceiling defaults to `[view, edit, cluster-admin]`.
- **`kb admin rbac status`** shows, per cluster, whether its bindings match the
  current policy (`in sync`, `drift`, `unreported`) and why not. See
  [docs/operations.md](docs/operations.md#rbac-sync).

**Upgrading:** add `clusterAccess` to your policy roles and set
`accessCeiling` to cover it (for example `clusterRoles: [view, edit, admin]`
or `clusterWide: true`), then upgrade the agents. Run `kb admin rbac status`
until every cluster is `in sync`. Then delete any `kbridge:` bindings you
made by hand (the agent ignores bindings without its label, so they keep
granting access until removed), e.g.
`kubectl get rolebindings,clusterrolebindings -A -o wide | grep kbridge:`.

### Security

- **Revoking an agent token disconnects its agents at once.** The agent is
  dropped from the control plane, its queued and running commands fail with
  `agent is disconnected`, `kb clusters list` shows the cluster
  `disconnected`, and the agent exits when its re-registration is refused.
  Before, a connected agent kept serving on a revoked token until it
  happened to re-register. Rotate by issuing the new token first.
- **`~/.kbridge/config.yaml` is private.** The CLI creates it 0600 (directory
  0700) and tightens an existing file on the next write; it holds the access
  and refresh tokens.
- **`default` applies only to users with no binding.** A bound user holds
  exactly the roles in their binding; before, every user also held the
  default role and the agent bound its `clusterAccess` to everyone. A policy
  that relied on that must list the default role in the binding
  (`roles: ["viewer", "developer"]`).
- **kubectl on the agent no longer holds the agent's credentials.** Before,
  the agent ran kubectl with its own ServiceAccount (cluster-admin by chart
  default) and passed user arguments through. A user allowed to run any
  command could add `--server`, `--token`, `--kubeconfig` or `--as` to send
  the agent's credentials elsewhere or act as someone else, reach the agent's
  own namespace however `-n` was spelled (`-nkbridge`), have the agent fetch
  `-f` URLs and read local files on the agent (`--from-file`, `-f <path>`), and
  use `kb cp` to read or write the agent's filesystem, including its token.
  Now kubectl talks to a loopback proxy in the agent with a one-off nonce; the
  proxy adds the agent token, drops `Authorization` and `Impersonate-*`
  headers, and refuses the agent's namespace, any `protectedNamespaces`, and
  the cluster-wide secrets list and watch. Connection flags, file flags and
  the verbs `cp`, `proxy`, `plugin`, `config` and `kustomize` are refused by
  the control plane (`403`, audited as `denied`) and again by the agent.
  Arguments after `--` are checked too, except a container command after
  `exec`, `attach`, `run` or `debug`; there a value flag just before `--` must
  be written `--flag=value`. See
  [docs/security.md](docs/security.md#layer-2--the-connector-what-kubectl-can-actually-do)
  for what this does and does not cover.
- **The agent chart mounts its token at `/var/run/kbridge/sa`** as a projected
  volume (10 minute expiry) and nothing at the default ServiceAccount path. A
  new `protectedNamespaces` value lists namespaces besides the release
  namespace that the agent refuses; add the control plane's namespace if it
  runs in the same cluster. An optional `networkPolicy` limits agent egress to
  the API server, the control plane and DNS.
- **The agent's proxy refuses the kubelet node proxy and ServiceAccount
  tokens.** `/api/v1/nodes/<node>/proxy/...` could run commands in any pod,
  the agent's included, and `kb create token <sa>` returned a token usable
  outside kbridge. Both are now refused with a `403` naming what was refused.
- **Pod Security grants follow the namespace label.** A pod-creating grant is
  deleted when its namespace stops enforcing `baseline` or `restricted`, and
  kept when the namespace cannot be read (only a definite answer revokes).
- **The policy finds the resource and namespace kubectl will use.** A flag
  value no longer stands in for the resource (`get -l pods secrets` was judged
  as `pods`), an unknown long flag before the resource takes the next token as
  its value, and `apply -f -` is checked against every namespace its manifests
  name, as is an attached `-nteam-b`.

**Upgrading:** upgrade the control plane and agents together (see
[Changed](#changed) below), then the CLI. Behaviour users will notice:

- `-f <URL>` is fetched by the `kb` CLI; an older CLI's `-f <URL>` is refused.
- `-k <dir>` is refused with a hint to run
  `kubectl kustomize <dir> | kb apply -f -`.
- `kb cp` is refused. Use `kb exec -i … -- tar` or similar instead.
- Commands into the agent's namespace or a protected namespace are refused,
  as is `kb get secrets -A`.

### Changed

- **Breaking: commands run as the requesting user, not as the agent.** The
  agent impersonates `kbridge:<email>` on every request to the API server, so
  Kubernetes RBAC bound to that user now decides what a command may do, after
  the kbridge policy allows it. Admission (PodSecurity and the like) applies as
  that user too. The agent chart's ClusterRole grants impersonation and the
  binding sync above; the `rbac.rules` value is removed. Each request carries the extra
  `kbridge-request-id`, visible in the Kubernetes audit log under
  `impersonatedUser`. See
  [docs/security.md](docs/security.md#binding-kbridge-users-in-the-cluster).

**Upgrading:** upgrade the control plane and all agents together. A new
agent refuses commands from an old control plane (no identity), and a new
control plane answers `503` for an old agent. Without a binding for its
`kbridge:<email>` user every request is `Forbidden`; the agent creates those
bindings from policy `clusterAccess` (see [Added](#added)).

- **Chart resources take standard Helm names.** Installed as `kbridge-agent`
  and `kbridge-control-plane`, the charts name their Deployment, Service,
  ServiceAccount, ClusterRole and Secrets `kbridge-agent` and
  `kbridge-control-plane` (before, the release name was followed by `-agent`
  or `-control-plane` again). A release name that does not contain
  the chart name gets `<release>-kbridge-agent` or
  `<release>-kbridge-control-plane`.

**Upgrading:** the control plane's data PVC is renamed too, so `helm upgrade`
deletes the old `<release>-control-plane-data` PVC and starts on an empty
database. Back up the database before upgrading and restore it afterwards (see
[docs/operations.md](docs/operations.md#backup--restore-sqlite)). Point
agents' `controlPlane.url` at the new Service name.

### Fixed

- **A rolling update of the agent no longer causes an outage.** An agent
  that a newer registration replaced is told so (`agent replaced by a newer
  registration for this cluster`) and stands by until Kubernetes stops its
  pod instead of re-registering and taking the cluster back from the new
  pod. A one-shot command running on the old pod finishes there (within the
  pod's termination grace period); a stream it serves (`logs -f`, `exec -it`,
  `port-forward`) ends when the old pod stops. If the new agent dies first,
  the standing-by agent registers again within 30 s and serves the cluster.
- **A command for a known cluster whose agent is absent answers `agent is
  disconnected`** (503, audited) instead of `cluster not found`.
- **A streaming command cut off by the agent going away says so**
  (`Error: agent disconnected`, exit 1) instead of exiting silently; the
  control plane sends the reason in an `X-Kbridge-Error` trailer.
- **Revoking an unknown token id is an error** (`token not found`, exit 1)
  instead of a false success.
- **Commands refused because the cluster is disconnected are audited** as
  `failed` with `agent is disconnected`, so every attempt is recorded.
- **`kb clusters list` shows every cluster the control plane knows**, sorted
  by name, with `disconnected` for one whose agent is not registered, for
  example right after a control plane restart.
- **`make docker` works without arguments** (`VERSION` defaults to
  `git describe`), and the installer docs put `KBRIDGE_VERSION` on the `sh`
  side of the pipe where it is read.
- **A dead agent shows as disconnected within seconds.** The control plane
  marks an agent disconnected the moment its gRPC stream closes and pings it
  every 5 s, so `kb clusters list` and queued commands no longer wait up to
  60 s for the heartbeat timeout.
- **`kb edit` accepts an editor with arguments** (`KUBE_EDITOR="code --wait"`),
  and, like kubectl, runs a value with quotes or backslashes through `sh`
  (`KUBE_EDITOR='sed -i s/replicas:\ 1/replicas:\ 2/'`).
- **`kb admin rbac status` explains an `accessCeiling` refusal.** A binding
  to a ClusterRole outside the agent chart's `accessCeiling.clusterRoles`
  now reads `clusterRole <name> is outside this cluster's accessCeiling ...;
  ask the cluster owner to raise it` instead of the raw API server 403.
- **`-o go-template-file` and friends get their own refusal**, pointing at
  the inline `-o go-template='...'` form rather than the `--from-file` hint.
- **The agent token message names the Helm value** (`controlPlane.token`)
  next to the config key.
- **`install.sh` creates a custom `KBRIDGE_INSTALL_DIR`** instead of falling
  back to `sudo` when it does not exist yet.
- **Policy changes reach the running control plane.** A `helm upgrade` that
  changed `rbac.policy` left the old policy in force: the pod restart covered
  only the config Secret, and the kubelet's ConfigMap update did not fire the
  file watch. The chart now restarts the control plane when `rbac.policy`
  changes, and the control plane also re-reads the policy file every 10 s and
  reloads when its content changed. See [docs/rbac.md](docs/rbac.md#reloading).
- **The control plane chart stops the old pod before starting the new one**
  (`Recreate` strategy), so an upgrade never runs two SQLite writers or waits
  on a ReadWriteOnce volume still attached elsewhere, and sets `fsGroup: 10001`
  so the control plane can write its PVC on storage that mounts as root.
- **The install guides work as written.** The quick start installs both charts
  into one `kbridge` namespace labelled Pod Security `restricted`, reaches the
  control plane with `kubectl port-forward`, and labels the namespaces where
  kbridge grants `edit`. Backup and restore no longer need `sqlite3` in the
  image, token rotation covers both an inline token and `existingSecret`, and
  every command names the right namespace, Deployment and Secret. See
  [docs/installation.md](docs/installation.md#quick-start-helm-one-cluster) and
  [docs/operations.md](docs/operations.md).
- **`kb login` prompts for the control plane URL** when none is set and
  reads a piped password (`echo "$PW" | kb login`).
- **Policy refusals say what was refused and who can help**, naming the verb,
  resource, namespace, cluster and user, and `kb` prints each error once
  without a usage block.
- **A dropped agent fails its commands.** Commands queued when an agent drops
  fail with `cluster "<name>": agent is disconnected` within the heartbeat
  timeout, with the same message and exit code (1) as a command sent
  afterwards; commands still running when the agent is replaced fail with
  `agent shut down while the command was running; retry it` instead of waiting
  for the command timeout. A reconnecting agent reports its sync state again
  so `kb admin rbac status` is current.
- **`kb -v=<n>` reaches kubectl**, viewers may run `kb auth can-i`, the
  `--from-file` refusal says how to send the object instead, and
  `kb admin rbac status` shows times in seconds.

## [0.2.2-alpha.1] - 2026-10-21

### Fixed

- **Restarting an agent no longer breaks its cluster.** A re-registered agent
  (rollout, crash, reschedule) now replaces the previous registration for its
  cluster. Before, the stale agent stayed registered and most requests failed
  with `agent is disconnected`. Commands queued for the replaced agent move to
  the new one, and an agent shutting down reports the command it was running
  instead of leaving the caller waiting for the command timeout.
- **In-cluster agents default to the `default` namespace.** Commands without
  `-n` ran in the agent's own namespace (e.g. `kbridge`). An explicit
  `POD_NAMESPACE` on the agent is still honoured.
- **`kb apply -f` (and `create`/`delete`/`replace`/… `-f`) works with local
  files.** Files, directories (`-R`) and `-f -` are read by the CLI and sent to
  the agent. Before, `-f` was mistaken for `--follow`: the path was resolved on
  the agent, failures exited 0, and `-f -` hung. Local `-k <dir>` now fails
  with a hint instead.
- **Streaming commands exit with kubectl's exit code.** `kb logs -f <missing>`
  exited 0.
- **`kb exec -i` forwards end of input.** Piping a script or file into
  `kb exec -i … -- sh` hung after the input ended.
- **First-run hint.** With no control plane URL configured, the CLI now names
  the config file and key to set instead of a non-existent `kb config set`.

## [0.2.1-alpha.1] - 2026-10-07

### Changed

- **Relicensed from Elastic License 2.0 to Apache License 2.0.** Releases up to
  and including `v0.2.0-alpha.1` remain under ELv2.

## [0.2.0-alpha.1] - 2026-08-24

### Changed

- **BREAKING — the "central" component is now the "control plane".** The rename
  is complete and there are no compatibility aliases: old names stop working.

  | Surface | Before | After |
  |---|---|---|
  | Binary | `kbridge-central` | `kbridge-control-plane` |
  | Image | `ghcr.io/why-xn/kbridge-central` | `ghcr.io/why-xn/kbridge-control-plane` |
  | Helm chart | `kbridge-central` | `kbridge-control-plane` |
  | In-cluster Service | `<release>-central` | `<release>-control-plane` |
  | Control plane config | `central.yaml` | `control-plane.yaml` |
  | Agent config key | `central:` | `control_plane:` |
  | Agent chart values | `central.*` | `controlPlane.*` |
  | CLI config key | `central_url` | `control_plane_url` |
  | Environment variable | `KBRIDGE_CENTRAL_URL` | `KBRIDGE_CONTROL_PLANE_URL` |
  | Go package | `internal/central` | `internal/controlplane` |
  | Proto message | `CentralStreamMessage` | `ControlPlaneStreamMessage` |

  The gRPC wire format is unchanged — only the message's name differs, and field
  numbers are untouched, so a renamed control plane and an older agent still
  interoperate at the protocol level.

  **Migration:**

  1. **CLI** — run `kb login` again, or rename `central_url` to
     `control_plane_url` in `~/.kbridge/config.yaml`. A stale `central_url` is
     ignored, and commands fail with "control plane URL not configured".
  2. **Helm** — the chart name and the Service name both change, so this is an
     uninstall/reinstall rather than an upgrade:
     `helm uninstall kbridge-central` then install
     `oci://ghcr.io/why-xn/charts/kbridge-control-plane`. Set
     `persistence.existingClaim` to the previous PVC to retain the database.
  3. **Agents** — point `controlPlane.url` at the new Service DNS
     (`kbridge-control-plane:9090`) and reinstall the agent chart. Agent tokens
     and the RBAC policy file are unaffected.

## [0.1.0-alpha.1] - 2026-08-24

First public pre-release. The feature set below is complete and end-to-end
tested, but interfaces — config keys, the RBAC policy schema, and REST API
paths — may still change before 1.0.0.

### Added

- **Multi-cluster kubectl proxy** — control plane + per-cluster agents connected via outbound gRPC; no inbound firewall rules or VPN required.
- **CLI (`kb`)** — kubectl-compatible command-line tool; anything that isn't a management command is forwarded to the selected cluster. `kbridge` remains as a back-compat symlink.
- **JWT authentication** — HS256 access tokens (1 h TTL) with opaque refresh tokens; the CLI transparently refreshes expired tokens so interactive sessions are uninterrupted.
- **Login rate limiting** — failed login attempts are rate-limited per IP to slow brute-force attacks; the server fails closed (startup aborted) if rate-limiter bounds cannot be satisfied.
- **Declarative file-based RBAC** — hot-reloaded policy file (ArgoCD-style) with roles, wildcarded rules (cluster / namespace / resource / verb), and user bindings by JWT email.
- **Audit logging** — every command (allowed, denied, failed, or timed out) recorded with user, cluster, command, result, and duration; queryable via `kb admin audit` and `GET /api/v1/admin/audit`.
- **Streaming logs and watch** — `kb logs -f` / `kb get pods -w` stream output live to the terminal until Ctrl-C.
- **Interactive exec** — `kb exec -it` allocates a full PTY for interactive shells; `-i` provides stdin-only mode.
- **Port-forward** — `kb port-forward` tunnels a pod port to localhost.
- **Server-authenticated TLS** — configurable for the HTTP REST API and the agent↔control plane gRPC channel; `make certs` generates a dev certificate.
- **Agent heartbeat health file + exec probe** — the agent writes a liveness file on every heartbeat; the Helm chart configures an exec-based liveness probe against it.
- **Secrets from file, environment variable, or inline** — `jwt_secret`, `token_pepper`, and agent tokens can be supplied as a file path (`_file` suffix), an env var, or a plain inline value; secrets shorter than 32 characters are rejected at startup.
- **Build-time version stamping** — `--version` flag on all three binaries; version, commit, and build date injected via `-ldflags` at `make build` time.
- **Helm charts** — production-grade charts for control plane and agent; support `existingSecret`, pod security contexts, control plane `token_pepper` and `streams` config, and the agent heartbeat exec probe.
- **End-to-end test suite** — Kind-based E2E tests covering login rate limiting, secret-from-file boot, and fail-closed startup (`make test-e2e`).

### Changed

- SQLite concurrency hardened: `busy_timeout` set and a single-writer serialisation lock applied to prevent `SQLITE_BUSY` errors under concurrent requests.
- Access token lifetime reduced to 1 hour (previously longer-lived); refresh rotation keeps sessions alive transparently.
- Helm chart: agent and control plane now read secrets from mounted files by default when `existingSecret` is configured, avoiding environment-variable exposure.
- Helm chart: pod security contexts tightened (non-root user, read-only root filesystem, dropped capabilities).
- Trusted-proxy configuration added to the Gin HTTP server to ensure accurate client-IP detection behind a load balancer or ingress.

### Security

- **Strong-secret enforcement (fail-closed)** — the control plane refuses to start if `jwt_secret` or `token_pepper` is shorter than 32 characters, preventing accidental weak-key deployments.
- **Agent token storage** — tokens are stored only as HMAC-SHA256 digests keyed by a server-side pepper; a stolen database alone cannot be used to verify guessed tokens.
- mTLS between agents and control plane is planned but deferred; the channel is currently protected by server-authenticated TLS only.

[Unreleased]: https://github.com/why-xn/kbridge/compare/v0.4.0-alpha.1...HEAD
[0.4.0-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.3.1-alpha.1...v0.4.0-alpha.1
[0.3.1-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.3.0-alpha.1...v0.3.1-alpha.1
[0.3.0-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.2.2-alpha.1...v0.3.0-alpha.1
[0.2.2-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.2.1-alpha.1...v0.2.2-alpha.1
[0.2.1-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.2.0-alpha.1...v0.2.1-alpha.1
[0.2.0-alpha.1]: https://github.com/why-xn/kbridge/compare/v0.1.0-alpha.1...v0.2.0-alpha.1
[0.1.0-alpha.1]: https://github.com/why-xn/kbridge/releases/tag/v0.1.0-alpha.1
