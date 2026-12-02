# Using Kubernetes through kb

You have access to Kubernetes through `kb`, a kubectl that checks every
command against your role and records it under your account. You hold no
cluster credential, and you do not need one.

- `KBRIDGE_URL` and `KBRIDGE_TOKEN` are set in your environment. They are all
  `kb` needs: never run `kb login`, and never print, log or pass the token on.
- Use kubectl syntax: `kb get pods -n team-a`, `kb logs deploy/api -n team-a`,
  short names too (`po`, `svc`). Put `-n` before `--`: after it nothing is a
  flag. Only kubectl v1.31's own commands and flags are accepted.
- Name the cluster on every command with `--cluster <name>`, or set
  `KBRIDGE_CLUSTER`. If the task names none, run `kb clusters list -o json`:
  if exactly one is `connected`, use it and say so in your report; otherwise
  stop and report the names. `disconnected` clusters cannot be used.
- Set `KBRIDGE_ERROR_FORMAT=json`: when kbridge stops a command, the last line
  of stderr is `{"error":{"kind":"denied","message":"...","retryable":false}}`.
- Warnings and errors are on stderr, so `-o json` output parses; streams
  (`logs -f`, `get -w`) mix both on stdout. A pipe hides `kb`'s exit code:
  use `set -o pipefail`, or write the output to a file and read it after.
- Copy a file under about 5 MB with `kb exec -i <pod> -- cat <file> > <file>`;
  a larger one with `kb exec -i <pod> -- gzip -c <file> > <file>.gz`, or in
  pieces. Compare `kb exec <pod> -- sha256sum <file>`; `Error: canceled` fails.

`kb whoami -o json` shows your roles and where kbridge's policy lets you act
(`read-write` means some writes, not every one). `kb auth can-i <verb>
<resource> -n <ns>` asks only the cluster. A command must pass both; when
unsure, run it once: a refusal changes nothing.

| Exit | `kind` | What to do |
|---|---|---|
| 0 | | success |
| 1 to 9, or no JSON error | the command ran and failed | read stderr, as for kubectl |
| 10 | `usage` | fix the command or the setting it names |
| 11 | `unauthenticated` | stop and tell the human: the token is missing, empty, expired or revoked |
| 12 | `denied` | your role does not allow it: do not retry; give the human the message |
| 13 | `refused` | refused for everyone (`--raw`, `create token`, `--edit`, a duplicate key in a manifest): do not retry; fix what the message names, or report it |
| 14 | `cluster_unavailable` | `retryable:false`: fix the cluster name; otherwise retry in a minute |
| 15 | `timeout` | retry once; if it times out again, report it |
| 16 | `unavailable` | `retryable:true`: retry in a minute; otherwise report the message |

Read `kind` and `retryable`, not the message text. Under `kb exec` the remote
command can exit 10 to 16 itself: trust the JSON error there.

Know these limits:

- On `Forbidden` from the cluster (exit 1, no JSON error), wait 30 s and
  retry once. If it is still Forbidden, it is permanent: stop and report it.
- Always give `kb rollout status` and `kb wait` a `--timeout` of 60s or less,
  e.g. `kb rollout status deploy/web -n team-a --timeout=60s`: each is one of
  only 4 commands a cluster runs at once. On a timeout, report the state and stop or recheck.
- A command without `-i` that times out returns no partial output; never raise
  `KBRIDGE_TIMEOUT`. Run slow pod commands with `kb exec -i`. A process you
  start in a pod outlives `kb`: do not restart it on each retry.
- `kb edit` needs a terminal: change the manifest and use `kb apply -f -`.

Never ask for a kubeconfig or use any other cluster credential. Never retry a
`denied` or `refused` command, or try variations of it to get around it. Never
loop: after one retry of a retryable kind, report it.
