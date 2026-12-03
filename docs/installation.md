# Installation

kbridge has three components: the **control plane** service, the cluster **connector**,
and the **CLI** (`kb`). The control plane and connector are long-running; the CLI runs
on user machines. [Try it on your machine](#try-it-on-your-machine) builds a
two-cluster demo with one command; the quick start below puts the control plane
and one connector on one cluster; [Other ways to install](#other-ways-to-install)
covers the rest.

## Try it on your machine

To see kbridge work before installing it anywhere, one command builds a demo
with two kind clusters, with no prompts:

```bash
curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/v0.4.0-alpha.1/scripts/try.sh | sh
```

It needs Docker (running), [kind](https://kind.sigs.k8s.io/), Helm 3.8+,
`kubectl`, `curl` and `tar`, and checks for all of them first. It:

- creates the kind clusters `kbridge-demo-staging`, with the control plane and
  a connector registered as `staging`, and `kbridge-demo-prod`, with a
  connector registered as `prod` that reaches the control plane over the
  `kind` docker network;
- loads a policy in which `dev@example.com` may change workloads in the
  namespace `demo` on `staging` and only read it (no Secrets) on `prod`;
- generates the admin password, the JWT secret and the connector tokens, and
  keeps them in `~/kbridge-demo/secrets.env` (mode 600);
- downloads `kb` into `~/kbridge-demo/bin` and signs it in as the developer;
- serves the console on the first free local port from 18080, through the
  kind node, so nothing keeps running in the background;
- ends by printing five commands to try, the console address, the admin
  password, and how to remove it.

It touches nothing else: not your kubeconfig or its current context, not
`~/.kbridge`, and no other cluster. Set `KBRIDGE_DEMO_DIR` to use another
directory than `~/kbridge-demo`. Running it again prints the summary again,
and continues a run that was stopped. `sh ~/kbridge-demo/try.sh status` shows
what is running, and `sh ~/kbridge-demo/try.sh down` deletes the two clusters
and the directory, the script's copy with it.

The quick start below does the same by hand, on one cluster, so you see each
part.

<a id="helm-kubernetes"></a>

## Quick start (Helm, one cluster)

> **You need:**
> - a Kubernetes cluster (kind works);
> - `kubectl` configured for it;
> - Helm 3.8+;
> - the `kb` CLI:
>   `curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/master/install.sh | sh`
>   (see [CLI installation](#cli-installation) for other ways).

This quick start installs the control plane and a connector into one cluster, in
the namespace `kbridge`. The connector authenticates to the control plane with a
**connector token**. There is one per cluster, and the connector will not register
without it, so the order is: install the control plane, create the token, then
install the connector with it.

Charts are published as OCI artifacts to `oci://ghcr.io/why-xn/charts` on every
release, so no `helm repo add` is needed: Helm 3.8+ installs them from the URL. Pin `--version` to the release you
want: the chart version is the release tag without the `v`. From a clone of
this repository, replace the `oci://…` reference with `./charts/control-plane`
or `./charts/connector` and drop `--version`.

If `helm install` fails with `Error: failed to authorize: failed to fetch oauth
token: … 403 Forbidden`, your machine holds an expired ghcr.io login, which
Helm sends although the charts are public: run `docker logout ghcr.io` (and
`helm registry logout ghcr.io` if you signed in with Helm), then install again.

### Step 1: Install the control plane

```bash
kubectl create namespace kbridge
kubectl label namespace kbridge pod-security.kubernetes.io/enforce=restricted

# Change the secrets for any real deployment; note the admin password
ADMIN_PASSWORD="$(openssl rand -hex 12)"; echo "admin password: $ADMIN_PASSWORD"
helm install kbridge-control-plane oci://ghcr.io/why-xn/charts/kbridge-control-plane \
  -n kbridge --version 0.4.0-alpha.1 \
  --set auth.jwtSecret="$(openssl rand -hex 32)" \
  --set auth.adminPassword="$ADMIN_PASSWORD"
kubectl -n kbridge rollout status deploy/kbridge-control-plane
```

### Step 2: Create the connector token

Reach the control plane from your machine (leave this running in another
terminal):

```bash
kubectl -n kbridge port-forward svc/kbridge-control-plane 8080:8080
```

Log in as the seeded admin, then create one token per cluster. `kb login`
asks for the control plane URL (`http://localhost:8080`), the email
(`auth.adminEmail`, default `admin@kbridge.local`) and the password from
step 1:

```bash
kb login
kb admin connector-tokens create --cluster prod-us-east
# Connector token for cluster "prod-us-east" created.
#
#   kbc_xxxxxxxxxxxxxxxxxxxx
#
# Store it now — it cannot be retrieved again. ...
```

The secret is shown only at creation. `kb admin connector-tokens list` shows
prefixes, never the secret; if it is lost, revoke it and create another. The
same token can also be created through `POST /api/v1/admin/connector-tokens` or
seeded through the control plane's `bootstrap` config (see the
[admin guide](admin.md)).

### Step 3: Install the connector

```bash
helm install kbridge-connector oci://ghcr.io/why-xn/charts/kbridge-connector \
  -n kbridge --version 0.4.0-alpha.1 \
  --set controlPlane.url=kbridge-control-plane.kbridge.svc:9090 \
  --set controlPlane.token=kbc_xxxxxxxxxxxxxxxxxxxx \
  --set cluster.name=prod-us-east
```

`cluster.name` must match the `--cluster` the token was created for.

- **In production**, keep the token in a Kubernetes Secret and point the chart
  at it with `controlPlane.existingSecret` instead of `--set controlPlane.token`.
  The [production guide](production-install.md) shows that flow. The
  [admin console](console.md) gives the same commands to copy
  (`kubectl create secret` and
  `helm install … --set controlPlane.existingSecret=kbridge-connector-secrets`)
  for a cluster waiting for its connector and for a token created on its
  Connector Tokens screen.
- **The connector always protects its own namespace**: users cannot exec into,
  read logs of, port-forward to or read Secrets in `kbridge` through kbridge.
  A cluster-wide list such as `kb get pods -A` still shows its pods.
- **For a connector in another cluster**, create and label the `kbridge`
  namespace there first, and set `controlPlane.url` to an address that cluster
  can reach (see the [production guide](production-install.md)).

### Step 4: Label namespaces where kbridge grants `edit`

The default policy grants only `view` and `cluster-admin`, so the quick start
needs no label. Do this when you add a role whose `clusterAccess` binds `edit`
(or any role that can create pods) in a namespace:

```bash
kubectl label ns <ns> pod-security.kubernetes.io/enforce=baseline
```

Without the label the connector refuses that binding and `kb admin rbac status`
shows the command to fix it.

### Step 5: See a refusal and the audit trail

Create a developer with a password of at least 12 characters. Nothing in the
policy binds them, so they get the default role, `viewer`, which may read but
not change anything:

```bash
kb admin users create --email dev@example.com --name Dev --password <pw>
```

Log in as them (`kb login` asks for the email, `dev@example.com`, and the
password) and try to delete a pod:

```bash
kb logout
kb login
kb clusters use prod-us-east
kb delete pod x -n kube-system
# Error: permission denied: delete pods in namespace "kube-system" on cluster "prod-us-east" is not allowed for dev@example.com; ask a kbridge admin to extend your role
```

kbridge refused it at the control plane, so it never reached the cluster.
Log back in as the admin (`admin@kbridge.local` and the password from step
1) and find the attempt in the audit log:

```bash
kb logout
kb login
kb admin audit --status denied
# TIME                  USER             CLUSTER       STATUS  EXIT  COMMAND
# 2026-11-19T04:17:38Z  dev@example.com  prod-us-east  denied  -     delete pod x -n kube-system
#
# Showing 1 of 1 entries.
```

Open the admin console at [http://localhost:8080/](http://localhost:8080/),
through the port-forward from step 2, and sign in as the admin. Its Audit Log
screen shows the same entry; click its time to see the message the user got.
See [console.md](console.md).

## Verifying

With the port-forward from step 2 still running:

```bash
curl http://localhost:8080/health   # {"status":"healthy","version":"v0.4.0-alpha.1"}
kb clusters list                    # prod-us-east  connected
kb clusters use prod-us-east
kb get pods                         # runs as kbridge:admin@kbridge.local
```

## Next

- [Production install](production-install.md): Secrets, TLS, and connectors in other clusters.
- [RBAC](rbac.md): give users real roles instead of the default `viewer`.
- [Admin guide](admin.md#onboard-a-user): onboard a user from start to finish.
- [Admin console](console.md): what each screen shows.

Before exposing the control plane to users, work through the
[Security Hardening Guide](security.md). For backup, upgrade, and troubleshooting
procedures, see the [Operations Guide](operations.md).

## Other ways to install

### CLI installation

#### One-liner installer (Linux / macOS)

```bash
curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/master/install.sh | sh
```

Or fetch the script with `wget`. The installer itself downloads the release
with `curl`, so `curl` must be installed either way:

```bash
wget -qO- https://raw.githubusercontent.com/why-xn/kbridge/master/install.sh | sh
```

The installer auto-detects the newest stable release, and falls back to the
newest pre-release (with a warning) when no stable release exists — which is the
case while kbridge is in alpha. To pin a version:

```bash
curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/master/install.sh \
  | KBRIDGE_VERSION=v0.4.0-alpha.1 sh
```

The default directory is `/usr/local/bin`, which usually needs `sudo`; the
installer asks for it when the directory is not writable. To install somewhere
on your own `PATH` instead:

```bash
curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/master/install.sh \
  | KBRIDGE_INSTALL_DIR="$HOME/.local/bin" sh
```

The installer downloads `kb_<version>_<os>_<arch>.tar.gz` and a `checksums.txt`
file from the GitHub release, verifies the SHA-256 checksum before extracting
(with `sha256sum`, or `shasum` on macOS), and places the `kb` binary in the
install directory.

#### Manual download

The release assets are archives, `kb_<version>_<os>_<arch>.tar.gz` for Linux
and macOS and `.zip` for Windows, plus `checksums.txt`. Download the one for
your platform and the checksums file from the
[GitHub Releases page](https://github.com/why-xn/kbridge/releases), then:

```bash
sha256sum -c --ignore-missing checksums.txt   # macOS: shasum -a 256 -c --ignore-missing checksums.txt
tar -xzf kb_<version>_<os>_<arch>.tar.gz kb
install -m 0755 kb ~/.local/bin/kb            # or anywhere on your PATH
```

#### Go install (fallback)

```bash
go install github.com/why-xn/kbridge/cmd/kb@latest
```

This requires Go 1.25+ and places `kb` in `$GOPATH/bin`. It builds the newest
tagged release, but without version stamping: `kb --version` prints `dev`.
Prefer the installer when you need to report a version.

### Docker

Multi-stage, CGO-free images (the connector image bundles `kubectl`):

```bash
make docker                                  # builds all three images
make docker IMAGE_PREFIX=ghcr.io/acme VERSION=v0.4.0-alpha.1
```

Images are tagged with `git describe` (`dev` outside a git checkout), never
`latest`; set `VERSION` to choose. `make docker VERSION=local` produces
`kbridge-control-plane:local`, `kbridge-connector:local` and `kbridge:local`.

To run the published control plane image, start from the example config and
change three things, which the commands below do:

- **Paths.** The example config's paths do not exist in the image, so the
  `sed` points the database at the `kbridge` user's home on a volume, and the
  policy file is mounted next to the config.
- **The connector token.** The example config seeds a connector token,
  `dev-token`, which anyone who reads the file could use. The `sed` clears it,
  so you create real tokens with `kb admin connector-tokens create`.
- **The admin password.** The example config seeds the admin
  `admin@kbridge.local` with the password `admin123`, only while no user with
  that email exists. The `docker run` sets a random one on first start and
  saves it in `admin-password.txt`.

```bash
sed -e 's#path: kbridge.db#path: /home/kbridge/kbridge.db#' \
    -e 's#policy_file: "configs/rbac.yaml"#policy_file: "/etc/kbridge/rbac.yaml"#' \
    -e 's#connector_token: "dev-token"#connector_token: ""#' \
    configs/control-plane.yaml > control-plane.docker.yaml
docker volume create kbridge-data
docker run -d --name kbridge-control-plane -p 8080:8080 -p 9090:9090 \
  -e KBRIDGE_JWT_SECRET="$(openssl rand -hex 32)" \
  -e KBRIDGE_ADMIN_PASSWORD="$(openssl rand -hex 16 | tee admin-password.txt)" \
  -v kbridge-data:/home/kbridge \
  -v "$PWD/control-plane.docker.yaml:/etc/kbridge/control-plane.yaml:ro" \
  -v "$PWD/configs/rbac.yaml:/etc/kbridge/rbac.yaml:ro" \
  ghcr.io/why-xn/kbridge-control-plane:v0.4.0-alpha.1
sleep 3
curl http://localhost:8080/health   # {"status":"healthy","version":"v0.4.0-alpha.1"}
```

Sign in as `admin@kbridge.local` with the password saved in
`admin-password.txt`. Setting the variable on a later start does not reset the
password, because the admin already exists. `docker logs kbridge-control-plane`
shows the log; `docker rm -f kbridge-control-plane` stops it and keeps the
`kbridge-data` volume.

Use the tag from `make docker` in place of the published image to run a local
build.

### Run from source (contributors)

Requires Go 1.25+, `kubectl`, and access to a Kubernetes cluster.

```bash
make build      # builds bin/kb (+ kbridge symlink), bin/kbridge-control-plane, bin/kbridge-connector
```

Run the control plane and a connector with the example configs. The control
plane needs a JWT secret of at least 32 characters, and the connector needs a
kubeconfig when it runs outside a pod:

```bash
export KBRIDGE_JWT_SECRET="$(openssl rand -hex 32)"
./bin/kbridge-control-plane --config configs/control-plane.yaml

# In configs/connector.yaml, uncomment the kubernetes: block and set kubeconfig:
# to the absolute path of your kubeconfig, then:
./bin/kbridge-connector --config configs/connector.yaml
```

Log in as the admin seeded from `control-plane.yaml` (`admin@kbridge.local` /
`admin123` in the example config; change `admin_password` for any real
deployment) and use the cluster the example config names:

```bash
./bin/kb login   # http://localhost:8080, admin@kbridge.local / admin123
./bin/kb clusters list
./bin/kb clusters use dev-cluster
./bin/kb get pods -A
```

The admin can also open the [admin console](console.md) at `http://localhost:8080/`.

## Uninstall

[operations.md](operations.md#uninstall) has the commands, and what each
cluster keeps unless you delete it. Back up first. The control plane's data
volume is kept when it is uninstalled, and a reinstall with the same release
name and namespace uses it again; deleting the namespace deletes it. Reinstall
with the same `auth.jwtSecret`, or every connector token and user token stops
working.

## Connector chart values

Every connector chart value, with its default, is listed in
[configuration.md](configuration.md#connector-chart-values).
