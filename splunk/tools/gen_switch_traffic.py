# Generates the Switch Traffic dashboard (Dashboard Studio JSON in views/switch_traffic.xml).
# Counters only (in/out octets, in/out errors): no speed, status or utilization. Same macros as Switch Details.
# Edit this script, not the XML:  python3 splunk/tools/gen_switch_traffic.py  then scripts/splunk-deploy
import json, os, re, sys

OUT = os.path.join(sys.path[0], "..", "mdt_infra_monitoring", "default", "data", "ui", "views", "switch_traffic.xml")

N = "$tk_node$"
phys = "| `mdt_physical_ports`"

# Base searches run once; chains post-process their results.
bases = {
    "ds_sites": "| mcatalog values(site) as site WHERE `mdt_metrics_index` | mvexpand site | rename site as label | eval value=label",
    "ds_nodes": "`mdt_nodes($global_time.earliest$, $site$)`",
    # Per-minute rates of front-panel ports (no double counting via port-channels or VLANs).
    "ds_rates": f"`mdt_if_counters({N},*, $site$)` {phys} | `mdt_if_rates`",
}
# Time charts leave out the current 5-minute bucket: not every port has reported in it yet, so its sum is too low.
chains = {  # name: (base, post-process)
    "ds_throughput": ("ds_rates", "| bin _time span=5m | where _time + 300 <= now() | stats avg(in_bps) as in avg(out_bps) as out by _time interface "
                      "| stats sum(in) as in sum(out) as out by _time "
                      "| eval \"In (Mb/s)\"=round(in / 1000000, 2), \"Out (Mb/s)\"=round(out / 1000000, 2) | fields - in out"),
    "ds_errors": ("ds_rates", "| bin _time span=5m | where _time + 300 <= now() | timechart span=5m sum(in_errs) as \"In errors\" sum(out_errs) as \"Out errors\""),
    # Errors per 5 minutes (sparkline) and their running total over the range (the big number). Current bucket included.
    "ds_err_tile": ("ds_rates", "| bin _time span=5m | stats sum(in_errs) as e_in sum(out_errs) as e_out by _time "
                    "| eval errors=e_in + e_out | sort 0 _time | accum errors as total | fields _time errors total"),
    # Interfaces with counters in each complete 5-minute bucket.
    "ds_reporting": ("ds_rates", "| timechart span=5m dc(interface) as Interfaces | where _time + 300 <= now()"),
    # Peak of in or out per interface, in Mb/s.
    "ds_top_peak": ("ds_rates", "| eval peak=round(max(in_bps, out_bps) / 1000000, 2) | stats max(peak) as \"Peak (Mb/s)\" by interface "
                    "| sort - \"Peak (Mb/s)\" | head 5"),
    "ds_top_errors": ("ds_rates", "| stats sum(in_errs) as \"In errors\" sum(out_errs) as \"Out errors\" by interface "
                      "| eval total='In errors' + 'Out errors' | where total > 0 | sort - total | head 5 | fields - total"),
    "ds_table": ("ds_rates", "| stats avg(in_bps) as ain avg(out_bps) as aout max(in_bps) as pin max(out_bps) as pout "
                 "sum(in_errs) as \"In errors\" sum(out_errs) as \"Out errors\" by interface "
                 "| eval \"Avg in (Mb/s)\"=round(ain / 1000000, 2), \"Avg out (Mb/s)\"=round(aout / 1000000, 2), "
                 "\"Peak in (Mb/s)\"=round(pin / 1000000, 2), \"Peak out (Mb/s)\"=round(pout / 1000000, 2) "
                 "| fields - ain aout pin pout | rename interface as Interface | sort 0 Interface"),
    "ds_nodata": ("ds_rates", f"| stats count | where count=0 "
                  f"| eval Note=\"No interface counters for {N} in this range. Switch Traffic needs the counters of the device.\" | fields Note"),
}

GEN = "mdt_nodes|mdt_if_counters"
# Generating macros start with mstats, so they need a leading pipe, at query start and inside subsearches.
bases = {k: re.sub(r"(^|\[)`(" + GEN + ")", r"\1| `\2", q) for k, q in bases.items()}
dataSources = {k: {"type": "ds.search", "name": k[3:], "options": {"query": q}} for k, q in bases.items()}
dataSources.update({k: {"type": "ds.chain", "name": k[3:], "options": {"extend": b, "query": q}} for k, (b, q) in chains.items()})

# Tile: latest value big, the range as a sparkline below. No levels: neutral colour. major = column of the big number
# (default: last point of the sparkline).
def tile(title, d, field, unit="", major=None):
    major_value = f"> primary | seriesByName(\"{major}\") | lastPoint()" if major else "> sparklineValues | lastPoint()"
    options = {"sparklineValues": f"> primary | seriesByName(\"{field}\")", "majorValue": major_value,
               "sparklineDisplay": "below", "trendDisplay": "off", "majorColor": "#708794", "sparklineStrokeColor": "#708794",
               # Fixed font size: the automatic one fills the tile and leaves the sparkline a 1 px strip.
               "majorFontSize": 44, "showSparklineAreaGraph": True, "showSparklineTooltip": True}
    if unit:
        options.update({"unit": unit, "unitPosition": "after"})
    return {"type": "splunk.singlevalue", "title": title, "dataSources": {"primary": d}, "options": options}

def chart(kind, title, d, **opts):
    return {"type": kind, "title": title, "dataSources": {"primary": d}, "options": opts, "showProgressBar": True}

# Clicking an interface opens its Interface Details (same tab), with the device and time range.
def open_port(port):
    return [{"type": "drilldown.customUrl", "options": {"url": "/app/mdt_infra_monitoring/interface_details?form.tk_node=" + N
             + "&form.tk_interface=" + port + "&form.global_time.earliest=$global_time.earliest$&form.global_time.latest=$global_time.latest$&form.site=$site$",
             "newTab": False}}]
viz = {
    "viz_nodata": {"type": "splunk.table", "dataSources": {"primary": "ds_nodata"}, "options": {},
                   "containerOptions": {"visibility": {"hideWhenNoData": True}}},
    "viz_reporting": tile("Interfaces reporting (last complete 5 min)", "ds_reporting", "Interfaces"),
    "viz_in": tile("Current in (last complete 5 min)", "ds_throughput", "In (Mb/s)", unit="Mb/s"),
    "viz_out": tile("Current out (last complete 5 min)", "ds_throughput", "Out (Mb/s)", unit="Mb/s"),
    "viz_errors": tile("Errors in range (in + out)", "ds_err_tile", "errors", major="total"),
    "viz_throughput": chart("splunk.line", "Throughput, sum of all ports (5 min average)", "ds_throughput"),
    "viz_error_chart": chart("splunk.column", "Errors per 5 min (all ports)", "ds_errors", stackMode="stacked"),
    "viz_top_peak": {**chart("splunk.bar", "Top 5 interfaces by peak traffic (Mb/s, in or out); click to open", "ds_top_peak", legendDisplay="off"),
                     "eventHandlers": open_port("$row.interface.value$")},
    "viz_top_errors": {**chart("splunk.bar", "Top 5 interfaces with errors; click to open", "ds_top_errors", stackMode="stacked", legendDisplay="bottom"),
                       "eventHandlers": open_port("$row.interface.value$")},
    "viz_table": {**chart("splunk.table", "Interfaces; click a row to open", "ds_table", count=100),
                  "eventHandlers": open_port("$row.Interface.value$")},
}

inputs = {
    "input_site": {"type": "input.dropdown", "title": "Site", "dataSources": {"primary": "ds_sites"},
                   "options": {"token": "site", "defaultValue": "ibk-lab", "items": ">frame(label, value) | objects()"},
                   "context": {"label": ">primary | seriesByName(\"label\") | renameSeries(\"label\")",
                               "value": ">primary | seriesByName(\"value\") | renameSeries(\"value\")"}},
    "input_time": {"type": "input.timerange", "title": "Time range",
                   "options": {"token": "global_time", "defaultValue": "-4h@m,now"}},
    "input_node": {"type": "input.dropdown", "title": "Device", "dataSources": {"primary": "ds_nodes"},
                   "options": {"token": "tk_node", "selectFirstSearchResult": True,
                               "items": ">frame(label, value) | objects()"},
                   "context": {"label": ">primary | seriesByName(\"node\") | renameSeries(\"label\")",
                               "value": ">primary | seriesByName(\"node\") | renameSeries(\"value\")"}},
}

rows = [  # (item, x, y, w, h)
    ("viz_nodata", 0, 0, 1440, 80),
    ("viz_reporting", 0, 80, 360, 200), ("viz_in", 360, 80, 360, 200),
    ("viz_out", 720, 80, 360, 200), ("viz_errors", 1080, 80, 360, 200),
    ("viz_top_peak", 0, 280, 720, 260), ("viz_top_errors", 720, 280, 720, 260),
    ("viz_throughput", 0, 540, 720, 320), ("viz_error_chart", 720, 540, 720, 320),
    ("viz_table", 0, 860, 1440, 480),
]
layout = {
    "type": "grid",
    "globalInputs": ["input_time", "input_site", "input_node"],
    "layoutDefinitions": {"layout_1": {"type": "grid", "options": {"width": 1440, "height": 1340},
        "structure": [{"item": i, "type": "block", "position": {"x": x, "y": y, "w": w, "h": h}} for i, x, y, w, h in rows]}},
    "tabs": {"items": [{"label": "Switch", "layoutId": "layout_1"}]},
}

definition = {
    "title": "Switch Traffic",
    "description": "Interface traffic and errors of one switch from its four counters: in and out octets, in and out errors. Covers gnmic (IOS-XE, NX-OS) and OTel dial-out (IOS-XE) telemetry.",
    "inputs": inputs,
    "defaults": {"dataSources": {"ds.search": {"options": {"queryParameters": {
        "earliest": "$global_time.earliest$", "latest": "$global_time.latest$"}, "refresh": "90s", "refreshType": "delay"}}}},
    "visualizations": viz,
    "dataSources": dataSources,
    "layout": layout,
    "applicationProperties": {},
}

xml = ('<dashboard version="2" theme="dark">\n    <label>Switch Traffic</label>\n'
       '    <description>Interface traffic and errors of one switch: in and out octets, in and out errors</description>\n'
       '    <definition><![CDATA[\n' + json.dumps(definition, indent=1) + '\n    ]]></definition>\n</dashboard>\n')
open(sys.argv[1] if len(sys.argv) > 1 else OUT, "w").write(xml)
