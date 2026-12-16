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
  edited by hand. k8s: ConfigMap `mdt-settings` plus `mdt-settings-history` (last 10 applies). podman: named volume
  `mdt-manager` with `settings.yaml` and `history/`.
- **Catalog**: the subscriptions and processors (today's `mdt.yaml`) are embedded in the manager. Each subscription
  has a catalog entry: description, profile, sample interval, the dashboards that need it and a default on/off.
  A test checks that every subscription has an entry. The otel scrape jobs are rendered from the intervals.
- **Targets**: gnmic always uses the consul loader. The manager imports devices from NetBox (read-only in the GUI)
  and holds manual targets; it reconciles consul every 60 s, so a consul restart without a volume loses nothing.
  Adding or removing a target restarts nothing. A "test connection" button runs gNMI Capabilities with the assigned
  credentials before a target is saved.
- **Metrics**: subscriptions are chosen per profile (IOS-XE, NX-OS, WLC, PAN-OS), not per device.
- **Credentials**: named credential sets, assigned per profile, stored in Secrets (podman: files in the volume),
  write-only in the GUI. The settings file only refers to them.
- **Apply**: changes collect in a draft, the GUI shows the diff of the rendered configs, Apply deploys them. The last
  10 applies can be rolled back; the history is the audit log. Changes to subscriptions, processors or otel restart
  the affected components.
- **podman apply**: the manager only writes files and a restart marker; a systemd path unit on the host restarts the
  containers. The podman socket is not mounted into the manager.
- **otel in the GUI**: HEC endpoint, token, skip-verify, indexes, syslog and dial-out on/off, `PAN_TIMEZONE`, and a
  download of `otel-addon.yaml` for an existing collector. The otel processors stay fixed.
- **Security**: one local admin; the status view needs no login. A random first password (k8s Secret `mdt-admin`,
  podman file), shown once in the log, changed at first login. A self-signed certificate, replaceable in the GUI or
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
4. NetBox import into consul, consul reconciler, test connection.
5. Apply on podman.
6. Import of the old configuration, removal of the hand-edited path, README rewrite: release 3.0.0.

Phases 1 to 5 are 2.x minor releases.

Done in 2.8.0: the Gateway API components `gateway-https` and `gateway-passthrough` (see "Access on Kubernetes").
Not yet scheduled: none.
