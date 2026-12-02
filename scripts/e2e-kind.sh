#!/bin/bash
# E2E test script using Kind (Kubernetes in Docker)
# This script manages Kind cluster lifecycle and runs e2e tests

set -e

CLUSTER_NAME="kbridge-e2e-test"
CONTROL_PLANE_PORT="${CONTROL_PLANE_PORT:-8080}"
GRPC_PORT="${GRPC_PORT:-9090}"
NOTIFY_PORT="${NOTIFY_PORT:-18999}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
BIN_DIR="${PROJECT_ROOT}/bin"
CONFIG_DIR="${PROJECT_ROOT}/tests/e2e/config"
LOG_DIR="${PROJECT_ROOT}/tests/e2e/logs"

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m' # No Color

log_info() {
    echo -e "${GREEN}[INFO]${NC} $1"
}

log_warn() {
    echo -e "${YELLOW}[WARN]${NC} $1"
}

log_error() {
    echo -e "${RED}[ERROR]${NC} $1"
}

check_dependencies() {
    log_info "Checking dependencies..."

    if ! command -v kind &> /dev/null; then
        log_error "kind is not installed. Install it from https://kind.sigs.k8s.io/"
        exit 1
    fi

    if ! command -v kubectl &> /dev/null; then
        log_error "kubectl is not installed."
        exit 1
    fi

    if ! command -v docker &> /dev/null; then
        log_error "docker is not installed."
        exit 1
    fi

    if ! command -v helm &> /dev/null; then
        log_error "helm is not installed."
        exit 1
    fi

    log_info "All dependencies found."
}

create_cluster() {
    log_info "Creating Kind cluster: ${CLUSTER_NAME}..."

    # Check if cluster already exists
    if kind get clusters 2>/dev/null | grep -q "^${CLUSTER_NAME}$"; then
        log_warn "Cluster ${CLUSTER_NAME} already exists. Deleting it first..."
        kind delete cluster --name "${CLUSTER_NAME}"
    fi

    # Create Kind cluster with config
    cat <<EOF | kind create cluster --name "${CLUSTER_NAME}" --config=-
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
EOF

    log_info "Kind cluster created successfully."

    # Wait for cluster to be ready
    log_info "Waiting for cluster to be ready..."
    kubectl wait --for=condition=Ready nodes --all --timeout=120s

    log_info "Cluster is ready."
}

delete_cluster() {
    log_info "Deleting Kind cluster: ${CLUSTER_NAME}..."

    if kind get clusters 2>/dev/null | grep -q "^${CLUSTER_NAME}$"; then
        kind delete cluster --name "${CLUSTER_NAME}"
        log_info "Cluster deleted."
    else
        log_warn "Cluster ${CLUSTER_NAME} does not exist."
    fi
}

build_binaries() {
    log_info "Building binaries..."
    cd "${PROJECT_ROOT}"
    make build
    docker build -f build/connector.Dockerfile -t kbridge-connector:e2e .
    kind load docker-image kbridge-connector:e2e --name "${CLUSTER_NAME}"
    log_info "Binaries built successfully."
}

# Gateway of the kind docker network: where the in-cluster connector reaches the host.
kind_gateway() {
    docker network inspect kind -f '{{range .IPAM.Config}}{{if .Gateway}}{{.Gateway}}{{"\n"}}{{end}}{{end}}' | grep -v ':' | head -1
}

start_control_plane() {
    log_info "Starting control plane..."

    mkdir -p "${LOG_DIR}"
    mkdir -p "${CONFIG_DIR}"

    # Create control plane config
    cat > "${CONFIG_DIR}/control-plane.yaml" <<EOF
server:
  http_port: ${CONTROL_PLANE_PORT}
  grpc_port: ${GRPC_PORT}
database:
  driver: sqlite
  path: /tmp/kbridge-e2e.db
auth:
  jwt_secret: "e2e-test-secret-not-for-production"
  access_token_expiry: 24h
  refresh_token_expiry: 168h
  admin_email: admin@e2e.test
  admin_password: e2e-password
  admin_name: E2E Admin
audit:
  retention_days: 1
  cleanup_interval: 24h
bootstrap:
  connector_token: "dev-token"
  connector_cluster: "${CLUSTER_NAME}"
rbac:
  policy_file: "${CONFIG_DIR}/rbac.yaml"
grants:
  notify:
    # TestGrantNotifications listens here and verifies the signed payload.
    - url: "http://localhost:${NOTIFY_PORT}/hook"
      format: json
      secret_file: "${CONFIG_DIR}/notify-secret"
EOF
    # The signing secret is mounted from a file, as a production install would.
    printf 'e2e-notify-secret\n' > "${CONFIG_DIR}/notify-secret"

    # Create RBAC policy: the e2e admin gets full access; the developer may do
    # anything in e2e-dev; everyone else is a viewer. clusterAccess is what the
    # connector binds in the cluster for each role's kbridge:<email> users.
    cat > "${CONFIG_DIR}/rbac.yaml" <<EOF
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
  - name: developer
    rules:
      - clusters: ["*"]
        namespaces: ["e2e-dev"]
        resources: ["*"]
        verbs: ["*"]
    clusterAccess:
      - clusters: ["*"]
        clusterRole: edit
        namespaces: ["e2e-dev"]
  - name: prodlike
    rules:
      - clusters: ["*"]
        namespaces: ["e2e-grant"]
        resources: ["*"]
        verbs: ["*"]
    clusterAccess:
      - clusters: ["*"]
        clusterRole: edit
        namespaces: ["e2e-grant"]
        requiresGrant: true
bindings:
  - subject: admin@e2e.test
    roles: ["admin"]
  - subject: developer@e2e.test
    roles: ["viewer", "developer", "prodlike"]
EOF

    # Fail fast (with a clear message) if the port is already taken by something
    # else — otherwise the readiness probe below would latch onto the imposter.
    if curl -fsS "http://localhost:${CONTROL_PLANE_PORT}/health" >/dev/null 2>&1; then
        log_error "Port ${CONTROL_PLANE_PORT} is already serving HTTP — another process is using it."
        log_error "Free it or re-run with: CONTROL_PLANE_PORT=<free-port> GRPC_PORT=<free-port> make test-e2e"
        exit 1
    fi

    # Start control plane in background
    "${BIN_DIR}/kbridge-control-plane" --config "${CONFIG_DIR}/control-plane.yaml" > "${LOG_DIR}/control-plane.log" 2>&1 &
    CONTROL_PLANE_PID=$!
    echo "${CONTROL_PLANE_PID}" > "${LOG_DIR}/control-plane.pid"

    # Wait for control plane to be ready. Probe with --fail and confirm the body is our
    # health payload, so a foreign service on the port can't masquerade as ready.
    log_info "Waiting for control plane to be ready..."
    for i in {1..30}; do
        if ! kill -0 "${CONTROL_PLANE_PID}" 2>/dev/null; then
            log_error "Control plane process exited during startup. Log:"
            cat "${LOG_DIR}/control-plane.log"
            exit 1
        fi
        if curl -fsS "http://localhost:${CONTROL_PLANE_PORT}/health" 2>/dev/null | grep -q '"status":"healthy"'; then
            log_info "Control plane is ready (PID: ${CONTROL_PLANE_PID})."
            return 0
        fi
        sleep 1
    done

    log_error "Control plane failed to start. Check ${LOG_DIR}/control-plane.log"
    cat "${LOG_DIR}/control-plane.log"
    exit 1
}

login_control_plane() {
    log_info "Logging in to control plane..."
    RESPONSE=$(curl -s -X POST "http://localhost:${CONTROL_PLANE_PORT}/auth/login" \
        -H "Content-Type: application/json" \
        -d '{"email":"admin@e2e.test","password":"e2e-password"}')
    AUTH_TOKEN=$(echo "${RESPONSE}" | grep -o '"access_token":"[^"]*"' | cut -d'"' -f4)
    if [ -z "${AUTH_TOKEN}" ]; then
        log_error "Failed to login. Response: ${RESPONSE}"
        exit 1
    fi
    log_info "Login successful."
}

stop_control_plane() {
    log_info "Stopping control plane..."

    if [ -f "${LOG_DIR}/control-plane.pid" ]; then
        PID=$(cat "${LOG_DIR}/control-plane.pid")
        if kill -0 "${PID}" 2>/dev/null; then
            kill "${PID}" 2>/dev/null || true
            sleep 1
            kill -9 "${PID}" 2>/dev/null || true
            log_info "Control plane stopped."
        fi
        rm -f "${LOG_DIR}/control-plane.pid"
    fi
}

start_connector() {
    log_info "Starting connector..."

    helm upgrade --install kbridge-connector charts/connector -n kbridge --create-namespace --wait --timeout 120s \
        --set image.repository=kbridge-connector --set image.tag=e2e --set image.pullPolicy=Never \
        --set controlPlane.url="$(kind_gateway):${GRPC_PORT}" --set controlPlane.token=dev-token \
        --set cluster.name="${CLUSTER_NAME}" \
        --set 'accessCeiling.clusterRoles={view,edit,cluster-admin}' --set accessCeiling.clusterWide=true \
        --set sync.interval=10s

    # Wait for connector to register
    log_info "Waiting for connector to register..."
    for i in {1..30}; do
        CLUSTERS=$(curl -s -H "Authorization: Bearer ${AUTH_TOKEN}" "http://localhost:${CONTROL_PLANE_PORT}/api/v1/clusters" 2>/dev/null || echo "{}")
        if echo "${CLUSTERS}" | grep -q "${CLUSTER_NAME}"; then
            log_info "Connector registered successfully."
            return 0
        fi
        sleep 1
    done

    log_error "Connector failed to register. Connector pod logs:"
    kubectl -n kbridge logs deploy/kbridge-connector --tail=50
    exit 1
}

# Namespaces the policy and tests refer to; the connector binds users from policy.
create_e2e_namespaces() {
    log_info "Creating e2e namespaces..."
    kubectl create namespace e2e-dev
    kubectl create namespace e2e-nobind
    kubectl create namespace e2e-nopsa
    kubectl create namespace e2e-grant
    kubectl label namespace e2e-dev pod-security.kubernetes.io/enforce=baseline
    kubectl label namespace e2e-grant pod-security.kubernetes.io/enforce=baseline
}

# Tests must not race the connector's first reconcile.
wait_rbac_sync() {
    log_info "Waiting for the connector to sync cluster RBAC..."
    for i in {1..60}; do
        if "${BIN_DIR}/kb" admin rbac status 2>/dev/null | grep "^${CLUSTER_NAME} " | grep -q "in sync"; then
            log_info "Cluster RBAC in sync."
            return 0
        fi
        sleep 1
    done
    log_error "Cluster RBAC did not sync:"
    "${BIN_DIR}/kb" admin rbac status || true
    kubectl -n kbridge logs deploy/kbridge-connector --tail=50
    exit 1
}

stop_connector() {
    log_info "Stopping connector..."
    helm uninstall kbridge-connector -n kbridge --ignore-not-found 2>/dev/null || true
}

setup_cli_config() {
    log_info "Setting up CLI config..."

    # Create CLI config directory
    mkdir -p "${HOME}/.kbridge"

    # Backup existing config if present
    if [ -f "${HOME}/.kbridge/config.yaml" ]; then
        cp "${HOME}/.kbridge/config.yaml" "${HOME}/.kbridge/config.yaml.backup"
    fi

    # Create CLI config for e2e tests
    cat > "${HOME}/.kbridge/config.yaml" <<EOF
control_plane_url: "http://localhost:${CONTROL_PLANE_PORT}"
current_cluster: ""
token: "${AUTH_TOKEN}"
refresh_token: ""
EOF

    log_info "CLI config created."
}

restore_cli_config() {
    log_info "Restoring CLI config..."

    if [ -f "${HOME}/.kbridge/config.yaml.backup" ]; then
        mv "${HOME}/.kbridge/config.yaml.backup" "${HOME}/.kbridge/config.yaml"
        log_info "CLI config restored from backup."
    else
        rm -f "${HOME}/.kbridge/config.yaml"
        log_info "CLI config removed (no backup existed)."
    fi
}

cleanup() {
    log_info "Cleaning up..."
    stop_connector
    stop_control_plane
    restore_cli_config
    delete_cluster
    rm -f /tmp/kbridge-e2e.db
    rm -rf "${LOG_DIR}" "${CONFIG_DIR}"
    log_info "Cleanup complete."
}

run_tests() {
    log_info "Running e2e tests..."

    cd "${PROJECT_ROOT}"

    # Run Go e2e tests
    go test -v -timeout 20m -tags=e2e ./tests/e2e/... -control-plane-url="http://localhost:${CONTROL_PLANE_PORT}" -grpc-addr="localhost:${GRPC_PORT}" -cluster-name="${CLUSTER_NAME}" -bin-dir="${BIN_DIR}" -notify-port="${NOTIFY_PORT}"

    log_info "All e2e tests passed!"
}

# Main execution
main() {
    case "${1:-}" in
        setup)
            check_dependencies
            create_cluster
            build_binaries
            start_control_plane
            login_control_plane
            create_e2e_namespaces
            start_connector
            setup_cli_config
            wait_rbac_sync
            log_info "E2E environment is ready!"
            log_info "Control plane: http://localhost:${CONTROL_PLANE_PORT}"
            log_info "Cluster: ${CLUSTER_NAME}"
            # Remove trap so cleanup doesn't run
            trap - EXIT
            ;;
        teardown)
            # Don't trap, just run cleanup
            trap - EXIT
            cleanup
            ;;
        cluster-up)
            # Create the Kind cluster only (no services)
            check_dependencies
            create_cluster
            ;;
        cluster-down)
            # Delete the Kind cluster only
            trap - EXIT
            delete_cluster
            ;;
        test)
            # Set trap for cleanup on exit
            trap cleanup EXIT
            check_dependencies
            create_cluster
            build_binaries
            start_control_plane
            login_control_plane
            create_e2e_namespaces
            start_connector
            setup_cli_config
            wait_rbac_sync
            run_tests
            # cleanup happens via trap
            ;;
        *)
            echo "Usage: $0 {setup|teardown|test}"
            echo ""
            echo "Commands:"
            echo "  setup         - Create Kind cluster and start services (for manual testing)"
            echo "  teardown      - Stop services and delete Kind cluster"
            echo "  test          - Run full e2e test suite"
            echo "  cluster-up    - Create the Kind cluster only"
            echo "  cluster-down  - Delete the Kind cluster only"
            exit 1
            ;;
    esac
}

main "$@"
