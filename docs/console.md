# Admin console

The console is the web view of your kbridge installation for admins. It shows
cluster health, the audit log, connector tokens, users, and roles, and it creates
and revokes users and tokens. Roles come from the policy file and are only
shown here.

Open `https://<control-plane>/`.

## Who can use it

Only kbridge admin accounts: the account seeded from `auth.admin_*` on first
startup. The policy's `admin` role governs kubectl access only and does not
open the console. Sign in with your kbridge email and password. Anyone else is
told to use `kb login`.

The session lives in the browser tab. It ends when you close the tab, sign
out, or the refresh token expires (`auth.refresh_token_expiry`, 168h by
default). The console then asks you to sign in again.

## Screens

- **Clusters** (the landing page): each cluster's connection state, the last
  heartbeat of its connected connector, and whether its RBAC bindings match the
  policy. A disconnected cluster shows when its connector was last heard from
  (`Disconnected · heartbeat 3 min ago`), or `heartbeat never` if the control
  plane has restarted since. A cluster whose connector has never connected shows
  `Waiting for connector · no heartbeat yet` and the commands to create a token and
  install the connector. Connected clusters are listed first, then disconnected
  ones, then those waiting for a connector. The page refreshes on its own.
- **Audit Log**: every command attempt, newest first. It opens on the Last 24
  Hours; pick Any Time, Last Hour, Last 7 Days or a custom range for more.
  Filter by user, cluster, namespace, time, command text, and status with the
  tabs All, Success, Denied, Failed and Canceled; entries with status
  `timeout` appear only under All. Click a row for details, including the
  message shown to the user on a denial. The log follows new entries while you
  view the first page, and you can export the filtered rows as CSV, up to the
  first 10,000.
- **Connector Tokens**: one row per token with cluster, prefix, state, last use,
  and expiry. It opens on the Active tokens; the Revoked and All tabs show the
  rest. A connector token connects one cluster; nobody signs in with it, and `kb`
  refuses it. **New Token for a Cluster** creates one (a new cluster name
  registers the cluster) and shows it once, with the `kubectl create secret`
  command that stores it for the connector chart's `controlPlane.existingSecret`.
  **Revoke** ends a token at once: a connector connected with it is disconnected.
- **Users**: each account with its policy roles, how it signs in, the clusters
  and namespaces those roles allow, its last command, and its denied commands
  in the last seven days. A role that lists the `auth` verb shows as
  `read-write`, because `kubectl auth reconcile` writes RBAC. The default
  `viewer` lists `auth` for `kb auth whoami`, so it shows `read-write`
  although the cluster's `view` role refuses every write.
  - The **Sign-in** column says `Password` or `Token`. For a token user it
    shows the token's prefix, when it expires and was last used, and a badge
    when it is revoked, expired, expiring within 7 days, or rotating (with
    the old token's prefix and when it ends).
  - **New User** creates a person, who signs in with a first password of at
    least 12 characters, or an AI agent, which gets a user token (`kbu_…`)
    that expires in 7, 30, 90 or 365 days. The new user can run commands in
    a cluster within a minute, once the connector's next binding sync has run;
    see [agents.md](agents.md).
  - **Rotate** issues a token user a new token; the old one keeps working for
    the grace you pick (none, 1 hour, 24 hours, or 7 days), so the AI agent
    does not stop while you deploy the new one. **Revoke** ends every token of
    the user at once; the account stays, and Rotate issues a new token.
  - **Delete** removes an account after a confirmation. The seeded admin
    account cannot be deleted. Audit entries stay.
- **Roles**: one card per role in the loaded policy: what kbridge allows
  (clusters, namespaces, resources, verbs), what the connector binds in the
  cluster (`clusterAccess`), the binding subjects that hold it, and the
  default role. The top right shows `Policy version <hash> · loaded <time>`:
  a short hash of the policy file the control plane has loaded, which changes
  when a reload takes your edit. It is not related to the versions
  `kb admin rbac status` shows, which are per cluster. Change a role in the
  policy file; see [Reloading](rbac.md#reloading). With RBAC off the screen
  says no policy is loaded.

A new token is shown once, in a dialog, with the two environment variables
(`KBRIDGE_URL`, `KBRIDGE_TOKEN`) or the Secret command that use it. It opens as
soon as the token is created, even if the list then fails to reload, and only
you close it: moving to another screen, or a session that ends behind it,
leaves it open. Closing the dialog removes it from the page; it is never
stored in the browser and cannot be shown again. Copy is offered when the browser allows clipboard
access, which needs HTTPS or `localhost`.

The sidebar has a switch between the dark theme (the default) and the light
one. The choice is kept in the browser.

## Security

The console loads nothing from outside the control plane: no CDN, fonts, or
analytics. Its pages are served with a Content-Security-Policy that allows
only same-origin scripts, styles, images, and requests, and forbids framing.
It calls the same admin API as `kb admin`, with your own token.

## Turn it off

Set `ui.enabled: false` in `control-plane.yaml`, `KBRIDGE_UI_ENABLED=false`,
or `ui.enabled=false` in the control plane chart. `/` then returns 404. See
[configuration](configuration.md).

The API behind it is in the [API reference](api.md). The same tasks are
available from the CLI: see the [admin guide](admin.md).
