// The status page (public): the topology, the target and host tables, the OTel panel and the metrics explorer, polled
// from /api/status every 10 s while a status tab is shown. The page shell (menu, login, routes) is in manager.js.
(() => {
		const state = {
			lastData: null,
			lastSuccessTime: null,
			topology: null,
		};

		const statusSeverity = {
			"OK": 0,
			"WAITING": 1,
			"STALE": 2,
			"NO_DATA": 3,
			"ERROR": 4,
		};

		function formatRelativeTime(date) {
			if (!date) return "never";
			const now = new Date();
			const seconds = Math.floor((now - date) / 1000);

			if (seconds < 60) return `${seconds}s ago`;
			if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
			if (seconds < 86400) return `${Math.floor(seconds / 3600)}h ago`;
			return `${Math.floor(seconds / 86400)}d ago`;
		}

		function statusClass(status) {
			return status.toLowerCase().replace(/_/g, "-");
		}

		function renderUpdatedTime() {
			const el = document.getElementById("updated");
			if (state.lastSuccessTime) {
				el.textContent = `Updated ${formatRelativeTime(state.lastSuccessTime)}`;
			}
		}

		// renderKpis fills the KPI row: targets by status, the degraded ones (WAITING, STALE, NO_DATA) and the components.
		function renderKpis(data) {
			const targets = data.targets || [];
			const components = data.components || [];
			const counts = {
				OK: 0,
				WAITING: 0,
				STALE: 0,
				NO_DATA: 0,
				ERROR: 0,
			};

			for (const target of targets) {
				counts[target.status]++;
			}

			const degraded = counts.WAITING + counts.STALE + counts.NO_DATA;
			const healthy = components.filter((c) => c.ok).length;
			const notOK = targets.length - counts.OK;

			setKpi("kpiTargets", targets.length, targets.length === 0 ? "none configured" : notOK > 0 ? `${notOK} not OK` : "all OK", notOK > 0 ? "warn" : "ok");
			setKpi("kpiOk", counts.OK, targets.length > 0 ? `${Math.round((100 * counts.OK) / targets.length)}% of targets` : "no targets", "ok");
			setKpi("kpiDegraded", degraded, degraded > 0 ? kpiParts([["STALE", counts.STALE], ["WAITING", counts.WAITING], ["NO_DATA", counts.NO_DATA]]) : "none", degraded > 0 ? "warn" : "ok");
			setKpi("kpiError", counts.ERROR, counts.ERROR > 0 ? `${counts.ERROR} ${counts.ERROR === 1 ? "error" : "errors"}` : "none", counts.ERROR > 0 ? "error" : "ok");
			setKpi("kpiComponents", `${healthy}/${components.length}`, components.length === 0 ? "none reported" : healthy === components.length ? "all healthy" : `${components.length - healthy} failing`, healthy === components.length ? "ok" : "error");
		}

		function kpiParts(pairs) {
			return pairs.filter(([, n]) => n > 0).map(([k, n]) => `${n} ${k}`).join(", ");
		}

		function setKpi(id, value, hint, tone) {
			document.getElementById(id).textContent = String(value);
			const el = document.getElementById(id + "Hint");
			el.textContent = hint;
			el.className = "kpi-hint " + tone;
		}

		function sortTargets(targets) {
			return targets.sort((a, b) => {
				const severityDiff = (statusSeverity[b.status] || 0) - (statusSeverity[a.status] || 0);
				if (severityDiff !== 0) return severityDiff;
				return a.name.localeCompare(b.name);
			});
		}

		const SVG_NS = "http://www.w3.org/2000/svg";

		function iconFor(kind) {
			const g = document.createElementNS(SVG_NS, "g");
			const iconSize = 16;
			const iconX = -iconSize / 2;
			const iconY = -iconSize / 2;

			if (kind === "target") {
				// Router: circle with arrows
				const circle = document.createElementNS(SVG_NS, "circle");
				circle.setAttribute("cx", "0");
				circle.setAttribute("cy", "0");
				circle.setAttribute("r", "5");
				circle.setAttribute("class", "node-icon");
				g.appendChild(circle);

				// Four arrows
				const arrows = [
					{ x1: 0, y1: -10, x2: 0, y2: -6 }, // top
					{ x1: 0, y1: 10, x2: 0, y2: 6 },   // bottom
					{ x1: -10, y1: 0, x2: -6, y2: 0 }, // left
					{ x1: 10, y1: 0, x2: 6, y2: 0 }    // right
				];
				for (const arr of arrows) {
					const line = document.createElementNS(SVG_NS, "line");
					line.setAttribute("x1", arr.x1);
					line.setAttribute("y1", arr.y1);
					line.setAttribute("x2", arr.x2);
					line.setAttribute("y2", arr.y2);
					line.setAttribute("class", "node-icon");
					g.appendChild(line);
				}
			} else if (kind === "collector") {
				// Server: rounded rectangle with lines
				const rect = document.createElementNS(SVG_NS, "rect");
				rect.setAttribute("x", "-10");
				rect.setAttribute("y", "-8");
				rect.setAttribute("width", "20");
				rect.setAttribute("height", "16");
				rect.setAttribute("rx", "2");
				rect.setAttribute("class", "node-icon");
				g.appendChild(rect);

				// Two horizontal lines
				for (let y = -4; y <= 4; y += 8) {
					const line = document.createElementNS(SVG_NS, "line");
					line.setAttribute("x1", "-8");
					line.setAttribute("y1", y);
					line.setAttribute("x2", "8");
					line.setAttribute("y2", y);
					line.setAttribute("class", "node-icon");
					g.appendChild(line);
				}
			} else if (kind === "nats") {
				// Message bus: three horizontal bars
				for (let i = 0; i < 3; i++) {
					const y = (i - 1) * 6;
					const line = document.createElementNS(SVG_NS, "line");
					line.setAttribute("x1", "-10");
					line.setAttribute("y1", y);
					line.setAttribute("x2", "10");
					line.setAttribute("y2", y);
					line.setAttribute("stroke-width", 2 - i * 0.5);
					line.setAttribute("class", "node-icon");
					g.appendChild(line);
				}
			} else if (kind === "output") {
				// Database: cylinder
				const top = document.createElementNS(SVG_NS, "ellipse");
				top.setAttribute("cx", "0");
				top.setAttribute("cy", "-6");
				top.setAttribute("rx", "8");
				top.setAttribute("ry", "4");
				top.setAttribute("class", "node-icon");
				g.appendChild(top);

				const left = document.createElementNS(SVG_NS, "line");
				left.setAttribute("x1", "-8");
				left.setAttribute("y1", "-6");
				left.setAttribute("x2", "-8");
				left.setAttribute("y2", "6");
				left.setAttribute("class", "node-icon");
				g.appendChild(left);

				const right = document.createElementNS(SVG_NS, "line");
				right.setAttribute("x1", "8");
				right.setAttribute("y1", "-6");
				right.setAttribute("x2", "8");
				right.setAttribute("y2", "6");
				right.setAttribute("class", "node-icon");
				g.appendChild(right);

				const bottom = document.createElementNS(SVG_NS, "ellipse");
				bottom.setAttribute("cx", "0");
				bottom.setAttribute("cy", "6");
				bottom.setAttribute("rx", "8");
				bottom.setAttribute("ry", "4");
				bottom.setAttribute("class", "node-icon");
				g.appendChild(bottom);
			} else if (kind === "consul") {
				// Hexagon
				const hexPoints = [
					{ x: -8, y: 0 },
					{ x: -4, y: -7 },
					{ x: 4, y: -7 },
					{ x: 8, y: 0 },
					{ x: 4, y: 7 },
					{ x: -4, y: 7 }
				];
				const path = document.createElementNS(SVG_NS, "path");
				const pathStr = hexPoints.map((p, i) => (i === 0 ? "M" : "L") + p.x + "," + p.y).join(" ") + " Z";
				path.setAttribute("d", pathStr);
				path.setAttribute("class", "node-icon");
				g.appendChild(path);
			} else if (kind === "prometheus") {
				// Circle with triangle/flame on top
				const circle = document.createElementNS(SVG_NS, "circle");
				circle.setAttribute("cx", "0");
				circle.setAttribute("cy", "0");
				circle.setAttribute("r", "7");
				circle.setAttribute("class", "node-icon");
				g.appendChild(circle);

				const triangle = document.createElementNS(SVG_NS, "path");
				triangle.setAttribute("d", "M 0,-10 L -3,-5 L 3,-5 Z");
				triangle.setAttribute("class", "node-icon");
				g.appendChild(triangle);
			}

			return g;
		}

		function renderTopology(model) {
			const svg = document.getElementById("topologySvg");
			const legend = document.getElementById("topologyLegend");

			if (!svg || !model || !model.nodes || !model.edges) {
				return;
			}

			state.topology = model;

			const FLOW_DOTS = 5;
			const FLOW_DUR = 4.8;
			const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;

			// Clear SVG
			while (svg.firstChild) {
				svg.removeChild(svg.firstChild);
			}

			// Clear legend
			legend.innerHTML = "";

			// Set viewBox
			svg.setAttribute("viewBox", "0 0 " + model.width + " " + model.height);

			// Create defs for markers
			const defs = document.createElementNS(SVG_NS, "defs");

			// Create markers for each edge type (smaller arrowheads)
			const markerTypes = [
				{ id: "arrowhead-normal", color: "var(--line)" },
				{ id: "arrowhead-error", color: "var(--error)" },
				{ id: "arrowhead-stale", color: "var(--warn)" }
			];

			for (const markerType of markerTypes) {
				const marker = document.createElementNS(SVG_NS, "marker");
				marker.setAttribute("id", markerType.id);
				marker.setAttribute("markerWidth", "8");
				marker.setAttribute("markerHeight", "8");
				marker.setAttribute("refX", "6");
				marker.setAttribute("refY", "2");
				marker.setAttribute("orient", "auto");
				const poly = document.createElementNS(SVG_NS, "polygon");
				poly.setAttribute("points", "0 0, 6 2, 0 4");
				poly.setAttribute("fill", markerType.color);
				marker.appendChild(poly);
				defs.appendChild(marker);
			}

			svg.appendChild(defs);

			// Draw a tier lane behind each column, with its heading as a pill at the top
			const LANE_HALF = 76;
			const R = model.radius;
			for (const col of model.columns) {
				const lane = document.createElementNS(SVG_NS, "rect");
				lane.setAttribute("x", col.x - LANE_HALF);
				lane.setAttribute("y", "8");
				lane.setAttribute("width", LANE_HALF * 2);
				lane.setAttribute("height", model.height - 16);
				lane.setAttribute("rx", "12");
				lane.setAttribute("class", "tier-lane");
				svg.appendChild(lane);

				const pill = document.createElementNS(SVG_NS, "rect");
				pill.setAttribute("x", col.x - 50);
				pill.setAttribute("y", "10");
				pill.setAttribute("width", "100");
				pill.setAttribute("height", "22");
				pill.setAttribute("rx", "11");
				pill.setAttribute("class", "tier-pill");
				svg.appendChild(pill);

				const text = document.createElementNS(SVG_NS, "text");
				text.setAttribute("x", col.x);
				text.setAttribute("y", "21");
				text.setAttribute("text-anchor", "middle");
				text.setAttribute("dominant-baseline", "middle");
				text.setAttribute("fill", "var(--muted)");
				text.setAttribute("class", "tier-label");
				text.textContent = col.label;
				svg.appendChild(text);
			}

			// Draw edges first with smooth curves
			for (const edge of model.edges) {
				const fromNode = model.nodes.find(n => n.id === edge.from);
				const toNode = model.nodes.find(n => n.id === edge.to);

				if (!fromNode || !toNode) continue;

				const x1 = fromNode.x + R;
				const x2 = toNode.x - R;
				const y1 = fromNode.y;
				const y2 = toNode.y;
				const midX = (x1 + x2) / 2;

				const path = document.createElementNS(SVG_NS, "path");
				// Use cubic Bezier curve with horizontal tangents at both ends (S-curve)
				const pathStr = "M " + x1 + "," + y1 + " C " + midX + "," + y1 + " " + midX + "," + y2 + " " + x2 + "," + y2;
				path.setAttribute("d", pathStr);
				path.setAttribute("class", "edge edge-" + edge.style + (edge.flow ? " edge-flow" : ""));

				// Add arrowhead for non-locker edges
				if (edge.style !== "locker") {
					let markerId = "arrowhead-normal";
					if (edge.style === "error") {
						markerId = "arrowhead-error";
					} else if (edge.style === "stale") {
						markerId = "arrowhead-stale";
					}
					path.setAttribute("marker-end", "url(#" + markerId + ")");
				}

				svg.appendChild(path);

				if (edge.flow && !reduceMotion) {
					// begin is relative to the persistent <svg> timeline, so phase survives the
					// full rebuild on each poll: dot k is always at (t - k*dur/DOTS) mod dur.
					for (let k = 0; k < FLOW_DOTS; k++) {
						const dot = document.createElementNS(SVG_NS, "circle");
						dot.setAttribute("class", "flow-dot");
						dot.setAttribute("r", "2.5");
						const motion = document.createElementNS(SVG_NS, "animateMotion");
						motion.setAttribute("dur", FLOW_DUR + "s");
						motion.setAttribute("repeatCount", "indefinite");
						motion.setAttribute("begin", (k * FLOW_DUR / FLOW_DOTS - FLOW_DUR).toFixed(2) + "s");
						motion.setAttribute("path", pathStr);
						dot.appendChild(motion);
						svg.appendChild(dot);
					}
				}
			}

			// Draw nodes
			for (const node of model.nodes) {
				try {
					const nodeStatusClass = statusClass(node.status);
					const g = document.createElementNS(SVG_NS, "g");
					g.setAttribute("class", "node node-" + node.kind + " st-" + nodeStatusClass);
					g.setAttribute("data-id", node.id);
					g.setAttribute("transform", "translate(" + node.x + "," + node.y + ")");

					// Circle
					const circle = document.createElementNS(SVG_NS, "circle");
					circle.setAttribute("cx", "0");
					circle.setAttribute("cy", "0");
					circle.setAttribute("r", String(model.radius));
					g.appendChild(circle);

					// Partial (some subscriptions still waiting): left half of the ring gray
					if (node.partial) {
						const r = model.radius;
						const arc = document.createElementNS(SVG_NS, "path");
						arc.setAttribute("d", "M 0," + (-r) + " A " + r + "," + r + " 0 0 0 0," + r);
						arc.setAttribute("class", "partial-arc");
						g.appendChild(arc);
					}

					// Icon (scaled to fit the node circle)
					const icon = iconFor(node.kind);
					icon.setAttribute("transform", "scale(0.8)");
					g.appendChild(icon);

					// Label text
					let label = node.label || "";
					if (node.kind === "target" && label.length > 18) {
						label = label.substring(0, 17) + "…";
					}

					const text = document.createElementNS(SVG_NS, "text");
					text.setAttribute("x", "0");
					text.setAttribute("y", "30");
					text.setAttribute("class", "label");
					text.textContent = label;
					g.appendChild(text);

					// "not monitored" text if needed
					if (node.notMonitored) {
						const subtext = document.createElementNS(SVG_NS, "text");
						subtext.setAttribute("x", "0");
						subtext.setAttribute("y", "46");
						subtext.setAttribute("class", "sublabel");
						subtext.textContent = "not monitored";
						g.appendChild(subtext);
					}

					svg.appendChild(g);
				} catch (e) {
					console.error("Failed to render node " + (node.id || "unknown") + ":", e);
				}
			}

			// Build legend
			const statuses = ["OK", "WAITING", "STALE", "NO_DATA", "ERROR"];
			for (const status of statuses) {
				const item = document.createElement("div");
				item.className = "legend-item";

				const dot = document.createElement("div");
				dot.className = "legend-dot " + statusClass(status);
				item.appendChild(dot);

				const label = document.createElement("span");
				label.textContent = status.replace(/_/g, " ");
				label.style.color = "var(--text)";
				item.appendChild(label);

				legend.appendChild(item);
			}

			// Add "Unknown / Not Monitored" to legend
			const unknownItem = document.createElement("div");
			unknownItem.className = "legend-item";
			const unknownDot = document.createElement("div");
			unknownDot.className = "legend-dot dashed";
			unknownItem.appendChild(unknownDot);
			const unknownLabel = document.createElement("span");
			unknownLabel.textContent = "Unknown / Not Monitored";
			unknownLabel.style.color = "var(--text)";
			unknownItem.appendChild(unknownLabel);
			legend.appendChild(unknownItem);
		}

		// targetBadge is the status of a target, with its waiting and empty subscription counts.
		function targetBadge(t) {
			return h("span", { class: `badge ${statusClass(t.status)}`, text: t.status + (t.waiting > 0 ? ` (${t.waiting} waiting)` : "") + (t.empty > 0 ? ` (${t.empty} empty)` : "") });
		}

		// fillRows replaces the rows of a table. The poll redraws them: the focus stays on the row it was on.
		function fillRows(tbody, rows) {
			const focused = tbody.contains(document.activeElement) ? document.activeElement.dataset.key : undefined;
			tbody.replaceChildren(...rows);
			if (focused !== undefined) [...tbody.rows].find((r) => r.dataset.key === focused)?.focus();
		}

		function renderTargets(targets) {
			const rows = sortTargets([...targets]).map((t) => listRow("overview", t.name, [t.name, t.address, t.owner, targetBadge(t), t.reason || ""]));
			fillRows(document.getElementById("targets"), rows.length ? rows : [emptyRow(6, "No targets")]);
		}

		// metricSpan is a CPU, memory, disk or network value coloured by its level; the name follows a known value.
		function metricSpan(m, name = "") {
			const known = m.level !== "UNKNOWN";
			return h("span", { class: `metric-cell level-${m.level.toLowerCase()}`, text: known ? m.value.toFixed(1) + "%" + (name ? " " + name : "") : "n/a" });
		}

		function levelBadge(level, title = "") {
			return h("span", { class: `badge level-${level.toLowerCase()}`, text: level, title });
		}

		function formatBytesUI(bytes) {
			const units = ["B", "KiB", "MiB", "GiB", "TiB"];
			let i = 0;
			while (bytes >= 1024 && i < units.length - 1) {
				bytes /= 1024;
				i++;
			}
			return bytes.toFixed(1) + " " + units[i];
		}

		function renderContainers(hosts) {
			const panel = document.getElementById("containersPanel");
			const tbody = document.getElementById("containersTableBody");
			tbody.innerHTML = "";
			let n = 0;
			for (const host of hosts || []) {
				for (const c of host.containers || []) {
					n++;
					const row = document.createElement("tr");
					const cells = [
						host.name,
						c.name,
						c.cpuKnown ? c.cpu.toFixed(1) + "%" : "n/a",
						formatBytesUI(c.memUsed) + (c.memLimitSet ? " (" + c.memPct.toFixed(1) + "%)" : ""),
					].map((text) => {
						const td = document.createElement("td");
						td.textContent = text;
						return td;
					});
					row.append(...cells);
					tbody.appendChild(row);
				}
			}
			panel.hidden = n === 0;
			document.getElementById("containersSummary").textContent = `${n} containers`;
		}

		function formatUptimeUI(seconds) {
			const s = Math.floor(seconds);
			const d = Math.floor(s / 86400);
			const h = Math.floor((s % 86400) / 3600);
			const m = Math.floor((s % 3600) / 60);
			if (d > 0) return `${d}d ${h}h`;
			if (h > 0) return `${h}h ${m}m`;
			return `${m}m`;
		}

		function renderOtel(otel) {
			const panel = document.getElementById("otelPanel");
			const exBody = document.getElementById("otelExportersBody");
			const rcvBody = document.getElementById("otelReceiversBody");
			exBody.innerHTML = "";
			rcvBody.innerHTML = "";

			if (!otel) {
				panel.hidden = true;
				return;
			}
			panel.hidden = false;

			const addRow = (tbody, texts) => {
				const row = document.createElement("tr");
				row.append(...texts.map((text) => {
					const td = document.createElement("td");
					td.textContent = text;
					return td;
				}));
				tbody.appendChild(row);
			};
			const perSec = (value, known) => (known ? value.toFixed(1) : "n/a");

			document.getElementById("otelSummary").textContent =
				`collector: ${formatBytesUI(otel.rss)} RSS, CPU ${otel.cpuKnown ? otel.cpuPct.toFixed(1) + "%" : "n/a"}, up ${formatUptimeUI(otel.uptime)}`;

			for (const e of otel.exporters || []) {
				const pct = e.queueCap > 0 ? Math.round((100 * e.queueSize) / e.queueCap) : 0;
				addRow(exBody, [
					e.name,
					perSec(e.sentPerSec, e.ratesKnown),
					perSec(e.failedPerSec, e.ratesKnown),
					`${e.queueSize} / ${e.queueCap} (${pct}%)`,
				]);
			}

			for (const r of otel.receivers || []) {
				addRow(rcvBody, [
					r.name,
					perSec(r.acceptedPerSec, r.ratesKnown),
					perSec(r.refusedPerSec, r.ratesKnown),
					perSec(r.failedPerSec, r.ratesKnown),
				]);
			}
		}

		function renderHosts(hosts) {
			const panel = document.getElementById("hostsPanel");
			const summary = document.getElementById("hostsSummary");
			const tbody = document.getElementById("hostsTableBody");

			renderContainers(hosts);

			if (!hosts || hosts.length === 0) {
				panel.hidden = true;
				return;
			}

			panel.hidden = false;

			// Count levels
			const levelCounts = {
				OK: 0,
				WARN: 0,
				CRIT: 0,
				UNKNOWN: 0,
			};

			for (const host of hosts) {
				levelCounts[host.level]++;
			}

			// Build summary line
			let summaryText = `${hosts.length} hosts`;
			const parts = [];
			if (levelCounts.CRIT > 0) parts.push(`${levelCounts.CRIT} CRIT`);
			if (levelCounts.WARN > 0) parts.push(`${levelCounts.WARN} WARN`);
			if (levelCounts.UNKNOWN > 0) parts.push(`${levelCounts.UNKNOWN} UNKNOWN`);
			if (levelCounts.OK > 0) parts.push(`${levelCounts.OK} OK`);

			if (parts.length > 0) {
				summaryText += ": " + parts.join(", ");
			}

			summary.textContent = summaryText;

			fillRows(tbody, hosts.map((host) => listRow("system", host.name, [
				host.name,
				levelBadge(host.level, new Date(host.updated).toISOString()),
				metricSpan(host.cpu),
				metricSpan(host.memory),
				metricSpan(host.disk, host.disk.name),
				metricSpan(host.network, host.network.name),
				host.reason || "",
			])));
		}

		// The read-only drawers of the status pages: a target (overview) and a host (system). They are read by everyone and
		// hold no form; manager.js re-renders the open one on each poll. opts.edit: the target is a known target, so the
		// drawer links to its settings.
		function statusDrawer(tab, item, opts = {}) {
			if (!state.lastData) return null;
			if (tab === "overview") {
				const t = (state.lastData.targets || []).find((x) => x.name === item);
				return t ? targetDrawer(t, opts) : null;
			}
			if (tab !== "system") return null;
			const host = (state.lastData.hosts || []).find((x) => x.name === item);
			return host ? hostDrawer(host) : null;
		}

		function targetDrawer(t, opts) {
			const subs = (t.subs || []).map((sub) => {
				const seen = sub.last_seen ? new Date(sub.last_seen) : null;
				return h("tr", {},
					h("td", { text: sub.name }),
					h("td", { text: sub.interval }),
					h("td", { text: formatRelativeTime(seen), title: seen ? seen.toISOString() : "" }),
					h("td", { text: sub.count }),
					h("td", {}, h("span", { class: `badge ${statusClass(sub.status)}`, text: sub.status })),
					h("td", { text: sub.reason || "" }));
			});
			return {
				title: `Target ${t.name}`,
				readonly: true,
				value: {},
				render: () => [
					h("dl", { class: "detail" },
						h("dt", { text: "Status" }), h("dd", {}, targetBadge(t)),
						h("dt", { text: "Reason" }), h("dd", { text: t.reason || "–" }),
						h("dt", { text: "Address" }), h("dd", { text: t.address || "–" }),
						h("dt", { text: "Owner" }), h("dd", { text: t.owner || "–" })),
					h("h3", { text: "Subscriptions" }),
					h("div", { class: "table-wrapper" }, h("table", {},
						h("thead", {}, h("tr", {}, ...["Subscription", "Interval", "Last seen", "Events", "Status", "Reason"].map((x) => h("th", { text: x })))),
						h("tbody", {}, ...(subs.length ? subs : [emptyRow(6, "No subscriptions")])))),
					opts.edit ? h("p", {}, h("a", { href: "#targets/" + encodeURIComponent(t.name), text: "Edit target" })) : null,
				],
			};
		}

		function hostDrawer(host) {
			// table lists the disks or the network interfaces of a host: the name, its level and value, and the detail.
			const table = (title, first, list) => [
				h("h3", { text: title }),
				h("div", { class: "table-wrapper" }, h("table", {},
					h("thead", {}, h("tr", {}, ...[first, "Level", "Used", "Detail"].map((x) => h("th", { text: x })))),
					h("tbody", {}, ...((list || []).length
						? list.map((m) => h("tr", {}, h("td", { text: m.name }), h("td", {}, levelBadge(m.level)), h("td", {}, metricSpan(m)), h("td", { text: m.detail || "" })))
						: [emptyRow(4, "None reported")])))),
			];
			return {
				title: `Host ${host.name}`,
				readonly: true,
				value: {},
				render: () => [
					h("dl", { class: "detail" },
						h("dt", { text: "Level" }), h("dd", {}, levelBadge(host.level)),
						h("dt", { text: "Reason" }), h("dd", { text: host.reason || "–" }),
						h("dt", { text: "Updated" }), h("dd", { text: formatRelativeTime(new Date(host.updated)) }),
						h("dt", { text: "CPU" }), h("dd", {}, metricSpan(host.cpu)),
						h("dt", { text: "Memory" }), h("dd", {}, metricSpan(host.memory))),
					...table("Disks", "Disk", host.disks),
					...table("Network interfaces", "Interface", host.nics),
				],
			};
		}

		async function fetchStatus() {
			const errorBanner = document.getElementById("errorBanner");
			try {
				const response = await fetch("/api/status");
				if (!response.ok) {
					throw new Error(`HTTP ${response.status}`);
				}
				const data = await response.json();
				state.lastData = data;
				state.lastSuccessTime = new Date();
				errorBanner.hidden = true;
				errorBanner.textContent = "Cannot reach monitor API";
				document.dispatchEvent(new Event("statusupdate")); // manager.js keeps the open status drawer current

				// Render each section with its own error handling
				try {
					renderUpdatedTime();
				} catch (e) {
					console.error("Updated time failed to render:", e);
				}

				try {
					renderKpis(data);
				} catch (e) {
					console.error("KPIs failed to render:", e);
				}

				try {
					renderTargets(data.targets);
				} catch (e) {
					console.error("Targets failed to render:", e);
				}

				try {
					renderHosts(data.hosts);
				} catch (e) {
					console.error("Hosts failed to render:", e);
				}

				try {
					renderOtel(data.otel);
				} catch (e) {
					console.error("Collector failed to render:", e);
				}

				try {
					if (typeof buildTopology === "function") {
						renderTopology(buildTopology(data));
					}
				} catch (e) {
					console.error("Topology failed to render:", e);
					const topologyView = document.getElementById("topologyView");
					if (topologyView) {
						const errorDiv = document.createElement("div");
						errorDiv.style.color = "var(--error)";
						errorDiv.style.padding = "16px";
						errorDiv.textContent = "Topology failed to render: " + e.message;
						topologyView.innerHTML = "";
						topologyView.appendChild(errorDiv);
					}
				}
			} catch (error) {
				// Only show API banner for fetch/JSON errors
				errorBanner.hidden = false;
				errorBanner.textContent = "Cannot reach monitor API";
				console.error("API fetch failed:", error);
				if (state.lastData) {
					// Keep showing old data but with error banner
					try {
						renderUpdatedTime();
					} catch (e) {
						console.error("Updated time failed to render:", e);
					}
				}
			}
		}

		// Tooltip and click-through event delegation
		const topologySvg = document.getElementById("topologySvg");
		const topologyTooltip = document.getElementById("topologyTooltip");

		topologySvg.addEventListener("mouseover", (e) => {
			const nodeGroup = e.target.closest("g.node");
			if (!nodeGroup) return;

			const nodeId = nodeGroup.getAttribute("data-id");
			if (!nodeId || !state.topology) return;

			const node = state.topology.nodes.find(n => n.id === nodeId);
			if (!node) return;

			// Clear tooltip
			topologyTooltip.innerHTML = "";

			// Line 1: label (bold)
			const labelLine = document.createElement("div");
			labelLine.className = "tooltip-line";
			const labelBold = document.createElement("strong");
			labelBold.textContent = node.label;
			labelLine.appendChild(labelBold);
			topologyTooltip.appendChild(labelLine);

			// Line 2: Status
			const statusLine = document.createElement("div");
			statusLine.className = "tooltip-line";
			let statusText = node.notMonitored ? "Not monitored" : node.status;
			if (node.waiting > 0) statusText += " (" + node.waiting + " waiting)";
			else if (node.partial) statusText += " (targets partly waiting)";
			if (node.empty > 0) statusText += " (" + node.empty + " empty)";
			statusLine.textContent = "Status: " + statusText;
			topologyTooltip.appendChild(statusLine);

			// Line 3: reason (if not empty)
			if (node.reason) {
				const reasonLine = document.createElement("div");
				reasonLine.className = "tooltip-line";
				reasonLine.textContent = node.reason;
				topologyTooltip.appendChild(reasonLine);
			}

			// Target-specific lines
			if (node.kind === "target") {
				if (node.detail) {
					const addrLine = document.createElement("div");
					addrLine.className = "tooltip-line";
					addrLine.textContent = "Address: " + node.detail;
					topologyTooltip.appendChild(addrLine);
				}
				const lastSeenLine = document.createElement("div");
				lastSeenLine.className = "tooltip-line";
				if (node.lastSeen) {
					const relTime = formatRelativeTime(new Date(node.lastSeen));
					lastSeenLine.textContent = "Last data: " + relTime;
				} else {
					lastSeenLine.textContent = "Last data: never";
				}
				topologyTooltip.appendChild(lastSeenLine);
			} else {
				// Non-target: detail line (if not empty)
				if (node.detail) {
					const detailLine = document.createElement("div");
					detailLine.className = "tooltip-line";
					detailLine.textContent = node.detail;
					topologyTooltip.appendChild(detailLine);
				}
			}

			topologyTooltip.hidden = false;
		});

		topologySvg.addEventListener("mousemove", (e) => {
			if (topologyTooltip.hidden) return;

			// Position tooltip near pointer, offset 12px, clamped to window
			const offsetX = 12;
			const offsetY = 12;
			let x = e.clientX + offsetX;
			let y = e.clientY + offsetY;

			// Clamp to window bounds
			const rect = topologyTooltip.getBoundingClientRect();
			const tooltipWidth = rect.width || 200; // fallback width
			const tooltipHeight = rect.height || 100; // fallback height

			if (x + tooltipWidth > window.innerWidth) {
				x = window.innerWidth - tooltipWidth - 8;
			}
			if (x < 0) {
				x = 8;
			}
			if (y + tooltipHeight > window.innerHeight) {
				y = window.innerHeight - tooltipHeight - 8;
			}
			if (y < 0) {
				y = 8;
			}

			topologyTooltip.style.left = x + "px";
			topologyTooltip.style.top = y + "px";
		});

		topologySvg.addEventListener("mouseout", (e) => {
			const nodeGroup = e.target.closest("g.node");
			if (!nodeGroup) return;
			topologyTooltip.hidden = true;
		});

		topologySvg.addEventListener("click", (e) => {
			const nodeGroup = e.target.closest("g.node");
			if (!nodeGroup) return;

			const nodeId = nodeGroup.getAttribute("data-id");
			if (!nodeId || !state.topology) return;

			const node = state.topology.nodes.find(n => n.id === nodeId);
			if (!node || node.kind !== "target") return;

			window.openItem("overview", node.target);
		});
		let metricsSeq = 0;
		async function loadMetrics() {
			const seq = ++metricsSeq;
			const params = new URLSearchParams();
			for (const [k, id] of Object.entries(metricsInputs)) {
				params.set(k, document.getElementById(id).value.trim());
			}
			const summary = document.getElementById("metricsSummary");
			const tbody = document.getElementById("metricsBody");
			try {
				const resp = await fetch("/api/metrics?" + params);
				if (!resp.ok) throw new Error((await resp.text()).trim() || resp.statusText);
				const data = await resp.json();
				if (seq !== metricsSeq) return; // a newer query superseded this one
				tbody.innerHTML = "";
				for (const s of data.series) {
					const row = document.createElement("tr");
					const labels = Object.entries(s.labels).map(([k, v]) => k + '="' + v + '"').join(", ");
					for (const text of [s.name, labels, String(s.value)]) {
						const td = document.createElement("td");
						td.textContent = text;
						row.appendChild(td);
					}
					tbody.appendChild(row);
				}
				summary.textContent = `${data.shown} of ${data.total} series` +
					(data.shown < data.total ? " (filtered/capped)" : "");
			} catch (err) {
				if (seq !== metricsSeq) return;
				tbody.innerHTML = "";
				summary.textContent = "Cannot load metrics: " + err.message;
			}
		}

		let metricsTimer;
		function onFilterInput() {
			writeHash();
			clearTimeout(metricsTimer);
			metricsTimer = setTimeout(loadMetrics, 250);
		}

		const metricsInputs = { name: "fName", label: "fLabel", target: "fTarget" };

		// writeHash keeps the metrics filters in the hash: #metrics?name=..&label=..&target=..
		function writeHash() {
			const params = new URLSearchParams();
			for (const [k, id] of Object.entries(metricsInputs)) {
				const v = document.getElementById(id).value.trim();
				if (v) params.set(k, v);
			}
			const qs = params.toString();
			history.replaceState(null, "", "#metrics" + (qs ? "?" + qs : ""));
		}

		for (const id of Object.values(metricsInputs)) {
			document.getElementById(id).addEventListener("input", onFilterInput);
		}
		document.getElementById("fRefresh").addEventListener("click", loadMetrics);

		// The page shell calls show for a status tab and hide for a settings tab: the poll and the metrics fetch run
		// only while a status tab is shown.
		let pollTimer = null;
		window.statusView = {
			ready() {
				return state.lastData !== null;
			},
			drawer: statusDrawer,
			show(tab, params) {
				if (tab === "metrics") {
					for (const [k, id] of Object.entries(metricsInputs)) {
						if (params.has(k)) document.getElementById(id).value = params.get(k);
					}
					loadMetrics();
				}
				if (pollTimer === null) {
					fetchStatus();
					pollTimer = setInterval(fetchStatus, 10000);
				}
			},
			hide() {
				clearInterval(pollTimer);
				pollTimer = null;
			},
		};
	})();
