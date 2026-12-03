#!/bin/sh
# Try kbridge on your machine: two kind clusters, a control plane, a connector
# in each, and a kb signed in as a developer. No prompts.
#   curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/v0.4.0-alpha.1/scripts/try.sh | sh
#   sh try.sh [up|down|status]
# Everything lives in $KBRIDGE_DEMO_DIR (default ~/kbridge-demo) and the kind
# clusters kbridge-demo-staging and kbridge-demo-prod. `down` removes both.
set -eu

KBRIDGE_VERSION="${KBRIDGE_VERSION:-0.4.0-alpha.1}"
V="${KBRIDGE_VERSION#v}"
DIR="${KBRIDGE_DEMO_DIR:-$HOME/kbridge-demo}"
REPO=why-xn/kbridge
STAGING=kbridge-demo-staging
PROD=kbridge-demo-prod
NS=kbridge
ADMIN=admin@kbridge.local
DEV=dev@example.com
LOG="$DIR/try.log"
# The prod connector reaches the control plane on the staging node over the
# shared kind docker network, which resolves node container names.
GRPC_ADDR="$STAGING-control-plane:30090"
STEP=""
BG=""
LOCKED=""

say() { printf '%s\n' "$*"; }
die() { say "error: $*" >&2; exit 1; }

usage() {
  say "usage: sh try.sh [up|down|status]"
  say "  up      create the demo, or finish one that was interrupted (default)"
  say "  status  show what is running"
  say "  down    delete the two demo clusters and $DIR"
}

# step LABEL CMD...: runs CMD with its output in the log, one line on screen.
step() {
  STEP=$1; shift
  printf '  %s ... ' "$STEP"
  printf '\n== %s\n' "$STEP" >>"$LOG"
  "$@" >>"$LOG" 2>&1
  say "✓"
  STEP=""
}

on_exit() {
  rc=$?
  exec 1>&3 2>&4  # a trap can fire inside a step, whose output goes to the log
  if [ "$rc" -ne 0 ] && [ -n "$STEP" ]; then
    say "✗"
    say ""
    # The end of this step's part of the log.
    last=$(awk '/^== /{b=""} {b=b "    " $0 "\n"} END{printf "%s", b}' "$LOG" 2>/dev/null | tail -n 15)
    [ -z "$last" ] || say "$last"
    say ""
    case "$last" in *ghcr.io/token*403*)
      say "ghcr.io refused the chart download (403) although this script pulls the public charts with no login: retry later, and check that no proxy stands between you and ghcr.io." ;;
    esac
    say "Step \"$STEP\" did not finish. Full log: $LOG"
    say "Run 'sh $DIR/try.sh up' again to continue from there, or 'sh $DIR/try.sh down' to remove everything."
  fi
  [ -z "$LOCKED" ] || rm -rf "$DIR/.lock"
}

on_int() {
  exec 1>&3 2>&4
  STEP=""
  # shellcheck disable=SC2086 # a list of pids
  [ -z "$BG" ] || kill $BG 2>/dev/null || true
  say ""
  say "Stopped. Run 'sh $DIR/try.sh up' to continue, or 'sh $DIR/try.sh down' to remove everything."
  exit 130
}

need() {
  command -v "$1" >/dev/null 2>&1 || MISSING="$MISSING
  $1: $2"
}

check_requirements() {
  MISSING=""
  need docker "https://docs.docker.com/get-docker/"
  need kind "https://kind.sigs.k8s.io/docs/user/quick-start/#installation"
  need helm "https://helm.sh/docs/intro/install/ (3.8 or newer)"
  need kubectl "https://kubernetes.io/docs/tasks/tools/"
  need curl "your package manager (apt install curl, brew install curl)"
  need tar "your package manager"
  [ -z "$MISSING" ] || die "missing tools, install them and run again:$MISSING"
  docker info >/dev/null 2>&1 || die "docker is not running: start Docker and run again"
  mem=$(docker info --format '{{.MemTotal}}' 2>/dev/null || echo 0)
  [ "${mem:-0}" -ge 4000000000 ] 2>/dev/null ||
    say "note: Docker has less than 4 GB of memory; two clusters may be slow"
}

# Random hex from /dev/urandom: no openssl needed.
rand() { od -An -tx1 -N"$1" /dev/urandom | tr -d ' \n'; }

lock() {
  if ! mkdir "$DIR/.lock" 2>/dev/null; then
    pid=$(cat "$DIR/.lock/pid" 2>/dev/null || echo "")
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      say "error: another try.sh is running (pid $pid); wait for it to finish" >&2
      exit 1
    fi
    rm -rf "$DIR/.lock"
    mkdir "$DIR/.lock"
  fi
  echo $$ >"$DIR/.lock/pid"
  LOCKED=1
}

# free_port: the first port from 18080 nothing listens on (curl exit 7 = refused).
free_port() {
  p=18080
  while [ "$p" -lt 18200 ]; do
    rc=0; curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$p/" || rc=$?
    [ "$rc" -ne 7 ] || { echo "$p"; return 0; }
    p=$((p + 1))
  done
  return 1
}

cluster_exists() { kind get clusters 2>/dev/null | grep -qx "$1"; }

# load_state: secrets and the port, made once and kept for every later run.
load_state() {
  if [ ! -f "$DIR/secrets.env" ]; then
    for c in "$STAGING" "$PROD"; do
      if cluster_exists "$c"; then
        die "kind cluster $c is left from a demo whose directory is gone; delete it with 'kind delete cluster --name $c' and run again"
      fi
    done
    port=$(free_port) || die "no free local port between 18080 and 18199"
    ( umask 077; cat >"$DIR/secrets.env" <<EOF
PORT=$port
ADMIN_PASSWORD=$(rand 12)
DEV_PASSWORD=$(rand 12)
JWT_SECRET=$(rand 32)
TOKEN_PEPPER=$(rand 32)
STAGING_TOKEN=kbc_$(rand 24)
EOF
    )
  fi
  . "$DIR/secrets.env"
  URL="http://localhost:$PORT"
}

save_script() {
  if [ -f "$0" ] && [ "${0##*/}" = try.sh ]; then
    cmp -s "$0" "$DIR/try.sh" 2>/dev/null || cp "$0" "$DIR/try.sh"
  elif [ ! -f "$DIR/try.sh" ]; then
    curl -fsSL "https://raw.githubusercontent.com/$REPO/v$V/scripts/try.sh" -o "$DIR/try.sh"
  fi
}

install_kb() {
  if [ -n "${KBRIDGE_KB_BIN:-}" ]; then
    cp "$KBRIDGE_KB_BIN" "$DIR/bin/kb"
  elif ! "$DIR/bin/kb" --version 2>/dev/null | grep -q -e " $V " -e " v$V "; then
    curl -fsSL "https://raw.githubusercontent.com/$REPO/v$V/install.sh" -o "$DIR/install.sh" ||
      { echo "kbridge v$V was not found: is KBRIDGE_VERSION a published release?"; return 1; }
    KBRIDGE_VERSION="v$V" KBRIDGE_INSTALL_DIR="$DIR/bin" sh "$DIR/install.sh"
  fi
  "$DIR/bin/kb" --version
}

kind_config() {
  say "kind: Cluster"
  say "apiVersion: kind.x-k8s.io/v1alpha4"
  say "nodes:"
  say "  - role: control-plane"
  if [ -n "$1" ]; then
    say "    extraPortMappings:"
    say "      - {containerPort: 30080, hostPort: $1, listenAddress: 127.0.0.1}"
  fi
}

# start_cluster NAME HOSTPORT: reuse a working cluster; replace a half-made one.
start_cluster() {
  kc="$DIR/kube/$1.yaml"
  if cluster_exists "$1" && KUBECONFIG="$kc" kubectl get --raw /readyz >/dev/null 2>&1; then
    return 0
  fi
  kind delete cluster --name "$1" --kubeconfig "$kc" || true
  [ "$1" != "$STAGING" ] || rm -f "$DIR/prod-token"  # a new control plane forgets it
  kind_config "$2" | kind create cluster --name "$1" --kubeconfig "$kc" --config - --wait 120s \
    >"$DIR/kind-$1.log" 2>&1 &
  BG="$BG $!"
}

# Both clusters at once; on_int stops them, since background jobs ignore Ctrl-C.
make_clusters() {
  BG=""
  start_cluster "$STAGING" "$PORT"
  start_cluster "$PROD" ""
  rc=0
  for pid in $BG; do wait "$pid" || rc=1; done
  BG=""
  cat "$DIR"/kind-*.log 2>/dev/null || true
  return "$rc"
}

load_images() {
  for c in "$STAGING" "$PROD"; do
    kind load docker-image "ghcr.io/$REPO-connector:v$V" --name "$c"
  done
  kind load docker-image "ghcr.io/$REPO-control-plane:v$V" --name "$STAGING"
}

k() { ctx=$1; shift; kubectl --context "kind-$ctx" "$@"; }

# The demo namespace, a small deployment and a Secret, so refusals have a target.
workload() {
  k "$1" apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: $NS
  labels: {pod-security.kubernetes.io/enforce: restricted}
---
apiVersion: v1
kind: Namespace
metadata:
  name: demo
  labels: {pod-security.kubernetes.io/enforce: baseline}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: demo}
spec:
  replicas: 1
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - {name: web, image: "nginx:1.27-alpine", ports: [{containerPort: 80}]}
---
apiVersion: v1
kind: Secret
metadata: {name: db, namespace: demo}
stringData: {password: not-a-real-password}
EOF
}

workloads() { workload "$STAGING" && workload "$PROD"; }

chart() {
  if [ -n "${KBRIDGE_CHART_DIR:-}" ]; then
    echo "$KBRIDGE_CHART_DIR/$1"
  else
    echo "oci://ghcr.io/why-xn/charts/kbridge-$1 --version $V"
  fi
}

# release CTX NAME CHART FORCE ARGS...: install unless deployed (FORCE=1 upgrades).
release() {
  ctx=$1 name=$2 ch=$3 force=$4; shift 4
  st=$(helm status "$name" -n "$NS" --kube-context "kind-$ctx" 2>/dev/null | sed -n 's/^STATUS: //p')
  [ "$st" != deployed ] || [ "$force" = 1 ] || return 0
  if [ -n "$st" ] && [ "$st" != deployed ]; then
    helm uninstall "$name" -n "$NS" --kube-context "kind-$ctx" --wait
  fi
  # The charts are public: pull them with no login, since ghcr.io answers 403 to
  # a stale ghcr.io login in the user's Docker or Helm config. helm only: docker
  # and kind keep the user's Docker config, which holds their docker context.
  # shellcheck disable=SC2086 # chart() is a reference plus an optional --version
  DOCKER_CONFIG="$DIR/no-login" HELM_REGISTRY_CONFIG="$DIR/no-login/config.json" \
    helm upgrade --install "$name" $(chart "$ch") -n "$NS" --kube-context "kind-$ctx" \
    --wait --timeout 5m "$@"
}

policy() {
  cat <<EOF
roles:
  - name: admin
    rules:
      - {clusters: ["*"], namespaces: ["*"], resources: ["*"], verbs: ["*"]}
    clusterAccess:
      - {clusters: ["*"], clusterRole: cluster-admin, clusterWide: true}
  - name: developer
    rules:
      - {clusters: [staging], namespaces: [demo], resources: ["*"], verbs: ["*"]}
    clusterAccess:
      - {clusters: [staging], clusterRole: edit, namespaces: [demo]}
  - name: prod-reader
    rules:
      - clusters: [prod]
        namespaces: [demo]
        resources: [pods, deployments, replicasets, services, events, configmaps]
        verbs: [get, list, watch, describe, logs]
    clusterAccess:
      - {clusters: [prod], clusterRole: view, namespaces: [demo]}
bindings:
  - {subject: $ADMIN, roles: [admin]}
  - {subject: $DEV, roles: [developer, prod-reader]}
EOF
}

control_plane() {
  policy >"$DIR/policy.yaml"
  release "$STAGING" kbridge-control-plane control-plane 0 \
    --set auth.jwtSecret="$JWT_SECRET" --set auth.tokenPepper="$TOKEN_PEPPER" \
    --set auth.adminPassword="$ADMIN_PASSWORD" \
    --set bootstrap.connectorToken="$STAGING_TOKEN" --set bootstrap.connectorCluster=staging \
    --set-file rbac.policy="$DIR/policy.yaml"
  # A fixed NodePort: kind maps it to $PORT on this machine, and the prod
  # connector reaches gRPC through it. No port-forward to keep alive.
  k "$STAGING" apply -f - <<EOF
apiVersion: v1
kind: Service
metadata: {name: kbridge-demo-nodeport, namespace: $NS}
spec:
  type: NodePort
  selector: {app.kubernetes.io/name: kbridge-control-plane, app.kubernetes.io/instance: kbridge-control-plane}
  ports:
    - {name: http, port: 8080, targetPort: http, nodePort: 30080}
    - {name: grpc, port: 9090, targetPort: grpc, nodePort: 30090}
EOF
  i=0
  until curl -fsS "$URL/health"; do
    i=$((i + 1)); [ "$i" -lt 30 ] || return 1; sleep 2
  done
}

connector() { # CTX CLUSTER URL TOKEN FORCE
  release "$1" kbridge-connector connector "$5" --set cluster.name="$2" \
    --set controlPlane.url="$3" --set controlPlane.token="$4"
}

kb() { KBRIDGE_CLI_CONFIG="$CFG" "$DIR/bin/kb" "$@"; }

# Admin work through kb itself: the developer account and the prod token.
admin_setup() {
  CFG="$DIR/admin.yaml"
  printf '%s\n%s\n' "$ADMIN" "$ADMIN_PASSWORD" | KBRIDGE_URL="$URL" kb login
  kb admin users list | grep -q "$DEV" ||
    kb admin users create --email "$DEV" --name Dev --password "$DEV_PASSWORD"
  if [ ! -f "$DIR/prod-token" ]; then
    out=$(kb admin connector-tokens create --cluster prod --description "kbridge demo")
    ( umask 077; echo "$out" | grep -o 'kbc_[A-Za-z0-9_-]*' >"$DIR/prod-token" )
    FORCE_PROD=1
  fi
}

prod_connector() {
  connector "$PROD" prod "$GRPC_ADDR" "$(cat "$DIR/prod-token")" "$FORCE_PROD"
}

# Both connectors connected and both clusters' bindings in sync.
wait_ready() {
  CFG="$DIR/admin.yaml"
  i=0
  until [ "$(kb clusters list | grep -c connected)" -ge 2 ] &&
        [ "$(kb admin rbac status | grep -c 'in sync')" -ge 2 ]; do
    i=$((i + 1)); [ "$i" -lt 60 ] || { kb clusters list; kb admin rbac status; return 1; }
    sleep 3
  done
  kb clusters list
  kb admin rbac status
}

dev_login() {
  CFG="$DIR/config.yaml"
  printf '%s\n%s\n' "$DEV" "$DEV_PASSWORD" | KBRIDGE_URL="$URL" kb login
  kb whoami
}

write_env() {
  cat >"$DIR/env.sh" <<EOF
# Source this file to use the demo kb: . $DIR/env.sh
PATH="$DIR/bin:\$PATH"
KBRIDGE_CLI_CONFIG="$DIR/config.yaml"
export PATH KBRIDGE_CLI_CONFIG
EOF
}

summary() {
  cat <<EOF

kbridge $V is running in two kind clusters:
  $STAGING   control plane + connector "staging"
  $PROD      connector "prod"
Everything else is in $DIR (kb, configs, secrets.env, try.log).

kb is signed in as $DEV, who may change workloads in namespace demo
on staging and only read (no Secrets) in demo on prod.

kb is not on your PATH yet. Run this once in your shell:

  . $DIR/env.sh

Then try:

  1. See both clusters:
     kb clusters list
       CURRENT  NAME     STATUS
                prod     connected
                staging  connected

  2. Change something on staging (allowed):
     kb --cluster staging scale deploy/web --replicas=2 -n demo
       deployment.apps/web scaled

  3. The same change on prod (refused by kbridge, prod never sees it):
     kb --cluster prod scale deploy/web --replicas=2 -n demo
       Error: permission denied: scale deployments in namespace "demo" on cluster "prod"
       is not allowed for dev@example.com; ask a kbridge admin to extend your role

  4. Read on prod (allowed):
     kb --cluster prod get pods -n demo
       web-...   1/1   Running

  5. Read Secrets on prod (refused):
     kb --cluster prod get secrets -n demo
       Error: permission denied: get secrets in namespace "demo" on cluster "prod"
       is not allowed for dev@example.com; ask a kbridge admin to extend your role

See it from the admin side: open $URL
sign in as $ADMIN with password $ADMIN_PASSWORD
and open Audit Log. Commands 2 to 5 are there, refusals included.

Remove everything: sh $DIR/try.sh down
EOF
}

up() {
  check_requirements
  case "$DIR" in /*) ;; *) die "KBRIDGE_DEMO_DIR must be an absolute path" ;; esac
  mkdir -p "$DIR/bin" "$DIR/kube" "$DIR/no-login"
  lock
  if [ -f "$DIR/version" ] && [ "$(cat "$DIR/version")" != "$V" ]; then
    die "this demo was made with kbridge $(cat "$DIR/version"); run 'sh $DIR/try.sh down', then up again"
  fi
  echo "$V" >"$DIR/version"
  load_state
  KUBECONFIG="$DIR/kube/$STAGING.yaml:$DIR/kube/$PROD.yaml"; export KUBECONFIG
  FORCE_PROD=0
  say "kbridge $V demo in $DIR (log: $LOG)"
  step "saving this script" save_script
  step "kb CLI" install_kb
  step "two kind clusters" make_clusters
  [ -z "${KBRIDGE_LOAD_IMAGES:-}" ] || step "loading local images" load_images
  step "demo namespaces and workload" workloads
  step "control plane on staging" control_plane
  step "connector on staging" connector "$STAGING" staging "kbridge-control-plane:9090" "$STAGING_TOKEN" 0
  step "developer account and prod token" admin_setup
  step "connector on prod" prod_connector
  step "connectors connected and in sync" wait_ready
  step "signing in as $DEV" dev_login
  write_env
  summary
}

status() {
  [ -f "$DIR/secrets.env" ] || { say "no demo in $DIR: run 'sh try.sh up'"; return 0; }
  . "$DIR/secrets.env"
  kind get clusters 2>/dev/null | grep "^kbridge-demo-" || say "no demo clusters"
  CFG="$DIR/config.yaml"
  kb clusters list || true
  say "console: http://localhost:$PORT"
}

down() {
  command -v kind >/dev/null 2>&1 || die "kind is not installed: cannot delete the demo clusters"
  found=0
  for c in "$STAGING" "$PROD"; do
    if cluster_exists "$c"; then
      kind delete cluster --name "$c" --kubeconfig "$DIR/kube/$c.yaml" >/dev/null 2>&1
      say "deleted kind cluster $c"; found=1
    fi
  done
  if [ -d "$DIR" ]; then
    rm -rf "$DIR"; say "deleted $DIR"; found=1
  fi
  if [ "$found" = 1 ]; then
    say "The demo is removed, this script with it. Your kubeconfig and ~/.kbridge were not touched."
  else
    say "nothing to remove"
  fi
}

exec 3>&1 4>&2
case "${1:-up}" in
  up) trap on_exit EXIT; trap on_int INT TERM; up ;;
  status) status ;;
  down) down ;;
  -h|--help|help) usage ;;
  *) usage >&2; exit 2 ;;
esac
