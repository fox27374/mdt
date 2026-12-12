# MDT Infrastructure Monitoring (Splunk app)

Dashboards for the switch and wireless telemetry collected by `gnmic/` and the OTel collector (`gnmic/config/otel.yaml`).
App folder: `splunk/mdt_infra_monitoring/`. Requires Splunk 10.4 or later (Dashboard Studio, custom viz).

## Requirements

- **Indexes**
  - `cisco_metrics`: a metrics index (all `mstats` searches).
  - `cisco_syslog`: an events index (switch syslog, Switch Details and Interface Details logs).
- **Dependency**: the Splunkbase app **Network Diagram Viz** (app id `network-diagram-viz`). Network Overview draws its
  topology with it. Without it, Network Overview shows a notice and an empty diagram; the other dashboards work.
  The port faceplate visualization ships in the app, no dependency.

## Install

Folder copy (any Splunk host):

```bash
cp -R splunk/mdt_infra_monitoring $SPLUNK_HOME/etc/apps/
$SPLUNK_HOME/bin/splunk restart
```

Or a package: run `scripts/splunk-package` (writes `mdt_infra_monitoring.spl` to the repo root, or to a path you give),
then in Splunk Web go to **Apps > Manage Apps > Install app from file**, pick the `.spl`, and restart when asked.

The built visualization bundle is committed, so installing needs no Node.js.

## Dashboards

Names, addresses and MACs are blurred in the screenshots.

**Network Overview**: the topology from CDP, links coloured by port health (green ok, yellow MTU/CRC errors, red duplex
mismatch), click a node or link to drill down.

![Network Overview](../docs/screenshots/network-overview.png)

**Switch Details**: port faceplate, CPU, memory, PoE, top interfaces by utilization and errors, throughput and errors over time.

![Switch Details](../docs/screenshots/switch-details.png)

**Interface Details**: one port with its status, error kinds and the far end of its CDP link side by side.

![Interface Details](../docs/screenshots/interface-details.png)

**Telemetry Ingest**: metrics per second by pipeline, devices sending or silent, subscriptions and licence use.

![Telemetry Ingest](../docs/screenshots/telemetry-ingest.png)

## Index names

Every search reads the indexes through two macros in `default/macros.conf`:

| Macro | Default definition |
|-------|--------------------|
| `mdt_metrics_index` | `index=cisco_metrics` |
| `mdt_syslog_index` | `index=cisco_syslog` |

To use other index names, do not edit the app. Override the macros in `local/macros.conf` of the app, or in
**Settings > Advanced search > Search macros** (`mdt_metrics_index`, `mdt_syslog_index`).

The licence and storage panels of Telemetry Ingest read the index names from these two macros over REST, so they
follow an override too.

## Sites

Every metric has a `site` dimension (set in `gnmic/config/mdt.yaml` and `gnmic/config/otel.yaml`, see the root README). The
**Site** dropdown on each dashboard picks the site, and the searches on that dashboard read only that site:

- The default is `ibk-lab`. The list comes from `mcatalog values(site)` over the metrics index.
- Network Overview has no All choice: its topology and health panels show one site.
- Client Search and Telemetry Ingest have an **All sites** choice (`*`).
- Wireless Overview, Wireless Client Details, Switch Details, Interface Details and Firewall Details show one site. Their device dropdown lists the devices of that site.
- Drilldowns pass the site on (`form.site`), so a link from one site lands on that site.
- Syslog has no site: the syslog panels show the events of the device, whatever its site.
- Data from before the `site` tag was deployed has no site and shows under no choice. Charts start at the deploy.
- Telemetry Ingest's licence and index storage panels are per index, not per site. The per-device licence panels (Device dropdown) follow the site; their metrics bytes are estimated: each day's metrics-index licence split by datapoint share. Syslog bytes per device are exact.
- The per-device licence panels read the hourly scheduled report `mdt_license_by_device` (`default/savedsearches.conf`), so they show data from its last run, not a live search.

## Data contract

The dashboards expect these series. Device name is the `extracted_source` dimension (gnmic and OTel).

| Source | Metric names | Dimensions used | Used for |
|--------|--------------|-----------------|----------|
| gnmic IOS-XE | `mdt_xe_*` (if_stats, if_info, cpu_stats, mem_stats, poe_stats, cdp_info, mac_info, arp_info, inventory) | `extracted_source`, `interface_name` | interfaces, CPU, memory, PoE, CDP, MAC and ARP tables, switch model |
| gnmic NX-OS | `mdt_nx_*` (if_stats, if_info, cpu_stats, mem_stats, cdp_info, lldp_info, mac_info, arp_info) | `extracted_source`, `interface_name` | same as IOS-XE |
| gnmic WLC | `mdt_wl_*` (info, client_stats, radio_info, ap_stats) | `extracted_source` (WLC name) | wireless overview, client details, client search |
| gnmic PAN-OS | `mdt_panos_*` (if_stats, if_info; `mdt_panos_xml_*` = PAN-OS XML API: session, dp, ha, counters, env, system, license) | `extracted_source`, `interface_name`; `unit`, `counter`, `sensor`, `feature` on the XML API series | Firewall Details |
| OTel dial-out | `cisco.*` (in-octets, speed, power-consumption, part-no_info, device-name_info, port_info, ...) | `extracted_source`, `interface_name` | interfaces, PoE, models, MAC table |
| Collector host | `system.*`, `up`, `scrape_*` | none | excluded from device lists |

Label-valued metrics (PoE oper state, PD class, interface oper status) are published as value-1 series with the state as a
label. Macros in `default/macros.conf` read the gnmic and OTel forms of each topic and return one common shape.

Syslog: events with `host` = device name, read by Switch Details and Interface Details.

The gnmic configs (`gnmic/config/*.yaml`) and the OTel config (`gnmic/config/otel.yaml`) in this repo produce these
names. Changing a collector's metric names means changing the macros too.

Telemetry Ingest decides expected devices from the last 7 days of data (the pipeline is derived from the metric name
prefix). A device that goes silent shows as silent in the picked range.

## Topology settings (Network Overview)

Device roles (core, distribution, access, wlc, firewall, server, hidden) are entries in the KV store collection
`mdt_device_roles`. It starts empty: open **Network Overview > Topology settings** and add patterns (`*` is a wildcard,
for example `core-sw*`). Writing needs the `power` or `admin` role.

## Maintaining the dashboards

- Dashboard Studio and generated views: edit the generator in `splunk/tools/gen_<name>.py`, then regenerate with
  `python3 splunk/tools/gen_<name>.py`. Do not edit the view XML by hand. The generators write the whole file, and a
  second run changes nothing.
- `default/data/ui/views/network_overview.xml` is a classic (Simple XML) dashboard with no generator: edit it directly.
- Macros: `default/macros.conf`. Their header comment explains the shapes.
- Visualization: see [viz/README.md](viz/README.md) (`port_faceplate`).
- Deploy over ssh: `scripts/splunk-deploy` (needs `SPLUNKHOST`, see the root README, Maintainer scripts).
