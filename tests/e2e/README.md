# End-to-End Tests

This directory contains end-to-end tests for kbridge using Kind (Kubernetes in Docker).

## Prerequisites

- Docker installed and running
- [Kind](https://kind.sigs.k8s.io/) installed
- kubectl installed
- [Helm](https://helm.sh/) installed (the connector is installed from `charts/connector`)
- Go 1.21+

## Running Tests

### Full E2E Test Suite

Run the complete e2e test suite:

```bash
make test-e2e
```

This will:
1. Create a Kind cluster
2. Build all binaries and the connector image, and load the image into Kind
3. Start the control plane (on the host)
4. Install the connector in the cluster as a pod from the Helm chart `charts/connector`; it dials the host control plane through the `kind` docker network gateway
5. Run all e2e tests
6. Clean up everything

### Manual Testing Setup

For manual testing or debugging, you can set up the environment without running tests:

```bash
# Setup the environment (Kind cluster, control plane, connector)
make e2e-setup

# Now you can manually run CLI commands
./bin/kbridge clusters list
./bin/kbridge clusters use kbridge-e2e-test
./bin/kbridge kubectl get pods -A

# When done, tear down the environment
make e2e-teardown
```

### Running Individual Tests

With the environment set up via `make e2e-setup`, you can run individual tests:

```bash
go test -v -tags=e2e ./tests/e2e/... -run TestCLIClustersList
```

## Test Coverage

The e2e tests cover:

### Control Plane
- Health check endpoint
- Cluster listing API

### Connector
- Registration with the control plane
- Heartbeat keeping connection alive

### CLI Commands
- `kbridge clusters list` - Lists all clusters
- `kbridge clusters ls` - Alias for list
- `kbridge clusters use <name>` - Selects a cluster
- `kbridge status` - Shows current status
- `kbridge kubectl <args>` - Executes kubectl commands
- `kbridge k <args>` - Alias for kubectl
- Help commands for all subcommands

### kubectl Operations
- `get pods -A` - List all pods across namespaces
- `get nodes` - List cluster nodes
- `get namespaces` - List namespaces
- Non-zero exit code handling

### kubectl edit Operations
The edit tests use mock editor scripts via the `KUBE_EDITOR` environment variable to simulate interactive editing:

- **TestKubectlEditConfigMap** - Edit a ConfigMap, verify value changes are persisted
- **TestKubectlEditDeployment** - Edit a Deployment, verify container image changes
- **TestKubectlEditService** - Edit a Service, verify port configuration changes
- **TestKubectlEditWithSlashFormat** - Test `edit configmap/name` syntax
- **TestKubectlEditCancel** - Exit editor without changes, verify no modifications
- **TestKubectlEditResourceNotFound** - Attempt to edit non-existent resource, verify error
- **TestKubectlEditInvalidYAML** - Introduce invalid YAML, verify rejection and data preservation
- **TestKubectlEditNamespaceFlags** - Test `--namespace=` flag format

### Console
- **TestConsole** - the console's HTTP routes and static assets. CI checks
  nothing in the browser: that a new token is shown once and never lands in
  browser storage is checked by hand, in a headless browser, before a release.

## Logs

When running tests, logs are stored in `tests/e2e/logs/`:
- `control-plane.log` - control plane logs

The connector runs as a pod in the `kbridge` namespace, so its logs come from the cluster:

```bash
kubectl -n kbridge logs deploy/kbridge-connector
```

## Configuration

Test configuration files are stored in `tests/e2e/config/`:
- `control-plane.yaml` - control plane config

These directories are cleaned up automatically after tests.

## Troubleshooting

### Tests fail to start

1. Ensure Docker is running
2. Ensure Kind is installed: `kind version`
3. Check for port conflicts on 8080 (HTTP) and 9090 (gRPC)

### Cluster creation fails

```bash
# Check existing Kind clusters
kind get clusters

# Delete stale cluster manually
kind delete cluster --name kbridge-e2e-test
```

### View test logs

```bash
# View control plane logs
cat tests/e2e/logs/control-plane.log

# View connector (pod) logs
kubectl -n kbridge logs deploy/kbridge-connector
```
