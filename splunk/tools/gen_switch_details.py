# Generates the Switch Details dashboard (Dashboard Studio JSON in views/switch_details.xml).
# Edit this script, not the XML:  python3 splunk/tools/gen_switch_details.py  then scripts/splunk-deploy
import json, os, sys

OUT = os.path.join(sys.path[0], "..", "mdt_infra_monitoring", "default", "data", "ui", "views", "switch_details.xml")

N = "$tk_node$"
phys = "| `mdt_physical_ports`"
# Catalyst uplink slots show up twice (GigabitEthernet1/1/4 and TenGigabitEthernet1/1/4); keep one per slot, the up one, else the faster.
slots = (f"{phys} | rex field=interface \"^\\D+(?<path>\\d+(/\\d+)+)\" "
         "| sort 0 - oper_up - speed | dedup keepempty=true node path | sort 0 interface | fields - path")

# Optics DOM per port (mdt_xcvr): status as in Interface Details (keep both in step). "–" without DOM, and for Rx/Tx/current when the link is down; values shown as in Interface Details (shown).
XCVR_EVAL = ("| eval dom=if(high_alarm != 0 OR low_alarm != 0 OR high_warn != 0 OR low_warn != 0, 1, 0) "
             "| eval alarm=if((high_alarm != 0 AND value > high_alarm) OR (low_alarm != 0 AND value < low_alarm), 1, 0) "
             "| eval warn=if((high_warn != 0 AND value > high_warn) OR (low_warn != 0 AND value < low_warn), 1, 0) "
             "| eval link=if(sensor == \"Rx Power\" OR sensor == \"Tx Power\" OR sensor == \"Current\", 1, 0) "
             "| eval shown=if(dom == 0 OR (oper_up == 0 AND link == 1 AND value == 0), 0, 1) "
             "| eval status=case(dom == 0 OR (oper_up == 0 AND link == 1), \"–\", alarm == 1, \"alarm\", warn == 1, \"warn\", true(), \"ok\")")

# Base searches run once; chains post-process their results.
bases = {
    "ds_sites": "| mcatalog values(site) as site WHERE `mdt_metrics_index` | mvexpand site | rename site as label | eval value=label | append [| makeresults | eval label=\"All sites\", value=\"*\"] | fields label value",
    "ds_nodes": "`mdt_nodes($global_time.earliest$, $site$)`",
    # Every interface with state, CDP neighbour and learned MACs; chains filter to front-panel ports.
    "ds_status": f"`mdt_if_status({N}, $site$)` | join type=left node interface [`mdt_cdp({N}, $site$)` "
                 f"| stats values(neighbour) as neighbour by node interface] "
                 f"| join type=left node interface [`mdt_mac({N},*)` | eval entry=mac.if(vlan==\"-\", \"\", \" (VLAN \".vlan.\")\") "
                 f"| stats dc(mac) as macs values(entry) as mac_list by node interface] "
                 # PoE per port, joined on the interface key: gnmic and OTel name the same port with the same short or long form.
                 f"| eval inorm=`mdt_ifkey(interface)` | join type=left node inorm [`mdt_poe_port({N})` "
                 f"| eval inorm=`mdt_ifkey(interface)` | fields node inorm poe_w poe_state pd_class] "
                 # Port-channel a member port belongs to (port-channel103, the key the port-channel rows use).
                 f"| join type=left node inorm [`mdt_lag_members({N})` | rename member as inorm, po as port_channel | fields node inorm port_channel] "
                 # Errors in the time range, for the red frame on the faceplate.
                 f"| join type=left node interface [`mdt_if_counters({N},*, $site$)` | `mdt_if_rates` "
                 f"| stats sum(in_errs) as in_errs sum(out_errs) as out_errs by node interface | where in_errs + out_errs > 0]",
    # Per-minute rates of front-panel ports (no double counting via port-channels or VLANs), with link speed.
    "ds_rates": f"`mdt_if_counters({N},*, $site$)` {phys} | `mdt_if_rates` "
                f"| join type=left node interface [`mdt_if_status({N}, $site$)` | fields node interface speed] "
                f"| eval util=round(max(in_bps, out_bps) / speed * 100, 4)",
    # Tiles: one value per 5 minutes over the range; the tile shows the last one big, the rest as a sparkline.
    "ds_cpu": f"`mdt_cpu({N}, $site$)` | timechart span=5m avg(cpu) as cpu | where isnotnull(cpu) | eval cpu=round(cpu, 0)",
    "ds_mem": f"`mdt_mem({N}, $site$)` | timechart span=5m avg(mem) as mem | where isnotnull(mem) | eval mem=round(mem, 0)",
    # PoE drawn as percent of PoE capacity (drawn + free), per stack member added up. XE dial-in and dial-out.
    "ds_poe_pct": (f"| mstats avg(mdt_xe_poe_stats_consumed_poe_power) as used avg(mdt_xe_poe_stats_available_power) as free "
                   f"WHERE `mdt_metrics_index` extracted_source=\"{N}\" span=5m BY poe_switch_switch_num "
                   f"| append [| mstats avg(\"cisco.consumed-poe-power\") as used avg(\"cisco.available-power\") as free "
                   f"WHERE `mdt_metrics_index` extracted_source=\"{N}\" span=5m BY power-stack-name] "
                   "| stats sum(used) as used sum(free) as free by _time | where used + free > 0 "
                   "| eval pct=round(used / (used + free) * 100, 0) | fields _time pct"),
    # Front-panel ports up, per 5 minutes: latest oper status per port in each bucket, one port per slot like the
    # faceplate. XE / NX dial-in and dial-out. The current bucket is left out: not every port has reported in it yet.
    "ds_ports_up": (f"| mstats latest_time(_value) as t WHERE `mdt_metrics_index` site=\"$site$\" "
                    f"(metric_name=\"mdt_xe_if_info_oper_status\" OR metric_name=\"mdt_nx_if_info_oper_status\") extracted_source=\"{N}\" "
                    "span=5m BY interface_name oper_status | eval up=if(match(oper_status, \"(?i)^(up|if-oper-state-ready)\"), 1, 0) "
                    f"| append [| mstats latest_time(_value) as t WHERE `mdt_metrics_index` site=\"$site$\" metric_name=\"cisco.speed\" extracted_source=\"{N}\" "
                    "span=5m BY interface_name oper-status | eval up=if('oper-status'==\"if-oper-state-ready\", 1, 0)] "
                    f"| sort 0 _time interface_name - t | dedup _time interface_name | rename interface_name as interface {phys} "
                    "| rex field=interface \"^\\D+(?<path>\\d+(/\\d+)+)\" | sort 0 _time - up | dedup keepempty=true _time path "
                    "| where _time + 300 <= now() | stats count as total sum(up) as up by _time "
                    "| eval pct=round(up / total * 100, 0) | fields _time pct"),
    # MACs on port-channels and VLANs; the Interfaces table shows those on front-panel ports.
    "ds_mac": f"`mdt_mac({N},*)` | where NOT (`mdt_is_physical`) | sort interface vlan mac | rename interface as Interface, vlan as VLAN, mac as MAC | fields - node",
    # Optics DOM of every port with its status and part number. Chains keep the ports with DOM.
    "ds_xcvr": (f"`mdt_xcvr({N}, $site$)` | join type=left node interface [`mdt_if_status({N}, $site$)` | fields node interface oper_up] "
                + XCVR_EVAL + f" | join type=left node interface [`mdt_xcvr_part({N})` | fields node interface part]"),
    "ds_logs": f"`mdt_syslog_index` host=\"{N}\" | eval severity=mvindex(severity, 0), message=mvindex(message, 0) "
               f"| table _time severity message | sort - _time | head 200",
}
# Time charts leave out the current 5-minute bucket: not every port has reported in it yet, so its sum is too low.
chains = {  # name: (base, post-process)
    # One row per front-panel port for the port_faceplate visualization (the viz lays the ports out itself).
    # Stack member (first number of the name) joins the switch model: the strip label shows it.
    "ds_ports": ("ds_status", f"{slots} | rex field=interface \"^\\D+(?<member>\\d+)/\" "
                 f"| join type=left node member [| `mdt_model({N})` | fields node member model] | fillnull value=\"\" model "
                 # Media from the inserted optic (mdt_xcvr_media); empty when unknown: the faceplate then goes by the interface name.
                 f"| join type=left node interface [`mdt_xcvr_media({N})`] | fillnull value=\"\" media "
                 f"| eval state=case(admin_up==0, \"admin down\", oper_up==1, \"up\", true(), \"down\") "
                 # Uplinks learn hundreds of MACs; the first 5 are listed, the count is in macs.
                 "| eval neighbour=mvjoin(neighbour, \", \"), mac_list=mvjoin(mvindex(mac_list, 0, min(4, mvcount(mac_list) - 1)), \", \") "
                 "| fillnull value=0 macs | fillnull value=\"\" neighbour mac_list "
                 "| eval port_channel=if(isnull(port_channel), \"\", \"Po\".replace(port_channel, \"^port-channel\", \"\")) | fillnull value=\"\" port_channel "
                 "| fields interface state speed neighbour macs mac_list poe_w poe_state pd_class in_errs out_errs model port_channel media"),
    "ds_nodata": ("ds_status", f"| stats count | where count=0 "
                  f"| eval Note=\"No telemetry for {N}. Switch Details covers switches that stream interface data.\" | fields Note"),
    "ds_ifaces_table": ("ds_status", f"{slots} "
                        f"| eval Status=case(admin_up==0, \"admin down\", oper_up==1, \"up\", true(), \"down\") "
                        f"| eval Speed=case(speed >= 1000000000, round(speed / 1000000000, 1).\" Gb/s\", speed > 0, round(speed / 1000000, 0).\" Mb/s\") "
                        # Duplex (full, half), auto-negotiation (yes, no) and MTU from mdt_if_status; blank when the source has none.
                        f"| eval Duplex=coalesce(duplex, \"\"), \"Auto-neg\"=coalesce(autoneg, \"\"), MTU=if(isnull(mtu), \"\", tostring(mtu)) "
                        f"| eval \"Last change\"=strftime(last_change, \"%Y-%m-%d %H:%M\") "
                        # "2d 15h 25m": zero parts left out, minutes shown when nothing else is
                        f"| eval d=floor(now() - last_change), dd=floor(d / 86400), dh=floor(d % 86400 / 3600), dm=floor(d % 3600 / 60) "
                        f"| eval \"Down for\"=if(oper_up==0 AND isnotnull(last_change), trim(if(dd > 0, dd.\"d \", \"\").if(dh > 0, dh.\"h \", \"\").if(dm > 0 OR d < 3600, dm.\"m\", \"\")), null()) "
                        # Uplinks learn hundreds of MACs; list up to 5, count beyond that.
                        f"| eval MACs=case(macs > 5, macs.\" MACs\", macs > 0, mac_list) | fillnull value=\"\" \"Down for\" \"CDP neighbour\" MACs "
                        f"| rename interface as Interface, neighbour as \"CDP neighbour\" "
                        # Member ports show their port-channel (Po103); other ports leave it empty.
                        f"| eval \"Port-channel\"=if(isnull(port_channel), \"\", \"Po\".replace(port_channel, \"^port-channel\", \"\")) "
                        f"| table Interface \"Port-channel\" Status Speed Duplex \"Auto-neg\" MTU \"Last change\" \"Down for\" \"CDP neighbour\" MACs"),
    # Port-channels: one row each, with the member ports (state), the VLANs of the port-channel and the CDP neighbours of
    # its members (neighbour (remote port)). Rows come from the status search: the port-channel's own row, and member rows
    # (their port_channel). _port is the port-channel's name as the device names it, the Interface Details token.
    "ds_pc": ("ds_status", "| eval st=case(admin_up==0, \"admin down\", oper_up==1, \"up\", true(), \"down\") "
              "| eval is_po=if(match(interface, \"(?i)^(po[0-9]|port-channel[0-9])\"), 1, 0), pc=if(is_po=1, inorm, port_channel) "
              "| where isnotnull(pc) "
              f"| join type=left node interface [`mdt_cdp({N}, $site$)` | eval cn=neighbour.if(coalesce(remote_interface, \"\")=\"\", \"\", \" (\".remote_interface.\")\") "
              "| stats values(cn) as cn by node interface] "
              f"| join type=left node pc [`mdt_lag_vlans({N})` | rename po as pc | fields node pc vlans] "
              # NX-OS port-channels have no speed in mdt_if_status: the bundle speed the device reports.
              f"| join type=left node pc [`mdt_lag_speed({N})` | rename po as pc, speed as lag_speed | fields node pc lag_speed] "
              "| eval speed=coalesce(speed, lag_speed) "
              "| eval mtxt=if(is_po=0, interface.\" (\".st.\")\", null()) "
              "| stats values(eval(if(is_po=1, interface, null()))) as po_raw values(eval(if(is_po=1, st, null()))) as pst "
              "max(eval(if(is_po=1, speed, null()))) as speed values(eval(if(is_po=1, vlans, null()))) as vlans "
              "values(mtxt) as members values(cn) as cdp by node pc "
              "| where isnotnull(po_raw) "
              "| eval \"Port-channel\"=\"Po\".replace(pc, \"^port-channel\", \"\"), Status=mvindex(pst, 0), "
              "Speed=case(speed >= 1000000000, round(speed / 1000000000, 1).\" Gb/s\", speed > 0, round(speed / 1000000, 0).\" Mb/s\"), "
              "Members=mvjoin(members, \", \"), VLANs=mvindex(vlans, 0), \"CDP neighbours\"=mvjoin(cdp, \", \"), _port=mvindex(po_raw, 0) "
              "| fillnull value=\"\" VLANs \"CDP neighbours\" Members "
              "| eval n=tonumber(replace(pc, \"^port-channel\", \"\")) | sort 0 n | table \"Port-channel\" Status Speed Members VLANs \"CDP neighbours\" _port"),
    # Worst status per port (alarm, then warn, ok, –), Rx, Tx and temperature from the module values. Copper and no-DOM ports left out.
    "ds_optics": ("ds_xcvr", "| where dom == 1 | eval rk=case(status == \"alarm\", 0, status == \"warn\", 1, status == \"ok\", 2, true(), 3) "
                  "| eval Rx=if(sensor == \"Rx Power\" AND shown == 1, value, null()), Tx=if(sensor == \"Tx Power\" AND shown == 1, value, null()), "
                  "Temp=if(sensor == \"Temperature\" AND shown == 1, value, null()) "
                  "| stats min(rk) as rk max(Rx) as Rx max(Tx) as Tx max(Temp) as Temp first(part) as Part by node interface "
                  "| eval Rx=round(Rx, 2), Tx=round(Tx, 2), Temp=round(Temp, 2) | fillnull value=\"–\" Rx Tx Temp | fillnull value=\"\" Part "
                  "| eval \"Worst status\"=case(rk == 0, \"alarm\", rk == 1, \"warn\", rk == 2, \"ok\", true(), \"–\") "
                  "| rename interface as Port, Rx as \"Rx (dBm)\", Tx as \"Tx (dBm)\", Temp as \"Temp (C)\" "
                  "| sort 0 rk Port | table Port Part \"Rx (dBm)\" \"Tx (dBm)\" \"Temp (C)\" \"Worst status\""),
    "ds_throughput": ("ds_rates", "| bin _time span=5m | where _time + 300 <= now() | stats avg(in_bps) as in avg(out_bps) as out by _time interface "
                      "| stats sum(in) as in sum(out) as out by _time "
                      "| eval \"In (Mb/s)\"=round(in / 1000000, 2), \"Out (Mb/s)\"=round(out / 1000000, 2) | fields - in out"),
    "ds_errors": ("ds_rates", "| bin _time span=5m | where _time + 300 <= now() | timechart span=5m sum(in_errs) as \"In errors\" sum(out_errs) as \"Out errors\""),
    "ds_top_util": ("ds_rates", "| stats max(util) as \"Peak utilization %\" by interface | sort - \"Peak utilization %\" | head 5"),
    "ds_top_errors": ("ds_rates", "| stats sum(in_errs) as \"In errors\" sum(out_errs) as \"Out errors\" by interface "
                      "| eval total='In errors' + 'Out errors' | where total > 0 | sort - total | head 5 | fields - total"),
}

import re
GEN = "mdt_nodes|mdt_if_status|mdt_if_counters|mdt_cpu|mdt_mem|mdt_poe_port|mdt_poe|mdt_cdp|mdt_model|mdt_mac|mdt_lag_members|mdt_lag_vlans|mdt_lag_speed|mdt_xcvr"
# Generating macros start with mstats, so they need a leading pipe, at query start and inside subsearches.
bases = {k: re.sub(r"(^|\[)`(" + GEN + ")", r"\1| `\2", q) for k, q in bases.items()}
dataSources = {k: {"type": "ds.search", "name": k[3:], "options": {"query": q}} for k, q in bases.items()}
dataSources.update({k: {"type": "ds.chain", "name": k[3:], "options": {"extend": b, "query": q}} for k, (b, q) in chains.items()})

# Percent tile like the WLC ones: latest value big, the range as a sparkline below. Green / yellow / red from 70 and
# 90 % unless a fixed colour is given.
def pct_tile(title, d, field, color=None):
    color_opt = color or "> majorValue | rangeValue(levels)"
    return {"type": "splunk.singlevalue", "title": title, "dataSources": {"primary": d},
            "options": {"sparklineValues": f"> primary | seriesByName(\"{field}\")", "majorValue": "> sparklineValues | lastPoint()",
                        "sparklineDisplay": "below", "trendDisplay": "off", "unit": "%", "unitPosition": "after",
                        "majorColor": color_opt, "sparklineStrokeColor": color_opt,
                        # Fixed font size: the automatic one fills the tile and leaves the sparkline a 1 px strip.
                        "majorFontSize": 44, "showSparklineAreaGraph": True, "showSparklineTooltip": True},
            "context": {"levels": [{"to": 70, "value": "#53a051"}, {"from": 70, "to": 90, "value": "#f8be34"}, {"from": 90, "value": "#dc4e41"}]}}

def chart(kind, title, d, **opts):
    return {"type": kind, "title": title, "dataSources": {"primary": d}, "options": opts, "showProgressBar": True}

# Clicking a port opens its Interface Details (same tab), with the device and time range.
def open_port(port):
    return [{"type": "drilldown.customUrl", "options": {"url": "/app/mdt_infra_monitoring/interface_details?form.tk_node=" + N
             + "&form.tk_interface=" + port + "&form.global_time.earliest=$global_time.earliest$&form.global_time.latest=$global_time.latest$&form.site=$site$",
             "newTab": False}}]
viz = {
    # Custom visualization (splunk/viz, built into the app): the type is <app id>.<visualization name>.
    # Clicking a port sends its interface as click.value, see visualization.js.
    "viz_ports": {"type": "mdt_infra_monitoring.port_faceplate",
                  "title": "Ports. Click a port to open its details.",
                  "dataSources": {"primary": "ds_ports"}, "options": {},
                  "eventHandlers": open_port("$click.value$")},
    "viz_nodata": {"type": "splunk.table", "dataSources": {"primary": "ds_nodata"}, "options": {},
                   "containerOptions": {"visibility": {"hideWhenNoData": True}}},
    "viz_cpu": pct_tile("CPU", "ds_cpu", "cpu"),
    "viz_mem": pct_tile("Memory", "ds_mem", "mem"),
    "viz_poe": {**pct_tile("PoE drawn (of PoE capacity)", "ds_poe_pct", "pct"), "containerOptions": {"visibility": {"hideWhenNoData": True}}},
    "viz_ports_up": pct_tile("Ports up", "ds_ports_up", "pct", "#708794"),
    "viz_throughput": chart("splunk.line", "Throughput, sum of all ports (5 min average)", "ds_throughput"),
    "viz_errors": chart("splunk.column", "Errors per 5 min (all ports)", "ds_errors", stackMode="stacked"),
    "viz_top_util": {**chart("splunk.bar", "Top 5 interfaces by peak utilization % (in or out); click to open", "ds_top_util", legendDisplay="off"),
                     "eventHandlers": open_port("$row.interface.value$")},
    "viz_top_errors": {**chart("splunk.bar", "Top 5 interfaces with errors; click to open", "ds_top_errors", stackMode="stacked", legendDisplay="bottom"),
                       "eventHandlers": open_port("$row.interface.value$")},
    "viz_ifaces": {**chart("splunk.table", "Interfaces; click a row to open", "ds_ifaces_table", count=100),
                   "eventHandlers": open_port("$row.Interface.value$")},
    "viz_pc": {**chart("splunk.table", "Port-channels; click a row to open", "ds_pc", count=50, showInternalFields=False),
               "containerOptions": {"visibility": {"hideWhenNoData": True}}, "eventHandlers": open_port("$row._port.value$")},
    "viz_mac": {**chart("splunk.table", "MAC addresses on port-channels and VLANs", "ds_mac", count=50),
                "containerOptions": {"visibility": {"hideWhenNoData": True}}},
    # Optics: one row per optic, alarm first. Click a port for its Interface Details (optics, history). Hidden without DOM.
    "viz_optics": {**chart("splunk.table", "Optics (DOM): worst status first. Click a port for its details. Ports without DOM are left out", "ds_optics", count=100,
                           columnFormat={"Worst status": {"rowBackgroundColors": "> primary | seriesByName(\"Worst status\") | matchValue(worstColors)"}}),
                   "context": {"worstColors": [{"match": "alarm", "value": "#dc4e41"}, {"match": "warn", "value": "#f8be34"}, {"match": "ok", "value": "#53a051"}, {"match": "–", "value": "#708794"}]},
                   "containerOptions": {"visibility": {"hideWhenNoData": True}}, "eventHandlers": open_port("$row.Port.value$")},
    "viz_logs": chart("splunk.table", "Syslog", "ds_logs", count=50),
}

inputs = {
    "input_site": {"type": "input.dropdown", "title": "Site", "dataSources": {"primary": "ds_sites"},
                   "options": {"token": "site", "defaultValue": "*", "items": ">frame(label, value) | objects()"},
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
    ("viz_ports", 0, 80, 1440, 200),
    ("viz_cpu", 0, 280, 360, 200), ("viz_mem", 360, 280, 360, 200), ("viz_poe", 720, 280, 360, 200),
    ("viz_ports_up", 1080, 280, 360, 200),
    ("viz_top_util", 0, 480, 720, 260), ("viz_top_errors", 720, 480, 720, 260),
    ("viz_throughput", 0, 740, 720, 320), ("viz_errors", 720, 740, 720, 320),
    ("viz_ifaces", 0, 1060, 940, 480), ("viz_mac", 940, 1060, 500, 480),
    # Full width, hidden on switches without port-channels; the grid keeps its space.
    ("viz_pc", 0, 1540, 1440, 300),
    # Hidden without optics (copper only, or no DOM); the grid keeps the space.
    ("viz_optics", 0, 1840, 1440, 400),
    ("viz_logs", 0, 2240, 1440, 420),
]
layout = {
    "type": "grid",
    "globalInputs": ["input_time", "input_site", "input_node"],
    "layoutDefinitions": {"layout_1": {"type": "grid", "options": {"width": 1440, "height": 2660},
        "structure": [{"item": i, "type": "block", "position": {"x": x, "y": y, "w": w, "h": h}} for i, x, y, w, h in rows]}},
    "tabs": {"items": [{"label": "Switch", "layoutId": "layout_1"}]},
}

definition = {
    "title": "Switch Details",
    "description": "One switch: ports, CPU, memory, PoE, traffic, errors, CDP neighbours, MAC table and syslog. Covers gnmic (IOS-XE, NX-OS) and OTel dial-out (IOS-XE) telemetry.",
    "inputs": inputs,
    "defaults": {"dataSources": {"ds.search": {"options": {"queryParameters": {
        "earliest": "$global_time.earliest$", "latest": "$global_time.latest$"}, "refresh": "90s", "refreshType": "delay"}}}},
    "visualizations": viz,
    "dataSources": dataSources,
    "layout": layout,
    "applicationProperties": {},
}

xml = ('<dashboard version="2" theme="dark">\n    <label>Switch Details</label>\n'
       '    <description>One switch: ports, CPU, memory, PoE, traffic, errors, CDP, MAC and syslog</description>\n'
       '    <definition><![CDATA[\n' + json.dumps(definition, indent=1) + '\n    ]]></definition>\n</dashboard>\n')
open(sys.argv[1] if len(sys.argv) > 1 else OUT, "w").write(xml)
