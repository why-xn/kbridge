# Using Kubernetes through kb

You have access to Kubernetes through `kb`, a kubectl that checks every
command against your role and records it under your account. You hold no
cluster credential, and you do not need one.

- `KBRIDGE_URL` and `KBRIDGE_TOKEN` are set in your environment. They are all
  `kb` needs: never run `kb login`, and never print, log or pass the token on.
- Use kubectl syntax: `kb get pods -n team-a`, `kb logs deploy/api -n team-a`.
  Short names work (`po`, `deploy`, `svc`). Put `-n` before `--`: after it
  nothing is a flag. Write flags as `--flag=value`.
- Name the cluster on every command with `--cluster <name>`, or set
  `KBRIDGE_CLUSTER`. `kb clusters list` shows the names.
- Set `KBRIDGE_ERROR_FORMAT=json`, so that when kbridge stops a command you
  get one JSON object as the last line of stderr (warning lines may come
  before it): `{"error":{"kind":"denied","message":"...","retryable":false}}`

Before you act, find out what you may do:

- `kb whoami -o json`: your roles, and the clusters and namespaces they allow.
- `kb auth can-i <verb> <resource> -n <namespace> --cluster <name>`: whether
  the cluster allows one action (`yes`, or `no` with exit code 1).

What the exit code means:

| Exit | `kind` | What to do |
|---|---|---|
| 0 | | success |
| 1 to 9, or any code with no JSON error | the command ran and failed | read stderr, as for kubectl |
| 10 | `usage` | fix the command or the setting it names |
| 11 | `unauthenticated` | stop and tell the human: the token is missing, expired or revoked |
| 12 | `denied` | your role does not allow a resource or namespace the command names: do not retry; give the human the message |
| 13 | `refused` | kbridge refuses it for everyone, whatever the role: do not retry; fix what the message names, or give the human the message |
| 14 | `cluster_unavailable` | check the cluster name; otherwise retry in a minute |
| 15 | `timeout` | retry once, or set a longer `KBRIDGE_TIMEOUT` (at most `5m`) |
| 16 | `unavailable` | retry in a minute |

Read `kind`, not the message text. Under `kb exec` the remote command can
exit 10 to 16 itself: trust the JSON error there.

Refused for everyone: `--raw` (use the kubectl command for the object),
`create token`, `apply edit-last-applied` and `--edit` (use `kb apply -f -`),
and a manifest with a duplicate key or a YAML tag (fix the line it names).

Know these limits:

- In your first minute the cluster may answer `Error from server (Forbidden)`
  with exit code 1 while it sets up your access: wait a minute, try once more,
  and if it stays, tell the human.
- On streams (`kb logs -f`, `kb exec -i`, `kb port-forward`) a refusal can look
  like an ordinary failure: exit code 1 and `Error from server (Forbidden)`
  with no JSON error. Treat a Forbidden there like `refused`.
- A command that times out or is refused returns no partial output.
  `KBRIDGE_TIMEOUT` bounds one-shot commands only: run anything slow with
  `kb exec -i <pod> -- <command>`. `kb edit` needs a terminal.

Never ask for a kubeconfig or use any other cluster credential. Never retry a
`denied` or `refused` command, or try variations of it to get around it. Never
loop: after one retry of a retryable kind, report it.
