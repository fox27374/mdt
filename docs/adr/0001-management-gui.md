# ADR 0001: mdt manager, a management GUI for gnmic and otel

Status: accepted (2026-12-16)

## Context

Setting up mdt today needs gnmic, OpenTelemetry, NetBox templates, consul HCL and env files. The goal is a stack
that someone without that knowledge can run: install with one command, then do every setting in a web GUI that
deploys the gnmic and otel configuration.

The design keeps the pipeline `gnmic collectors -> NATS -> gnmic-output -> otel -> Splunk`: NATS is the path for
collectors at branch sites that send to a central site. The gnmic 0.50 `otlp` output was tested on k3s and is not
used: numbers sent as strings by the devices become a `value` label, and label keys keep their dashes.

## Decision

The `monitor` app grows into the **mdt manager**. The read-only status view stays; settings are added.

- **Install**: one command (`podman-compose up` or `kubectl apply -k`) starts the stack with defaults and the manager.
  A first-run wizard asks for the HEC endpoint and token, the target source and the credentials.
- **Image**: built by GitHub Actions on each release tag, `ghcr.io/fox27374/mdt-monitor:<version>`. On k8s a
  Deployment with a ServiceAccount and RBAC for ConfigMaps, Secrets and rollout restarts in its namespace.
  The manager talks to the k8s API over REST with the ServiceAccount token (no client-go).
- **Settings**: one settings file is the source of truth; the gnmic and otel configs are rendered from it and never
  edited by hand. k8s: ConfigMap `mdt-settings` plus `mdt-settings-history` (last 10 applies). podman: the bind-mounted directory
  `gnmic/state/` (mode 700), where each ConfigMap is a directory with one file per key (`mdt-settings/settings.yaml`,
  `mdt-settings-history/`, `mdt-gnmic-config/`, `mdt-otel-config/`).
- **Catalog**: the subscriptions and processors (today's `mdt.yaml`) are embedded in the manager. Each subscription
  has a catalog entry: description, profile, sample interval, the dashboards that need it and a default on/off.
  A test checks that every subscription has an entry. The otel scrape jobs are rendered from the intervals.
- **Targets**: gnmic always uses the consul loader. The manager imports devices from NetBox (read-only in the GUI)
  and holds manual targets; it reconciles consul every 60 s, so a consul restart without a volume loses nothing.
  Adding or removing a target restarts nothing. A "test connection" button runs gNMI Capabilities with the assigned
  credentials before a target is saved.
- **Target model** (amended 2026-12-16, like the tags of a Cisco WLC): four menus define the objects, and the Targets
  page assigns them to the targets.
  - *Subscription profiles*: named, bound to one platform (IOS-XE, NX-OS, WLC, PAN-OS), any subset of that
    platform's catalog subscriptions (e.g. `nxos_cpu_only`). mdt ships an editable `<platform>-default` with the
    catalog defaults. A profile in use cannot be deleted.
  - *Credential sets*: named, stored in Secrets (podman: files in the volume), write-only in the GUI. The settings
    file only refers to them. Each platform has a default set for new targets.
  - *Sites*: name and description. A target's site becomes its `telemetry_site`; a target without one keeps the site
    derived from its hostname. Branch collectors will use the same object.
  - *Targets*: name, address, platform, port (default 57400, PAN-OS 9339). Manual or from NetBox (NetBox fields
    read-only).
  - *Targets page*: one row per target with exactly one subscription profile (of its platform), one credential set and one
    site; filters and bulk assignment. Changes go into the draft. Internally each used combination of profile and
    credential set is one consul service. Retagging restarts nothing; changing a profile's subscriptions restarts gnmic.
  - NetBox targets (2.10.0) get the platform's default profile and credential set, or their assignment on the Targets page. Their site
    is the device's `telemetry_site`, else none (the hostname rule). The NetBox site object is not used, so the Splunk
    site values stay stable.
  - Settings of the earlier per-platform model are converted at load: each platform's subscriptions become
    `<platform>-default`, its credential set the platform default.
- **Deploy**: changes autosave into a draft (stored in the settings ConfigMap), a header pill counts the pending
  changes, and the Deploy page shows the per-section summary and the diff of the rendered configs. Deploy applies
  them; Discard drops the draft. The last 10 applies can be rolled back; the history is the audit log. Changes to subscriptions, processors or otel restart
  the affected components.
- **podman apply**: the manager only writes files and a restart marker; a systemd path unit on the host restarts the
  containers. The podman socket is not mounted into the manager. The backend is `gnmic/monitor/podman` (it implements
  the same Cluster interface as k8s, so the apply logic is shared). Its files:
  - `gnmic/state/<configmap>/<key>`: the rendered configs, mounted read-only into gnmic and otel.
  - `gnmic/state/secrets/<secret>/<key>` (mode 0600) for the manager Secrets. `credentials.env` and `otel.env` are the
    same values as `KEY=value` for compose `env_file` (later files win: `gnmic_env` then `credentials.env`).
  - `gnmic/state/deployments/<name>.yaml`: the config-hash annotations. A hash change that had a value before writes the
    compose services of that Deployment (gnmic: gnmic-1 and gnmic-2) to `gnmic/state/restart`, one per line.
  - `scripts/mdt-apply` (run by `mdt-apply.service`, triggered by `mdt-apply.path`) recreates the listed services
    and removes the marker. The Deploy API reports `restartPending` (the marker's time) until then.
- **otel in the GUI**: HEC endpoint, token, skip-verify, indexes, syslog and dial-out on/off, `PAN_TIMEZONE`, and a
  download of `otel-addon.yaml` for an existing collector. The otel processors stay fixed.
- **Security**: one local admin; the status view needs no login. A random first password (k8s Secret `mdt-admin`,
  podman `gnmic/state/secrets/mdt-admin/`), stored under key `initial-password` until the first change, changed at first login. A self-signed certificate, replaceable in the GUI or
  by a Secret.
- **Access on Kubernetes**: the manager Service stays ClusterIP. To reach it from outside, an optional kustomize
  component adds a Gateway API `HTTPRoute` that attaches to an existing `Gateway` (its name and namespace are set in
  the component). TLS ends at the Gateway with the customer's certificate; a `TLSRoute` (passthrough to the
  manager's own certificate) is the fallback for Gateways without a certificate. No Ingress. It comes after phase 3,
  so the manager is never exposed without a login.
- **UI**: vanilla JS embedded in the Go binary, no frontend build.
- **One configuration path**: the GUI is the only supported way to configure mdt. On first start it imports the
  existing `gnmic_env`, `targets.hcl` and NetBox settings. The hand-edited path is removed in 3.0.0.

Not in the first version: branch sites (the settings model has a `site` field), the Splunk app deploy, device
configuration for dial-out (the GUI shows a snippet), F5 and Cisco Secure Firewall.

## Phases

Each phase is a pull request, tested and deployed to the k3s test host.

1. Manager image on ghcr, k8s Deployment, read-only as today.
2. Settings model, rendering from the catalog, apply on k8s with diff, history and rollback (API only).
3. Login and GUI forms: first-run wizard, targets, credentials, subscriptions, otel.
4. Target model: (a) subscription profiles, credential sets, sites, targets, Targets page assignment, consul reconciler, test
   connection (2.9.0); (b) NetBox import into the same model (2.10.0).
5. Apply on podman (2.22.0): `MANAGER=podman`, state directory, env files, restart marker and host units.
6. Import of the old configuration, removal of the hand-edited path, README rewrite: release 3.0.0.

Phases 1 to 5 are 2.x minor releases. Phase 5 is the `feat/podman-manager` change; the manager GUI runs on podman
with the same features as on k8s, the containers are restarted by the host unit.

Done in 2.8.0: the Gateway API components `gateway-https` and `gateway-passthrough` (see "Access on Kubernetes").
Not yet scheduled: none.
