# mdt — Model-Driven Telemetry Pipeline

Collects streaming telemetry from network switches and firewalls over **gNMI dial-in**
(and **gRPC dial-out** from older IOS-XE switches), ships it through a **NATS** message bus
and an **OpenTelemetry collector**, and stores it in **Splunk**.

The whole stack is built around [gnmic](https://gnmic.openconfig.net/) and runs as a set
of Podman containers managed with `podman-compose`. A Kubernetes (kustomize) variant of the same stack is in [gnmic/k8s/](gnmic/k8s/README.md).

New here? Start with the [Quickstart](#quickstart).

## Architecture

```mermaid
flowchart LR
  subgraph sources[Network devices]
    targets["gNMI targets<br/>IOS-XE 17.12+, NX-OS, PAN-OS, WLC"]
    dialout["Dial-out switches<br/>IOS-XE before 17.12"]
    syslogsrc["Switches<br/>IOS-XE, NX-OS"]
  end

  subgraph stack[Podman stack]
    gnmic["gnmic-1 / gnmic-2<br/>clustered collectors"]
    consul[("consul<br/>locker / leader")]
    nats[["NATS<br/>subject mdt"]]
    output["gnmic-output<br/>:9273/metrics"]
    otel["otel-collector<br/>yang_grpc · prometheus<br/>udp_log · hostmetrics<br/>:9464/metrics"]
    monitor["monitor<br/>:8080 web UI / JSON"]
  end

  splunk[("Splunk<br/>cisco_metrics · cisco_syslog<br/>app mdt_infra_monitoring")]

  targets -- "gNMI dial-in<br/>subscribe" --> gnmic
  gnmic <-. "target ownership" .-> consul
  gnmic -- publish --> nats
  nats -- consume --> output
  output -- "scrape<br/>30 s / 60 s / 300 s jobs" --> otel
  dialout -- "gRPC dial-out<br/>:57000" --> otel
  syslogsrc -- "syslog UDP<br/>:9514" --> otel
  otel -- HEC --> splunk
  monitor -. queries .-> gnmic
  monitor -.-> nats
  monitor -.-> consul
```

1. **Collection (gNMI)** — `gnmic-1` / `gnmic-2` subscribe to each target's gNMI streams
   (interface, CPU, memory, PoE, CDP, MAC, wireless, firewall sessions, …).
2. **Collection (dial-out)** — IOS-XE switches before 17.12 stay off gnmic dial-in: they push the
   same data (same subscriptions and intervals, [gnmic/config/dialout-iosxe.yaml](gnmic/config/dialout-iosxe.yaml))
   over gRPC dial-out to the OTel collector's `yang_grpc` receiver on `:57000`.
3. **Syslog** — the switches send syslog to the OTel collector (`udp_log`, `:9514`).
4. **Clustering** — Consul acts as the locker so the two collectors split the target
   list between them (one owns each target) and fail over automatically.
5. **Processing** — gnmic event processors normalize/filter/rename gNMI updates and publish
   them to the NATS subject `mdt`; `gnmic-output` consumes them and exposes them as Prometheus
   metrics on `:9273/metrics`. The OTel collector filters and renames the dial-out data to
   the same metric names (`filter/cisco`, `transform/cisco`).
6. **Export** — the OTel collector scrapes `gnmic-output` (one job per sample interval) and
   its host metrics, and sends everything to Splunk HEC: metrics to `cisco_metrics`, syslog to
   `cisco_syslog`. Dial-out device metrics are also on `:9464/metrics`.
7. **Monitoring** — the `monitor` service queries the collectors, NATS server, Consul,
   and the configuration file to assemble a live status view of the entire pipeline,
   exposed as both a web UI and a JSON API on `:8080`.

## Quickstart

Pick one target source (NetBox or Consul) and one export path (the bundled OTel collector, or an existing one).
Then follow the steps. Each step links to the detailed section.

Get the code on the machine you deploy from (all paths below are relative to the repo root). Use the latest release tag:

```bash
git clone https://github.com/fox27374/mdt.git && cd mdt
git checkout "$(git describe --tags --abbrev=0)"    # latest release
# without git: download and unpack the release archive from https://github.com/fox27374/mdt/releases
```

### 1. Prerequisites (all variants)

- **Devices**: gNMI enabled and a telemetry user, see [Switch configuration](#switch-configuration) and
  [Targets & subscriptions](#targets--subscriptions):
  - IOS-XE and C9800: user with privilege 15; gNMI on port 57400.
  - NX-OS: user with role `network-admin`; gNMI on port 57400.
  - WLC (C9800): user with privilege 15; gNMI on port 57400.
  - PAN-OS: OpenConfig plugin 2.1.1 or later; gNMI on port 9339.
- **Splunk** (both export paths; with an existing collector, the add-on in step 6 writes to the same indexes):
  - Metrics index `cisco_metrics`, events index `cisco_syslog`, and `pan_logs` if firewalls send syslog.
  - A HEC token that is allowed to write to these indexes.
  - The app [splunk/](splunk/README.md): run `scripts/splunk-package`, then install the `.spl` in Splunk Web
    (Apps > Manage Apps > Install app from file). Also install the Splunkbase app Network Diagram Viz.

### 2. Choose the target source

- **NetBox** (default): devices come from NetBox. See [NetBox target source](#netbox-target-source-optional).
  Set `NETBOX_URL` and `NETBOX_TOKEN` in step 3.
- **Consul**: no NetBox. Edit `gnmic/config/consul/targets.hcl`, one `services` block per device:

  ```hcl
  services {
    name = "gnmi-iosxe"    # group: gnmi-iosxe, gnmi-nxos, gnmi-wlc or gnmi-panos
    id = "site1-sw01"      # target name, lowercase
    address = "192.0.2.11"
    port = 57400
    meta = {
      site = "site1"
    }
  }
  ```

  Kubernetes reads its own copy: put the same file at `gnmic/k8s/components/targets-consul/files/targets.hcl`, e.g.
  `cp gnmic/config/consul/targets.hcl gnmic/k8s/components/targets-consul/files/`. See [Target sources](#target-sources).

### 3. Credentials

From the repo root:

```bash
cp gnmic/gnmic_env.template gnmic/gnmic_env      # edit: SWITCH_*, FW_*, and NETBOX_URL/NETBOX_TOKEN for NetBox
cp gnmic/otel_env.template gnmic/otel_env        # only with the bundled OTel collector: SPLUNK_HEC_TOKEN, SPLUNK_HEC_ENDPOINT
```

Set `SPLUNK_HEC_INSECURE_SKIP_VERIFY=true` in `otel_env` only for a self-signed Splunk. Both files are git-ignored.

### 4. Podman

Needs `podman` and `podman-compose` 1.3 or later. One-time host prep (see [Rootless podman socket at boot](#rootless-podman-socket-at-boot)):

```bash
systemctl --user enable --now podman.socket      # socket for podman-exporter
loginctl enable-linger $USER                     # user services keep running after logout
systemctl --user enable podman-restart.service   # containers restart after reboot
```

With the bundled OTel collector, syslog uses host port 514, so allow unprivileged ports from 514 up:

```bash
echo 'net.ipv4.ip_unprivileged_port_start=514' | sudo tee /etc/sysctl.d/90-mdt-syslog-port.conf
sudo sysctl --system
```

The manager (`monitor`) owns the configuration on podman: the settings, the rendered gnmic and otel configs and the
secrets are files in `gnmic/state/`, written by the manager. No config file is edited by hand; the GUI is the way to
configure mdt (see [ADR 0001](docs/adr/0001-management-gui.md)). The compose project is the `gnmic/` directory.

**First start**, from `gnmic/` (the state directory and the two env files must exist before `up`, because compose
reads them at start):

```bash
cd gnmic
mkdir -m 700 state
touch state/credentials.env state/otel.env       # the manager fills them when you set a credential or the HEC token
PODMAN_UID=$(id -u) XDG_RUNTIME_DIR=/run/user/$(id -u) podman-compose --in-pod false up -d
```

Without the bundled OTel collector, add `-f compose.no-otel.yaml` and name the services:
`up -d consul nats gnmic-1 gnmic-2 gnmic-output node-exporter podman-exporter monitor`.

The monitor renders the configs at its first start and then restarts `gnmic-1`, `gnmic-2`, `gnmic-output` and `otel-collector`
once, because they started before the configs existed; they may also restart a few times (`restart: unless-stopped`) until `state/` holds the configs.

**Restart helper** (once per host): a deploy that changes a gnmic or otel config writes `state/restart`, and a user
systemd path unit runs `mdt-apply`, which recreates the affected containers and removes the marker:

```bash
install -m 755 scripts/mdt-apply ~/.local/bin/mdt-apply
mkdir -p ~/.config/systemd/user
cp scripts/mdt-apply.path scripts/mdt-apply.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now mdt-apply.path
```

Run these from the repository root. The units assume the stack is in `~/mdt/gnmic`. For another directory, set
`PathExists=<dir>/state/restart` (`systemctl --user edit mdt-apply.path`) and put `MDT_DIR=<dir>` in
`~/.config/mdt-apply.env`. Logs: `journalctl --user -u mdt-apply.service`. A marker that stays (`state/restart`
exists after a deploy) is retried by `mdt-apply` run by hand. The GUI shows "Restart pending" on the Deploy page while
the marker exists, and warns after 2 minutes.

**Ports** (host side, change them in `gnmic/.env` or the shell): `MDT_HTTPS_PORT` (GUI, 8443), `MDT_METRICS_PORT`
(gnmic-output, 9273), `MDT_DIALOUT_PORT` (57000), `MDT_SYSLOG_PORT` (514). node-exporter (9100) and podman-exporter (9882)
use the host network and keep their ports. The container names (`consul`, `gnmic-1`, `gnmic-monitor`, ...) are fixed in
`compose.yaml`: another compose project with the same names on the same host must be stopped or renamed.

The first admin password is in `gnmic/state/secrets/mdt-admin/initial-password` (mode 0600) until the admin changes it;
the log line names it. Open `https://<host>:8443`. The certificate is self-signed until you replace it in the GUI.

### 5. Kubernetes

Needs `kubectl` with kustomize (`kubectl apply -k`) and a cluster (k3s: its kubeconfig is root-only, so use `sudo kubectl` or set `KUBECONFIG`). With the bundled OTel collector, the node that runs
it must allow hostPort 57000 and 514.

1. Create the namespace and secrets from the files in step 3 (run from the repo root):

   ```bash
   kubectl create namespace mdt
   kubectl -n mdt create secret generic gnmic-env --from-env-file=gnmic/gnmic_env
   kubectl -n mdt create secret generic otel-env --from-env-file=gnmic/otel_env   # only with the bundled OTel collector
   ```

2. Edit the `components:` list in `gnmic/k8s/kustomization.yaml`:
   - Remove `- ./components/otel` for an existing OTel collector.
   - For Consul targets, uncomment `# - ./components/targets-consul`. It uses `gnmic/k8s/components/targets-consul/files/targets.hcl` (step 2).
3. Deploy and verify:

   ```bash
   kubectl apply -k gnmic/k8s
   kubectl -n mdt get pods -L app.kubernetes.io/version
   kubectl -n mdt exec deploy/consul -- consul kv get -recurse gnmic/mdt/targets/
   ```

Details: [gnmic/k8s/README.md](gnmic/k8s/README.md).

#### Monitor on Kubernetes

The `monitor` Deployment runs in the `mdt` namespace from `ghcr.io/fox27374/mdt-monitor:<version>`, built by GitHub
Actions on each `v*` tag. It is a ClusterIP Service on port 8080, so open the UI with a port-forward:

```bash
kubectl -n mdt port-forward svc/monitor 8080:8080   # then http://localhost:8080
```

With the manager component (`gnmic/k8s/components/manager`) the monitor serves only HTTPS on 8443 behind a login. The
first admin password is in Secret `mdt-admin` (key `initial-password`); see [Manager (preview)](gnmic/k8s/README.md#manager-preview).

The Kubernetes manifest leaves the podman-only settings (`LOCAL_HOST_NAME`, `HOSTS`, `CONTAINER_EXPORTERS`) unset, so
the monitor shows no host or container rows there. The gnmic collector checks are off (`COLLECTORS` is empty) because the
gnmic pods have random names. The otel check is on only while the `components/otel` component is in the kustomization.

### 6. Without the bundled OTel collector

An existing collector (for example one in the cluster) replaces `otel-collector`. Load the ready-made add-on
[gnmic/config/otel-addon.yaml](gnmic/config/otel-addon.yaml) next to the collector's own config. It has every mdt pipeline
(metrics, dial-out, syslog) with mdt-named components, so it cannot clash with the host's config:

1. Copy `gnmic/config/otel-addon.yaml` into the collector (mount it, or add it to its ConfigMap).
2. Start the collector with the second config: `otelcol-contrib --config=<own>.yaml --config=otel-addon.yaml`.
3. Set `SPLUNK_HEC_TOKEN` and `SPLUNK_HEC_ENDPOINT`. Optional: `SPLUNK_HEC_INSECURE_SKIP_VERIFY`, `PAN_TIMEZONE`,
   and `MDT_GNMIC_OUTPUT` (gnmic-output `host:port`; podman: `<host>:9273`, Kubernetes default `gnmic-output.mdt.svc:9273`).
4. Expose `57000/tcp` (dial-out) and `514/udp` to the collector's `9514/udp` (syslog), if you use dial-out switches or switch syslog.

The add-on is generated from `gnmic/config/otel.yaml` by `gnmic/k8s/generate`; do not edit it. See also
[Using an existing OpenTelemetry collector](gnmic/k8s/README.md#using-an-existing-opentelemetry-collector).

### 7. Optional: dial-out switches

IOS-XE switches that are not gnmic targets can push the same data by gRPC dial-out to the collector's port 57000.
Apply their subscriptions with `scripts/dialout-apply`, see [Targets & subscriptions](#targets--subscriptions).

## Files

| File | Purpose |
|------|---------|
| [compose.yaml](gnmic/compose.yaml) | Main Compose stack: Consul, two clustered gnmic collectors, gnmic output, NATS, the OpenTelemetry collector and the manager. The configs come from `gnmic/state/` (podman). |
| [compose.debug.yaml](gnmic/compose.debug.yaml) | Override for `compose.yaml`: publishes Consul and NATS and adds `--debug` to the gnmic commands — used for troubleshooting. |
| [config/mdt.yaml](gnmic/config/mdt.yaml) | The core gnmic **collector** config: global auth, clustering, targets (or the NetBox `loader:`), subscriptions, processors, and the NATS output. |
| [config/mdt-consul.yaml](gnmic/config/mdt-consul.yaml) | Generated collector config with the consul loader (no NetBox), the k8s and legacy podman copy. On podman the manager renders its own in `gnmic/state/`. |
| [config/consul-groups.yaml](gnmic/config/consul-groups.yaml) | Consul groups (service name = profile + credential set) and telemetry profiles. Source of the NetBox template and `mdt-consul.yaml`. |
| [config/consul/targets.hcl](gnmic/config/consul/targets.hcl) | Device registrations for the consul loader: one consul service per device, mounted into the consul container. |
| [config/netbox-targets.tmpl](gnmic/config/netbox-targets.tmpl) | Generated from `consul-groups.yaml`. Turns the NetBox device list into gnmic targets, for the NetBox target source (see [NetBox target source](#netbox-target-source-optional)). |
| [config/output.yaml](gnmic/config/output.yaml) | The gnmic **output** config: reads from NATS and exposes the Prometheus endpoint. |
| [config/otel.yaml](gnmic/config/otel.yaml) | The OpenTelemetry **collector** config: receives Cisco model-driven telemetry (`yang_grpc`), scrapes gnmic-output and host metrics, and exports to Splunk HEC. |
| [config/otel-addon.yaml](gnmic/config/otel-addon.yaml) | Generated from `otel.yaml`: the same pipelines with mdt-named components, for an existing collector (see [Quickstart](#quickstart)). |
| [gnmic_env.template](gnmic/gnmic_env.template) | Template for device credentials. Copy to `gnmic_env` and fill in. |
| `gnmic_env` | Actual device credentials (git-ignored). |
| [otel_env.template](gnmic/otel_env.template) | Template for the collector's Splunk HEC token (`SPLUNK_HEC_TOKEN`). Copy to `otel_env` and fill in. |
| `otel_env` | Actual Splunk HEC token for the collector (git-ignored). |
| [monitor/](gnmic/monitor/) | The gnmic-monitor web service: health status and health API for the entire stack. |

> **Note:** The Compose files mount this repo's `gnmic/config/` directory straight into the
> containers (`volumes: ./config:/app/config:z`; on podman the gnmic and otel containers read the manager's `gnmic/state/` instead). The `:z` suffix relabels the content
> for SELinux so the rootless Podman containers can read it — harmless on non-SELinux
> hosts.

## Targets & subscriptions

`config/mdt.yaml` defines the devices being monitored and what is collected from each.
Subscriptions are grouped by platform:

- **Cisco IOS-XE switches** (`xe_*`) — interface stats, CPU, memory, PoE, interface
  info, CDP neighbors, MAC table, ARP table (`xe_arp_info`, all VRFs, 5 min), per-port PoE (`xe_poe_stats`) and the chassis part number
  (`xe_inventory`, 1 h), which names the switch model on the Switch Details faceplate. `xe_lag_info` (5 min) gives the
  port-channel of each member port (`ethernet/state/aggregate-id`) and the switchport VLANs of port-channels
  (`aggregation/switched-vlan`: interface mode, access VLAN, restricted trunk VLANs; empty trunk list = all VLANs).
  `xe_xcvr` (5 min, `transceiver-oper-data/transceiver`) is the optics DOM of `show interface X transceiver details`: Rx, Tx,
  bias current, voltage and temperature, each with its alarm and warn thresholds, the part number (`vendor-part`) and the
  connector (`connector`: LC, copper pigtail, ...), which gives the port media on the faceplate.
  Lane 1 only: the per-lane leaves of a multi-lane (QSFP) optic are not subscribed. Dial-out switches get no optics data.

IOS-XE switches that are not gnmic targets send the same data by gRPC dial-out to `grpc.example.com:57000`
(`receiver` in dialout-iosxe.yaml, also their syslog host; resolved to an IP at apply time). Their subscriptions are defined in [gnmic/config/dialout-iosxe.yaml](gnmic/config/dialout-iosxe.yaml)
and applied over gNMI with `scripts/mdthost 'scripts/dialout-apply [switch ...]'`, which owns subscription
IDs 57001-57099 on the switch (running config only). A switch whose gNMI is closed is listed under `cli_switches`
instead, and `scripts/dialout-apply --cli <name>` prints its CLI to paste on the switch by hand (`site2-sw01` in the example file). **Dial-in and dial-out carry the same subscriptions:**
a change to an `xe_*` subscription in `mdt.yaml` gets the same change in `dialout-iosxe.yaml` and, for new
metric names, in `filter/cisco` and `transform/cisco` in `otel.yaml`.
- **Cisco NX-OS switches** (`nx_*`) — interface stats/info, CPU load, memory, CDP (device, remote port, platform, address),
  LLDP neighbours (`nx_lldp_info`, 60s, needs `feature lldp`; named neighbours only, merged with CDP in `mdt_cdp`), MAC (5 min),
  ARP adjacencies (`nx_arp_info`, 5 min, DME path, split per entry like `nx_mac_info`), port-channels
  (`nx_lag_info`, 5 min, `/System/intf-items/aggr-items/AggrIf-list`: operational mode, access and trunk VLANs,
  member ports `rsmbrIfs`, split per port-channel by `nx-normalize-interfaces`),
  optics DOM (`nx_xcvr`, 5 min, `fcot-items`): per port, lane and sensor (`sensorId` 1 Temperature, 2 Voltage, 3 Current,
  4 Tx Power, 5 Rx Power) the value and four thresholds, the part number (`vendorPn`) and the media (`transceiverType`, fiber or
  copper). Copper has no DOM; the OpenConfig
  transceiver model has no thresholds and is not used.
  (TLS without certificate check, `skip-verify`, like the other platforms).
- **Cisco Catalyst WLC** (`wl_*`) — wireless client signal/SNR/retries, AP utilization
  and noise, client/AP/SSID mappings, and client roaming history (`wl_client_roam`).
- **Palo Alto firewalls** (`panos_*`) — interface counters (`panos_if_stats`, 30s) and negotiated speed/duplex
  and link state (`panos_if_info`, 5 min; the Firewall Details port faceplate), plus the **PAN-OS XML API over gNMI** (`panos_xml_*`, Firewall Details dashboard):
  - Needs the PAN-OS OpenConfig plugin **2.1.1 or later**.
  - Each subscription is `pan/xmlapi[cmd=<CLI command>]` (encoding PROTO, stream sample). The commands and intervals:

    | Subscription | Command | Interval | Feeds |
    |---|---|---|---|
    | `panos_xml_session` | `show session info` | 60s | sessions, cps, kbps/pps, installed sessions |
    | `panos_xml_dp` | `show running resource-monitor` | 60s | dataplane CPU, packet buffer, descriptor and session % |
    | `panos_xml_ha` | `show high-availability state` | 60s | HA state, priority, links, sync and compatibility |
    | `panos_xml_counters` | `show counter global` | 5 min | drop and error counters (severity drop or error) |
    | `panos_xml_env` | `show system environmentals` | 5 min | temperatures, fans, power supplies, alarm count |
    | `panos_xml_system` | `show system info` | 1 h | software and signature versions and release dates, uptime |
    | `panos_xml_license` | `request license info` | 1 h | licence expiry |

  - **Warning:** every `pan/xmlapi` path must carry a `cmd` key. A subscribe without one crashed the firewall's gNMI service.
    Only use the commands above: keyword-value commands are rejected by the firewall.
  - The replies are JSON text. The `panos-xmlapi` processor (below) turns them into metrics `mdt_panos_xml_<sub>_<field>`.
    Strings (state, versions, sensor status) are value-1 series with the string as a label.
  - Test the processor against the recorded replies: `gnmic/config/testdata/panos_xml/check.sh` (needs podman; on the
    container host `scripts/mdthost 'bash gnmic/config/testdata/panos_xml/check.sh'`).

Each subscription streams in `sample` mode at its own interval (30s for interface
counters, up to 1h for slow-changing info like CDP/inventory). MAC and ARP tables sample every 5 min.

`xe_arp_info` (Cisco-IOS-XE-arp-oper) and `nx_arp_info` (NX-OS `/System/arp-items`, adjacencies) feed the
Client Search dashboard: the IP of a wired client, joined to its MAC. The switch's own interface entries
(`mode` = interface on IOS-XE) are dropped in the search, not by gnmic, because the mode leaf is a separate
event. The dial-out subscription is `57009` in `dialout-iosxe.yaml`.

### Target sources

NetBox is the default. Without NetBox, gnmic reads the devices from Consul service definitions (consul loader):

- Devices: [config/consul/targets.hcl](gnmic/config/consul/targets.hcl), one `services` block per device (name = group, id = target name, address and port = gNMI endpoint, meta `site`).
- Groups and profiles: [config/consul-groups.yaml](gnmic/config/consul-groups.yaml). Each group is a consul service name with its profile and credential set (`SWITCH` or `FW`, from `gnmic_env`).
- On podman the manager uses this variant only: gnmic reads `state/mdt-gnmic-config/mdt-consul.yaml`, rendered from the settings (ADR 0001). No `GNMIC_CONFIG` switch any more.
- Edit `config/consul/targets.hcl` and deploy with `scripts/gnmic-deploy` (legacy, see its header): it copies the file and runs `consul reload`. No gnmic restart. The manager registers targets in consul itself.
- `config/mdt-consul.yaml`, `config/netbox-targets.tmpl` and the k8s copies are generated (`python3 gnmic/k8s/generate`). Kubernetes: see [gnmic/k8s/README.md](gnmic/k8s/README.md#targets-without-netbox).

### NetBox target source (optional)

gnmic reads the dial-in targets from NetBox (the `loader:` block in `config/mdt.yaml`). `config/mdt.yaml` has no
static `targets:` list. A device not in NetBox can go into a static `targets:` block next to the loader. Never list a
device in both: gnmic runs the loader and the static targets side by side.

The loader needs `NETBOX_TOKEN` in `gnmic_env` (a NetBox v2 token, `nbt_...`); deploy with `scripts/gnmic-deploy`.
Without NetBox, use the consul variant (above), or replace `loader:` with a static `targets:` block and deploy.

A changed `gnmic_env` needs gnmic-1 and gnmic-2 recreated (see [Replacing a single service](#replacing-a-single-service)):
`podman restart`, which `scripts/gnmic-deploy` uses, keeps the environment the containers were created with. When
adding a line to `gnmic_env`, check that the file ends with a newline, or the new line joins the last one.

NetBox needs:

- Device tag `monitoring` and status `active`.
- Device custom field `telemetry_profile` (selection): `iosxe`, `nxos`, `wlc` or `panos`. The profile sets the
  port, the subscriptions and the credentials, as in [config/netbox-targets.tmpl](gnmic/config/netbox-targets.tmpl).
  `iosxe` covers switches without PoE too: they answer the PoE subscription with no data (monitor status `EMPTY`, counted as OK).
- Device `primary_ip4` is the gNMI address. For the edge switches use the Loopback0 address.
- Device site: the `site` event tag is the device name, lowercased, up to its first dash (`site1-sw01` gives `site1`). A name without a dash gets `default`.
- Device custom field `telemetry_site` (text, optional): overrides the `site` event tag, for a device whose clients are
  at another site than the device (e.g. a WLC in `site1` serving `site2` clients).
- Token user with view on dcim device, site, platform and device role, ipam IP address, and extras tag.

Behaviour:

- The target list refreshes every 5 minutes. Devices without `primary_ip4` or `telemetry_profile` are skipped.
- If NetBox is down, answers with an error, or returns no device, gnmic logs the error and keeps the last target list.
- The loader's TLS check is `skip-verify: true`, because the NetBox certificate does not match its host name.

### Processors

`config/mdt.yaml` applies these gnmic event processors before publishing to NATS:

- **`nx-normalize-interfaces`** — reshapes NX-OS interface stats so counters carry an
  `interface_name` tag.
- **`drop-if-stats-interfaces`** — drops virtual/uninteresting interfaces (VLAN,
  loopback, tunnel, etc.). Port-channels are kept (since 2026-10-27): their status, counters and members are
  shown in Switch Details. The dashboards keep totals (ports up %, throughput, errors, faceplate) on front-panel
  ports only (`mdt_is_physical`), so a port-channel is not counted twice.
- **`drop-xe-lag-empty`** — drops `xe_lag_info` events with no value (ports that are not members, unset VLANs).
- **`rename-metrics`** — shortens metric names to their leaf (`path-base`).
- **`delete-nx-cdp-fields`** — strips noisy NX-OS CDP fields.
- **`delete-nx-if-stats-fields`** — drops the NX-OS pause and MAC control frame counters.
- **`panos-xmlapi`** — parses the PAN-OS XML API replies (`panos_xml_*`): one event per sensor, counter, licence or HA unit,
  numbers as numbers, text as labels, dates as epoch seconds. Replies that are not `success` are dropped.
- **`wl-split-roam-history`** — splits the WLC client roaming history into one event per association,
  with client MAC, AP, BSSID, radio slot, roam type and association time as labels and `run-latency` (ms)
  as the only metric (`mdt_wl_client_roam_run_latency`). Identity is the association time, not the list index.

## Sites

The stack monitors several unrelated networks, called **sites**. Every metric carries a `site` label (a `site` dimension in
Splunk), and the Splunk dashboards filter by it through the **Site** dropdown. The site names come from the device names (see the rules below): `site1`, `site2` in the examples.

- **Dial-in targets** (gnmic): the site is the target name's first part, as in the device site rule above. With the consul loader,
  set `site` in `meta` in [config/consul/targets.hcl](gnmic/config/consul/targets.hcl). With the [NetBox target source](#netbox-target-source-optional), `telemetry_site` overrides it.
- **Dial-out switches** (OTel yang_grpc): the site is the switch hostname up to its first dash, set on every datapoint in `transform/cisco` in
  [config/otel.yaml](gnmic/config/otel.yaml). The switch sends its hostname in upper case: `transform/cisco` lowercases it first
  (`SITE1-SW01` gives `site1`). A hostname without a dash gets the site `default`, as gnmic targets do. The switches are listed in
  [config/dialout-iosxe.yaml](gnmic/config/dialout-iosxe.yaml).
- **Syslog** has no site. The syslog panels are not filtered by site.
- Data sent before the tag was added has no `site` and does not show under any site. There is no backfill, so charts start at the deploy.

## Switch configuration

### NX-OS: gRPC concurrent-call limit

The gRPC setup for NX-OS (certificate, `feature grpc`, port 57400) is listed as comments above the NX-OS
targets in `config/mdt.yaml`.

NX-OS allows **8 concurrent gNMI calls per VRF by default** (configurable 1-16). Every gnmic subscription is
one long-lived Subscribe call, and so is each one-off `gnmic get`. With 8 `nx_*` subscriptions per Nexus the
default is used up: any further subscription or Get fails with

```
rpc error: code = ResourceExhausted desc = Max worker thread limit reached: 8
```

Raise the limit to the maximum on every Nexus target:

```
configure terminal
 grpc gnmi max-concurrent-calls 16
end
copy running-config startup-config
```

Open calls are not affected, gnmic needs no restart. Check the limit and the calls in use:

```
show grpc gnmi service statistics
  Max concurrent calls : 16
  Active calls         : 8
```

Keep the number of `nx_*` subscriptions plus concurrent Gets below 16. If more are needed, merge subscriptions
with the same sample interval into one subscription (several `paths`); that renames their metrics
(`mdt_nx_<subscription>_*`), so the Splunk macros and the `otel.yaml` scrape jobs change with them.

### Port-channels

Port-channels (NX-OS `po103`, IOS-XE `Port-channel22`) show on Switch Details: status, speed, member ports with
their state, VLANs and the CDP neighbours of the members. Data:

- **NX-OS** `nx_lag_info` (5 min, `/System/intf-items/aggr-items/AggrIf-list`): the operational switchport mode
  (`aggrif-items/operMode`, access or trunk; the top-level `mode` leaf is always trunk and is not used), the bundle
  speed (`operSpeed`), the access and trunk VLANs and the member ports (`rsmbrIfs`). The device sends the whole list in
  one event; `nx-normalize-interfaces` splits it per port-channel. Each leaf is a metric with its value as label:
  `mdt_nx_lag_info_mode`, `_accessVlan`, `_trunkVlans`, `_operSpeed`, `_member`.
- **IOS-XE** `xe_lag_info` (5 min, openconfig): the member's `ethernet/state/aggregate-id` names its port-channel
  (`mdt_xe_lag_info_aggregate_id`), the port-channel's `aggregation/switched-vlan` gives the interface mode, access VLAN
  and restricted trunk list (`mdt_xe_lag_info_interface_mode`, `_access_vlan`, `_trunk_vlans`). An empty trunk list
  means all VLANs. Empty values are dropped by `drop-xe-lag-empty`. The IOS-XE port-channel paths were checked with
  `gnmic get` on border01 (17.18); a live subscription on a port-channel was not checked yet (no IOS-XE 17 port-channel
  reachable during the change).
- Port-channels are no longer dropped (`drop-if-stats-interfaces` in `mdt.yaml`, `filter/cisco` in `otel.yaml`), so
  they also get status and counters. Every total on the dashboards (ports up %, throughput, errors, the faceplate and
  the Network Overview) still counts front-panel ports only (`mdt_is_physical`).

The Splunk macros `mdt_lag_members`, `mdt_lag_vlans` and `mdt_lag_speed` read these metrics and name the
port-channel the same way as the interfaces (`mdt_ifkey`: `port-channel103`, `eth1/3`).

**IOS-XE 16.12 dial-out.** `xe_lag_info` is in `dialout-iosxe.yaml` (57010, 57011), with
two differences from gnmic:
- 16.12 takes openconfig xpaths only with the short module prefixes (`/oc-if:interfaces/interface/oc-eth:ethernet/...`);
  the full module names are "Invalid XPath filter".
- It accepts `aggregation/switched-vlan` (the port-channel's own VLANs) but never sends it. 57011 reads the physical
  ports' `ethernet/switched-vlan` instead, and `mdt_lag_vlans` gives a port-channel the VLANs of its members.

The physical ports' VLANs also stand in for the VLAN of a learned MAC on these switches (Interface Details, Client
Search): the dial-out receiver drops the MAC table's numeric `vlan-id-number` key. An access port shows its access
VLAN, a trunk port shows `trunk`.

## Usage

### 1. Configure credentials

```bash
cp gnmic_env.template gnmic_env
# edit gnmic_env: SWITCH_USERNAME/PASSWORD, FW_USERNAME/PASSWORD, and NETBOX_URL/NETBOX_TOKEN with the NetBox loader
cp otel_env.template otel_env
# edit otel_env: SPLUNK_HEC_TOKEN and SPLUNK_HEC_ENDPOINT (both required)
```

`compose.yaml` needs both files: `up` fails if `otel_env` is missing. Optional in `otel_env`: `PAN_TIMEZONE` (time zone of
PAN-OS log times, default `Europe/Vienna`) and `SPLUNK_HEC_INSECURE_SKIP_VERIFY` (default `false`; `true` only for a self-signed Splunk).

### 2. Start the stack

The rootless podman socket that `podman-exporter` mounts must exist. Set it up once per host
(see [Rootless podman socket at boot](#rootless-podman-socket-at-boot)), then:

```bash
# first run: create state/ and the env files as in section 4 (Podman)
PODMAN_UID=$(id -u) XDG_RUNTIME_DIR=/run/user/$(id -u) podman-compose --in-pod false up -d
# or, with verbose logging:
PODMAN_UID=$(id -u) XDG_RUNTIME_DIR=/run/user/$(id -u) podman-compose --in-pod false -f compose.yaml -f compose.debug.yaml up
```

Why the flags: `podman-compose` puts all services in one pod by default, but
`podman-exporter` sets `userns_mode: keep-id`, and podman rejects `--userns` inside a
pod (`--userns and --pod cannot be set together`). `--in-pod false` runs the services
without a pod. `PODMAN_UID` and `XDG_RUNTIME_DIR` point `podman-exporter` at your rootless
podman socket (see [Container metrics](#container-metrics)).

Restart after reboot needs `systemctl --user enable podman-restart.service` and `loginctl enable-linger <user>`. Logs go to journald (rotated by journald): read them with `podman logs gnmic-1`.

#### Replacing a single service

`podman-compose up` fails with a name-in-use error if the service's container already
exists. To replace one service, remove its container first, then bring up only that service.
Podman refuses to remove a container that other containers depend on, so remove the
dependents too and recreate them. The `monitor` service (container `gnmic-monitor`) depends on
`podman-exporter`:

```bash
podman rm -f gnmic-monitor
podman rm -f podman-exporter
PODMAN_UID=$(id -u) XDG_RUNTIME_DIR=/run/user/$(id -u) podman-compose --in-pod false up -d --no-deps podman-exporter monitor
```

With podman-compose 1.3.0 `--no-deps` is ignored: `up` also recreates the services the listed ones depend on
(for the monitor: consul, nats, node-exporter, gnmic-output, otel-collector), a gap of about 10 s.

`scripts/monitor-deploy` (needs `MDTHOST`, see [Maintainer scripts](#maintainer-scripts)) does this for the monitor: it copies `gnmic/monitor/`, tags
the running image `localhost/gnmic_monitor:rollback`, rebuilds, replaces both containers and waits for `/healthz`.

After a `podman-compose down`, the DNS resolver for the network can go stale (containers
cannot resolve each other). Fix it by killing `aardvark-dns` and removing its state directory
`/run/user/$(id -u)/containers/networks/aardvark-dns` (`rm -rf`, it is a directory), then bring the
stack up again:

```bash
pkill -x aardvark-dns
rm -rf /run/user/$(id -u)/containers/networks/aardvark-dns
PODMAN_UID=$(id -u) XDG_RUNTIME_DIR=/run/user/$(id -u) podman-compose --in-pod false up -d
```

### 3. Verify

- Prometheus metrics: <http://localhost:9273/metrics>
- Consul UI and NATS are not published on the host by `compose.yaml`; they stay on `gnmic-net`. `compose.debug.yaml` publishes them: Consul UI (cluster/target ownership) <http://localhost:8500>, NATS `localhost:4222`. Otherwise run the tool inside the container, e.g. `podman exec consul consul members`.

### Maintainer scripts

The `scripts/` deploy helpers work on hosts you name yourself; none has a default host. Set the host as `user@host`:

- `MDTHOST` (required): the container host, for `gnmic-deploy`, `monitor-deploy`, `mdthost` and `swcli`. Optional `MDTHOST_KEY` (ssh key).
- `SPLUNKHOST` (required): the Splunk host, for `splunk-deploy`. Optional `SPLUNKHOST_KEY` (ssh key).

Each script stops with a message when its host is unset.

## OpenTelemetry collector

The `otel-collector` service runs the pinned `otel/opentelemetry-collector-contrib:0.154.0` image with `config/otel.yaml`. It:

- receives network device telemetry over gRPC on host port **57000** (`yang_grpc`, the device dial-out target),
  keeps only the metrics the Splunk dashboards use and the interfaces gnmic keeps (`filter/cisco`) and gives them the gnmic label names
  `source` and `interface_name` with only identifying labels (`transform/cisco`),
- serves that dial-out data as Prometheus metrics on host port **9464** (`/metrics`), next to the dial-in data on 9273,
- scrapes gnmic-output (`gnmic-output:9273`) in three jobs (30s, 60s, 300s), each keeping the subscriptions with that
  sample-interval, so every sample is stored once, and collects host metrics from the host root mounted at `/hostfs`,
- exports the metrics to Splunk HEC. The token is read from `SPLUNK_HEC_TOKEN` in `gnmic/otel_env` (git-ignored), the URL from `SPLUNK_HEC_ENDPOINT` (required, e.g. `https://splunk.example.com:8088/services/collector`). The HEC certificate is verified; set `SPLUNK_HEC_INSECURE_SKIP_VERIFY=true` in `otel_env` only for a self-signed Splunk.

Inside the compose network it serves the health check on `:13133` and its own Prometheus self-telemetry on `:8888/metrics`. The monitor reads both (see [Environment variables](#environment-variables)).

## Monitoring

The `monitor` service provides a web UI and JSON API for inspecting the health and status of the entire MDT pipeline. Access it at <http://localhost:8080> or query the JSON API at `/api/status`. On Kubernetes, see [Monitor on Kubernetes](#monitor-on-kubernetes).

![Monitor pipeline view](docs/screenshots/monitor.png)

Target names are blurred in the screenshot.

The UI and API display:

- **Component health** — live status of Consul, NATS server, NATS consumer, gnmic-output, each gnmic collector (gnmic-1, gnmic-2), and the `otel-collector` (see [OpenTelemetry collector check](#opentelemetry-collector-check)).
- **Target list** — all targets from the configuration (with NetBox as the source, the targets the collectors loaded from NetBox) with their owner collector and current status. The owner is the Consul lock holder of the target (`gnmic/<cluster>/targets/<name>`); when no lock is found, the collector that most recently set the target's config.
- **Subscription status** — each target's subscriptions with their last-seen timestamp and data-point count.

Status values are:

- **OK** — healthy, receiving data at the expected rate.
- **WAITING** — component or subscription starting up.
- **STALE** — no new data received for 3 × the subscription's sample interval (minimum 2 minutes).
- **EMPTY** — the device answers the subscription but nothing reaches NATS, so the monitor never sees a data point (for example `xe_lag_info` on a switch without port-channels). Neutral: it does not degrade the target, which shows `OK (N empty)`.
- **NO_DATA** — subscription configured, never received a data point, and the device does not answer it (no subscribe responses counted by any gnmic collector). The target is NO_DATA.
- **ERROR** — configuration error or communication failure.

### Environment variables

The monitor reads these environment variables; defaults shown are used if unset:

| Variable | Default | Purpose |
|----------|---------|---------|
| `LISTEN` | `:8080` | HTTP listen address |
| `COLLECTORS` | `gnmic-1=http://gnmic-1:8800,gnmic-2=http://gnmic-2:8800` | Comma-separated list of collectors and their APIs. Set to empty to skip the collector checks (Kubernetes) |
| `NATS_URL` | `nats://nats:4222` | NATS server URL |
| `NATS_SUBJECT` | `mdt` | NATS subject being consumed |
| `NATS_MON_URL` | `http://nats:8222` | NATS monitoring API URL |
| `CONSUL_URL` | `http://consul:8500` | Consul HTTP API URL |
| `CLUSTER_NAME` | `mdt` | gnmic cluster name; the target locks are read from Consul KV `gnmic/<CLUSTER_NAME>/targets/` |
| `OUTPUT_URL` | `http://gnmic-output:9273/metrics` | gnmic-output metrics endpoint |
| `MDT_CONFIG` | `/app/config/mdt.yaml` | Path to gnmic collector configuration |
| `POLL_INTERVAL` | `15s` | How often to query components for status updates |
| `LOCAL_HOST_NAME` | (empty) | Display name of the local host; the podman defaults for `HOSTS` and `CONTAINER_EXPORTERS` apply only when it is set. Compose sets it from `MONITOR_HOST_NAME` (default `docker-host`) |
| `LOCAL_CONTAINER_EXPORTER` | (empty) | Set to any non-empty value to default `CONTAINER_EXPORTERS` to the local podman-exporter on port 9882 (compose.yaml sets it) |
| `HOSTS` | `<LOCAL_HOST_NAME>=http://host.containers.internal:9100` (only with `LOCAL_HOST_NAME`) | Comma-separated list of hosts to monitor; format: `name=http://host:9100,...` |
| `OTEL_HEALTH_URL` | `http://otel-collector:13133/` | OpenTelemetry collector health_check endpoint. Set to empty to skip this check |
| `OTEL_METRICS_URL` | `http://otel-collector:8888/metrics` | OpenTelemetry collector self-telemetry (Prometheus). Set to empty to skip this check. Both empty turns the collector check and the System tab panel off |
| `OTEL_FAIL_PCT` | `1` | Export failure threshold (%): failed / (sent + failed) metric points since the previous poll. At or above, the collector is not OK |
| `OTEL_QUEUE_PCT` | `80` | Exporter retry queue threshold (%): used / capacity. At or above, the collector is not OK |
| `HOST_NIC_INCLUDE` | `^(en\|eth\|em\|bond\|ib)[a-z0-9]*$` | Regex pattern for network interfaces to include |
| `CONTAINER_EXPORTERS` | (empty, no container rows) | Optional. Comma-separated `name=url` of prometheus-podman-exporter endpoints; `name` must match a `HOSTS` name. Unset: no container rows, unless `LOCAL_CONTAINER_EXPORTER` is set |
| `CONTAINER_INCLUDE` | (empty, all containers) | Optional regex; only containers whose name matches are shown |
| `HOST_CPU_WARN` / `HOST_CPU_CRIT` | `80` / `95` | CPU usage thresholds (%) |
| `HOST_MEM_WARN` / `HOST_MEM_CRIT` | `85` / `95` | Memory usage thresholds (%) |
| `HOST_DISK_WARN` / `HOST_DISK_CRIT` | `80` / `90` | Disk usage thresholds (%) |
| `HOST_NET_WARN` / `HOST_NET_CRIT` | `70` / `90` | Network utilization thresholds (%) |

#### OpenTelemetry collector check

The `otel-collector` component is OK only when all of these hold:

- the health endpoint returns HTTP 200 with status `Server available`,
- the self-telemetry scrape succeeds,
- the export failure ratio since the previous poll is below `OTEL_FAIL_PCT` (no metric points sent or failed in that interval counts as no failure),
- every exporter's retry queue is below `OTEL_QUEUE_PCT`.

On the first poll there is no previous sample, so only health and queue are judged. The detail shows the first failing reason, or a short summary such as `sent 1200 points/s, 0.0% failed, queue 0%`.

The System tab shows an **OpenTelemetry collector** panel, present only when the metrics scrape works: a summary line (RSS, CPU, uptime), one row per exporter (sent/s, failed/s, queue used out of capacity) and one row per receiver (accepted/s, refused/s, failed/s). Rates show `n/a` until there are two polls.

### Host metrics

When `HOSTS` is configured, the monitor scrapes node_exporter instances and displays host metrics in the web UI. Each host shows:

- **CPU** — usage averaged over 5 minutes
- **Memory** — memory used as a percentage of total
- **Disks** — used percentage for each real filesystem (excluding virtual/temporary filesystems)
- **NICs** — utilization as a percentage of link speed, averaged over 1 minute, for each physical network interface (matched by the `HOST_NIC_INCLUDE` regex)

When `CONTAINER_EXPORTERS` is set for a host, its running containers are listed under the host (expand the host row). Each container shows:

- **CPU** — percent of one core, computed from the change in CPU time since the previous poll (can exceed 100% on multi-core containers). `n/a` on the first poll
- **Memory** — memory in use; with a percentage of the limit when the container has a `--memory` limit

Container values have no thresholds or levels.

Each metric has one of four levels:

- **OK** — value below the `WARN` threshold
- **WARN** — value at or above the `WARN` threshold, but below the `CRIT` threshold
- **CRIT** — value at or above the `CRIT` threshold
- **UNKNOWN** — metric data not available

A host's overall level is the worst of its metrics.

#### Monitoring an additional host

To monitor a host other than `docker-host`, run `node_exporter` on that host (for example, version v1.12.1 from `docker.io/prom/node-exporter`), then add it to `HOSTS`:

```bash
export MONITOR_HOSTS="$(hostname)=http://host.containers.internal:9100,other-host=http://192.0.2.10:9100"
podman-compose up -d
```

To rename the local host's row and its container rows without overriding `HOSTS` or `CONTAINER_EXPORTERS`, set `MONITOR_HOST_NAME` (for example `export MONITOR_HOST_NAME=$(hostname)`). `MONITOR_HOSTS` and `MONITOR_CONTAINER_EXPORTERS` fully override the name when set.

#### Container metrics

The compose stack runs `prometheus-podman-exporter` (service `podman-exporter`, port 9882) against the rootless podman socket of the host user. Set `PODMAN_UID` to the output of `id -u` on the host (default 1000), and make sure the podman socket exists at `${XDG_RUNTIME_DIR}/podman/podman.sock`. The monitor reads it through `CONTAINER_EXPORTERS`, which the compose file enables for the local host (`<MONITOR_HOST_NAME or docker-host>=http://host.containers.internal:9882`). Override with `MONITOR_CONTAINER_EXPORTERS`.

`podman-exporter` has `restart: unless-stopped`, so if the socket appears after the container has started, the exporter retries on its own and no restart is needed.

#### Rootless podman socket at boot

Optional host prerequisite, not managed by this repo: the rootless podman API socket must exist at every boot. If your host already provides it (for example `systemctl --user enable --now podman.socket`), nothing more is needed. Otherwise install [`scripts/podman-api.service`](scripts/podman-api.service) once, as the stack user (uid of `PODMAN_UID`), from a real login session (ssh or `machinectl shell`), not `su`:

```bash
mkdir -p ~/.config/systemd/user
cp scripts/podman-api.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now podman-api.service
sudo loginctl enable-linger "$(whoami)"
```

Do not enable `podman.socket` as well; both bind the same path. Check with `curl --unix-socket ${XDG_RUNTIME_DIR}/podman/podman.sock http://d/v5.0.0/libpod/_ping` (expect `OK`). If the path exists as an empty directory (left by a container start before the socket existed), stop the service, `rmdir` it and start the service again. Without the socket the stack still runs; the monitor just shows no container rows.

#### Security

`node_exporter` listens unauthenticated on port 9100 on all interfaces of the host. On production networks, restrict access to port 9100 to the monitor's address using the host firewall. `prometheus-podman-exporter` listens the same way on port 9882 and exposes container names and resource use; restrict it too.

## Splunk app

[splunk/mdt_infra_monitoring/](splunk/mdt_infra_monitoring/) is the Splunk app **MDT Infrastructure
Monitoring** on the Splunk host. It holds the dashboards Network
Overview (the start page), Switch Overview, Switch Details, Wireless Overview and Wireless Client
Details, one XML file per dashboard in `default/data/ui/views/`.
Install it, package it or change it: see [splunk/README.md](splunk/README.md). Screenshots: [splunk/README.md](splunk/README.md#dashboards).

Client Search (`client_search.xml`, generated by [splunk/tools/gen_client_search.py](splunk/tools/gen_client_search.py)
with `python3 splunk/tools/gen_client_search.py`) lists every client seen in the time range, one row per MAC:
wired (edge port MAC table entries with their IPs from ARP and the switch, port and VLAN) or wireless (WLC
hostname, AP and SSID). The single text box matches a MAC in any format, an IP or a name, case-insensitive.
A click opens Interface Details or Wireless Client Details. Network Overview is a classic
Simple XML dashboard and needs the `network-diagram-viz` app; the others are Dashboard Studio.

Network Overview places the topology by device role. Roles are KV store entries (pattern with `*`
to role: core, distribution, access, wlc, firewall, server, hidden), edited on the **Topology
settings** tab of Network Overview (script `appserver/static/topology_settings.js`, which writes the
collection over the KV store REST API); the collection starts empty. Role `hidden` leaves a device
and its links out of the topology, for example servers. The layout is computed in
`mdt_topology_positions` in `default/macros.conf`. A new KV store collection needs one Splunk
restart after its first deploy.

Switch Details is generated: edit [splunk/tools/gen_switch_details.py](splunk/tools/gen_switch_details.py)
and run `python3 splunk/tools/gen_switch_details.py`, which rewrites `switch_details.xml`. Its searches
use the macros in `default/macros.conf`.

The port view is the custom Dashboard Studio visualization `port_faceplate` (Splunk 10.4+), source in
[splunk/viz/](splunk/viz/). A yellow bolt on a port means it is drawing PoE, a red bolt means PoE was denied (`mdt_poe_port` in `default/macros.conf`). Fibre (blue) or copper (green) comes from the inserted transceiver (`mdt_xcvr_media`: IOS-XE connector LC, SC, MPO, MU, ST, FC, MTP or optical is fibre, anything else such as "Copper pigtail" is copper; NX-OS `transceiverType`); ports without transceiver info fall back to the interface name (module 1+, 25G and faster, NX-OS names). The faceplate is labelled with the switch model (`C9300-24P`; stack members as `Switch 2 · C9300-24P`, `Switch 1` when unknown) from `mdt_model` in `default/macros.conf`: the gnmic chassis part number, else the platform a CDP neighbour reports. Its built bundle is committed in
`appserver/static/visualizations/port_faceplate/` together with `default/visualizations.conf`, so the
app needs no build on the host. After changing the source, rebuild and copy the bundle into the app:

```bash
cd splunk/viz && npm install && npm run sync && npm run check
```

`npm run check` runs the layout parser checks (`check-layout.mjs`). The layout is in
`src/layout.js`, the drawing in `src/visualization.js`. Studio loads `visualization.js` from a URL that
browsers cache for a year and that changes only with a Splunk upgrade, so the published
`visualization.js` is a small loader (`loader.js`) that fetches the bundle, `faceplate.js`, with a fresh
query string: a deployed change shows on the next page load. Changes to the loader itself need a
Splunk Web restart (`/services/server/control/restart_webui`) and a cleared browser cache.

Deploy it with:

```bash
SPLUNKHOST=user@<splunk-host> SPLUNK_AUTH=admin:<password> SPLUNKHOST_PASS=<sudo password> SPLUNKHOST_KEY=~/.ssh/<key> scripts/splunk-deploy
```

Without a Splunk host of your own, `scripts/splunk-package` writes a `.spl` file to install from Splunk Web (Apps > Manage Apps).

The script replaces the app's `default/` on the host and reloads the app, views and navigation
without restarting Splunk. Edits made in Splunk Web land in the app's `local/` folder and would
override the repo version, so the script refuses to deploy while `local/` holds any view: copy
the edited view into the repo, delete it on the host, then deploy.

## Versioning

- One SemVer number lives in [`VERSION`](VERSION). The monitor UI header, the gnmic monitor copy (`gnmic/monitor/VERSION`), the kustomize label `app.kubernetes.io/version`, the compose label `io.mdt.version` and the monitor image tag in `gnmic/k8s/monitor.yaml` all carry it; `gnmic/k8s/check` fails when they differ.
- Every PR that changes what gets deployed bumps it: `scripts/bump-version X.Y.Z`. Patch for a fix, minor for a feature, major for a breaking change. Docs-only PRs do not bump.
- After merge, tag the commit `vX.Y.Z` and publish a GitHub release.
- See the running version:
  - Kubernetes: `kubectl -n mdt get pods -L app.kubernetes.io/version`
  - Compose: `podman ps --format '{{.Names}} {{index .Labels "io.mdt.version"}}'`
  - Monitor: the version in the UI header.
- The Splunk app (`splunk/mdt_infra_monitoring/default/app.conf`) keeps its own version.

## Ports

| Port | Service | Purpose |
|------|---------|---------|
| 9273 | gnmic-output | Prometheus `/metrics` endpoint |
| 57000 | otel-collector | Device telemetry (`yang_grpc`) |
| 9464 | otel-collector | Prometheus `/metrics` for device dial-out data (`yang_grpc`); dial-in data is on 9273 |
| 13133 | otel-collector | Health check (internal to the compose network; Kubernetes: Service port for the monitor) |
| 8888 | otel-collector | Collector self-telemetry, `/metrics` (internal; Kubernetes: Service port for the monitor) |
| 9100 | node-exporter | Host metrics endpoint |
| 9882 | podman-exporter | Container metrics endpoint |
| 4222 | NATS | Message bus (published only by `compose.debug.yaml`) |
| 8500 | Consul | HTTP API / UI (published only by `compose.debug.yaml`) |
| 8600/udp | Consul | DNS (published only by `compose.debug.yaml`) |
| 8800 | gnmic | Clustering API (internal) |
| 8443 | monitor | Manager GUI and API, HTTPS behind a login (podman: published, `MDT_HTTPS_PORT`; Kubernetes: ClusterIP Service `monitor`, use port-forward) |
| 57400 | targets | gNMI dial-in port on switches |
| 9339 | targets | gNMI dial-in port on Palo Alto firewalls |

## MDT vs SNMP benchmark

[bench/snmp-vs-mdt](bench/snmp-vs-mdt/) measures MDT streaming against SNMPv3 polling of the same data on one
Catalyst switch: switch CPU per process, wire bytes and packets, sample delivery, rate accuracy and collector CPU, at
the production intervals and in a 30 s to 1 s sweep. Results: [REPORT.md](bench/snmp-vs-mdt/REPORT.md). In short: on this switch MDT
costs more switch CPU than polling and drops samples below 10 s; it wins on exact (switch-timestamped) rates and
fewer packets.
