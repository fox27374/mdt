// The manager page (ADR 0001, phases 3b, 4a and 4b): forms on the draft, autosave, the pending changes, Deploy, history and
// the write-only values.
// The draft is edited as JSON (GET /api/v1/draft?format=json); the API takes it back as JSON too. Secret values go
// straight to their endpoints and are never kept in this page after the request.
"use strict";

const state = {
	catalog: { subscriptions: [], profiles: [] }, // profiles: the catalog platforms (name, port, credentials, subscriptions)
	draft: null,
	creds: [], // [{name, set}] from GET /api/v1/credentials
	tokenSet: false,
	netbox: { enabled: false, targets: [], skipped: 0, fetchedAt: "", error: "", warnings: [] }, // GET /api/v1/netbox
	netboxToken: false,
	history: [],
	changes: { diff: "", summary: [], total: 0 }, // GET /api/v1/diff?format=json: what Deploy would do
	draftError: "", // the server's error for the last draft save; "" when the draft is valid
	user: "",
	mustChange: false,
	wizardSkipped: false,
	wizardStep: 0,
	tab: "overview", // the route: a status or a settings tab
	manager: null, // true with manager mode, false without (no /api/v1/me), null until the first answer
	loginWanted: false, // Log in was pressed on a status tab
	selected: new Set(), // target names selected on the Targets page
	targetPlatform: "", // the filters of the Targets page
	targetSite: "",
	targetSource: "",
	targetSearch: "",
	probes: {}, // target name -> the last Test connection result {ok, text, title} (the Status column)
	diffOpen: true, // the Diff card: shown or collapsed
	lastDiff: "", // the diff the Diff card last showed: a new diff opens the card again
};

const $ = (id) => document.getElementById(id);

const KEEP = "__keep__"; // a bulk choice that leaves the value of each row as it is
const NONE = "__none__"; // the site choice that clears the site (the hostname is the site again)

const profileNameRe = /^[a-z0-9_-]+$/;
const siteNameRe = /^[a-z0-9][a-z0-9-]*$/;
const hostNameRe = /^[a-z0-9][a-z0-9._-]*$/;

// renameError says why newName cannot replace a name: empty, invalid (with the rule) or taken; "" if it can.
function renameError(field, newName, re, rule, taken) {
	if (!newName) return `${field}: name is required`;
	if (!re.test(newName)) return `${field}: "${newName}" is not a valid name: ${rule}`;
	if (taken) return `${field}: "${newName}" is already in use`;
	return "";
}

// revertOnError puts the old name back into the field when a rename fails, so the field shows what is saved.
const revertOnError = (input, name, fn) => async () => {
	try { await fn(); } catch (e) { input.value = name; throw e; }
};

// h builds an element: props are attributes, boolean properties (checked, disabled, hidden, selected) or text; children
// are nodes or strings.
function h(tag, props = {}, ...children) {
	const el = document.createElement(tag);
	for (const [k, v] of Object.entries(props)) {
		if (v === null || v === undefined || v === false) continue;
		if (k === "text") el.textContent = v;
		else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
		else if (typeof v === "boolean") el[k] = v;
		else if (k === "value") el.value = v;
		else el.setAttribute(k, v);
	}
	for (const c of children.flat()) {
		if (c === null || c === undefined) continue;
		el.append(c instanceof Node ? c : document.createTextNode(String(c)));
	}
	return el;
}

// select builds a drop-down from [value, text] pairs; onchange gets the chosen value.
function select(label, options, value, onchange) {
	return h("select", { "aria-label": label, onchange: (e) => onchange(e.target.value) },
		options.map(([v, t]) => h("option", { value: v, text: t, selected: v === value })));
}

class ApiError extends Error {
	constructor(status, errors) {
		super(errors[0]);
		this.status = status;
		this.errors = errors;
	}
}

// api calls the API: JSON in and out (a body is sent as JSON), text for the diff and the add-on, null for 204.
async function api(method, path, body) {
	const opts = { method, headers: {} };
	if (body !== undefined) {
		opts.headers["Content-Type"] = "application/json";
		opts.body = JSON.stringify(body);
	}
	const r = await fetch(path, opts);
	if (r.status === 204) return null;
	if (!r.ok) {
		let errors = ["HTTP " + r.status];
		try {
			const j = await r.json();
			if (j.errors) errors = j.errors;
		} catch (e) {
			// not a JSON answer: keep the status line
		}
		throw new ApiError(r.status, errors);
	}
	const isJSON = (r.headers.get("Content-Type") || "").includes("json");
	return isJSON ? r.json() : r.text();
}

// showErrors names the errors in the banner and next to the field each one is about (field = the part before the
// colon, without an index). Errors without a field stay in the banner.
function showErrors(errors) {
	const banner = $("banner");
	banner.replaceChildren(...errors.map((e) => h("div", { text: e })));
	banner.hidden = errors.length === 0;
	document.querySelectorAll(".field-error").forEach((n) => n.remove());
	for (const e of errors) {
		const field = e.split(":")[0].replace(/\[\d+\]$/, "");
		const holder = document.querySelector(`[data-field="${CSS.escape(field)}"]`);
		if (holder) holder.after(h("div", { class: "field-error", text: e }));
	}
}

function setStatus(text) {
	$("status").textContent = text;
}

// run wraps an action: a 401 or 403 (login or password change) shows the login again, other errors go to the banner.
function run(fn) {
	return async (...args) => {
		try {
			showErrors([]);
			await fn(...args);
		} catch (e) {
			if (e instanceof ApiError) {
				if (e.status === 401 || e.status === 403) await refreshMe();
				showErrors(e.errors);
			} else {
				showErrors([String(e.message || e)]);
			}
		}
	};
}

// --- page shell: menu, routes and login ----------------------------------------------------------------------------

const STATUS_TABS = ["overview", "system", "metrics"];
const SETTINGS_TABS = ["profiles", "credentials", "sites", "targets", "connections", "defaults", "deploy"];
const READONLY_TABS = ["overview", "system"]; // the status tabs with a read-only drawer for an item (a target, a host)

// PAGE_INFO: the page title and the one-line subtitle of each tab, in the header.
const PAGE_INFO = {
	overview: ["Overview", "Pipeline and target status"],
	system: ["System", "Hosts, containers and the OpenTelemetry collector"],
	metrics: ["Metrics", "Raw metrics of the collectors"],
	profiles: ["Subscription profiles", "What each platform subscribes to"],
	credentials: ["Credential sets", "Write-only secrets for the targets"],
	sites: ["Sites", "Telemetry sites of the targets"],
	targets: ["Targets", "Devices mdt subscribes to"],
	connections: ["External connections", "NetBox target source and Splunk output"],
	defaults: ["Platform defaults", "What a new target of each platform gets"],
	deploy: ["Deploy", "Pending changes, the history and rollback"],
};

// route shows the tab named in the hash (#metrics?filters for the metrics tab): its menu item, its panel, and the status
// or settings part of the page. A settings tab needs a login. Without manager mode there are no settings: the tab is overview.
function route() {
	if (edited) flushNow();
	const [path, qs] = location.hash.slice(1).split("?");
	let [name, item] = path.split("/"); // #sites/lab-test: the tab and the item its drawer shows
	if (name === "matrix") { // the Matrix page is part of the Targets page now
		name = "targets";
		item = undefined;
		history.replaceState(null, "", "#targets");
	}
	let anchor = ""; // the NetBox or Splunk part of the Connections page, which an old deep link scrolls to
	if (name === "netbox" || name === "otel") { // the NetBox and Splunk pages are one Connections page now
		anchor = name === "netbox" ? "connNetbox" : "connSplunk";
		name = "connections";
		item = undefined;
		history.replaceState(null, "", "#connections");
	}
	let tab = [...STATUS_TABS, ...SETTINGS_TABS].includes(name) ? name : "overview";
	if (SETTINGS_TABS.includes(tab) && state.manager !== true) tab = "overview";
	state.tab = tab;
	$("pageTitle").textContent = PAGE_INFO[tab][0];
	$("pageSubtitle").textContent = PAGE_INFO[tab][1];
	const settings = SETTINGS_TABS.includes(tab);
	const manager = state.manager === true;
	const loggedIn = state.user !== "";
	$("statusView").hidden = settings;
	$("settingsView").hidden = !(settings && loggedIn && !state.mustChange && state.draft !== null);
	for (const p of document.querySelectorAll("main [data-tab]")) p.hidden = p.dataset.tab !== tab;
	for (const a of document.querySelectorAll("nav a[data-tab]")) {
		if (a.dataset.tab === tab) a.setAttribute("aria-current", "page");
		else a.removeAttribute("aria-current");
	}
	if (settings) window.statusView.hide();
	else window.statusView.show(tab, new URLSearchParams(qs || ""));
	$("settingsMenu").hidden = !(manager && loggedIn);
	$("deployMenu").hidden = !(manager && loggedIn);
	renderChanges();
	syncDrawer(tab, item && decodeURIComponent(item), new URLSearchParams(qs || ""));
	$("loginBtn").hidden = !manager || loggedIn;
	$("loginForm").hidden = !(manager && !loggedIn && (state.loginWanted || settings));
	$("passwordForm").hidden = !(loggedIn && state.mustChange);
	$("whoami").hidden = !loggedIn;
	$("whoami").textContent = loggedIn ? state.user + " ·" : "";
	$("logoutBtn").hidden = !loggedIn;
	if (anchor) $(anchor).scrollIntoView();
}

// refreshMe reads the login state and returns true when the page can load its data. A 404 from /api/v1/me means the
// monitor runs without manager mode.
async function refreshMe() {
	const r = await fetch("/api/v1/me");
	state.manager = r.status !== 404;
	state.user = "";
	state.mustChange = false;
	if (r.ok) {
		const me = await r.json();
		state.user = me.user;
		state.mustChange = me.mustChange;
		state.loginWanted = false;
	}
	route();
	return state.user !== "" && !state.mustChange;
}

$("loginBtn").addEventListener("click", () => {
	state.loginWanted = true;
	route();
	$("loginForm").querySelector("input[name=password]").focus();
});

$("loginCancel").addEventListener("click", () => {
	state.loginWanted = false;
	if (SETTINGS_TABS.includes(state.tab)) history.replaceState(null, "", "#overview");
	route();
});

$("loginForm").addEventListener("submit", run(async (event) => {
	event.preventDefault();
	const form = event.target;
	const password = form.password.value;
	form.password.value = "";
	await api("POST", "/api/v1/login", { username: "admin", password });
	if (await refreshMe()) await loadAll();
}));

$("passwordForm").addEventListener("submit", run(async (event) => {
	event.preventDefault();
	const form = event.target;
	if (form.new.value !== form.repeat.value) throw new ApiError(400, ["The new passwords do not match"]);
	const body = { old: form.old.value, new: form.new.value };
	form.old.value = "";
	form.new.value = "";
	form.repeat.value = "";
	await api("POST", "/api/v1/password", body);
	if (await refreshMe()) await loadAll();
}));

$("logoutBtn").addEventListener("click", run(async () => {
	await fetch("/api/v1/logout", { method: "POST" });
	await refreshMe();
}));

// --- loading -------------------------------------------------------------------------------------------------------

async function loadAll() {
	state.catalog = await api("GET", "/api/v1/catalog");
	await loadDraft();
	await refreshStatus();
	renderAll();
	route();
}

// loadDraft reads the server's draft (the applied settings without one) and marks it as saved.
async function loadDraft() {
	state.draft = await api("GET", "/api/v1/draft?format=json");
	ensureShape();
	savedDraft = JSON.stringify(state.draft);
	state.draftError = "";
}

// refreshStatus reads what the server holds besides the draft: credential status, token status, history, diff, NetBox.
async function refreshStatus() {
	const [creds, tok, hist, nbTok] = await Promise.all([
		api("GET", "/api/v1/credentials"),
		api("GET", "/api/v1/otel/token"),
		api("GET", "/api/v1/history"),
		api("GET", "/api/v1/netbox/token"),
	]);
	state.creds = creds;
	state.tokenSet = tok.set;
	renderSplunkMarker();
	state.history = hist;
	state.netboxToken = nbTok.set;
	await refreshChanges();
	await refreshNetBox();
}

async function refreshNetBox() {
	state.netbox = await api("GET", "/api/v1/netbox");
}

// ensureShape fills in the parts of the draft the forms write to.
function ensureShape() {
	const d = state.draft;
	d["credential-sets"] = d["credential-sets"] || {};
	d["subscription-profiles"] = d["subscription-profiles"] || {};
	d["platform-defaults"] = d["platform-defaults"] || {};
	d.sites = d.sites || {};
	d.targets = d.targets || [];
	d["target-source"] = d["target-source"] || {};
	d["target-source"].netbox = d["target-source"].netbox || {};
	d["netbox-assignments"] = d["netbox-assignments"] || {};
	d.otel = d.otel || {};
	d.otel.indexes = d.otel.indexes || {};
}

// refreshChanges reads what Deploy would do: the summary per section, the diff and the total.
async function refreshChanges() {
	state.changes = await api("GET", "/api/v1/diff?format=json");
}

// putDraft saves the draft now and fails when the server rejects it. Every action that depends on the server's draft
// calls it first.
async function putDraft() {
	await flushDraft();
	if (state.draftError) throw new ApiError(400, [state.draftError]);
}

// --- helpers on the draft ------------------------------------------------------------------------------------------

const profiles = () => state.draft["subscription-profiles"];
const assignments = () => state.draft["netbox-assignments"];
const sitesOf = () => state.draft.sites;
const sets = () => Object.keys(state.draft["credential-sets"]).sort();
const platformOf = (name) => state.catalog.profiles.find((p) => p.name === name);
const platformNames = () => state.catalog.profiles.map((p) => p.name);
const subInfo = (name) => state.catalog.subscriptions.find((s) => s.name === name) || {};

// profilesFor lists the subscription profile names of a platform.
function profilesFor(platform) {
	return Object.keys(profiles()).filter((n) => profiles()[n].platform === platform).sort();
}

// profileUsers, siteUsers and setUsers name the targets, NetBox devices and platform defaults that refer to a profile,
// site or set.
function profileUsers(name) {
	const users = state.draft.targets.filter((t) => t.profile === name).map((t) => "target " + t.name);
	for (const [device, a] of Object.entries(assignments())) {
		if (a.profile === name) users.push("NetBox device " + device);
	}
	for (const [platform, d] of Object.entries(state.draft["platform-defaults"])) {
		if (d.profile === name) users.push("platform default " + platform);
	}
	return users;
}

function siteUsers(name) {
	const users = state.draft.targets.filter((t) => t.site === name).map((t) => "target " + t.name);
	for (const [device, a] of Object.entries(assignments())) {
		if (a.site === name) users.push("NetBox device " + device);
	}
	return users;
}

function setUsers(name) {
	const users = state.draft.targets.filter((t) => t.credentials === name).map((t) => "target " + t.name);
	for (const [device, a] of Object.entries(assignments())) {
		if (a.credentials === name) users.push("NetBox device " + device);
	}
	for (const [platform, d] of Object.entries(state.draft["platform-defaults"])) {
		if (d.credentials === name) users.push("platform default " + platform);
	}
	return users;
}

// renderAll redraws every part from the draft and the server status.
function renderAll() {
	renderWizard();
	renderProfiles();
	renderCredentials();
	renderSites();
	renderTargets();
	renderNetBox();
	renderDefaults();
	renderOtel();
	renderChanges();
}

// --- list pages: read-only lists; a row opens the drawer --------------------------------------------------------------

function errorText(e) {
	return e instanceof ApiError ? e.errors.join("; ") : String(e.message || e);
}

// addToDraft adds to the draft and saves it now. A draft the server rejects is undone, so the drawer shows why and the
// draft is as it was.
async function addToDraft(add) {
	const before = JSON.stringify(state.draft);
	add();
	edited = true; // the save loop only sends an edit it has been told about
	renderAll();
	try {
		await putDraft();
	} catch (e) {
		state.draft = JSON.parse(before);
		state.draftError = ""; // the server still holds the draft from before, which it accepted
		renderAll();
		renderChanges();
		throw e;
	}
}

// listRow is a row of a list page or a status table: a click, or Enter or Space on the focused row, opens the item's drawer.
function listRow(tab, key, cells) {
	const open = () => openItem(tab, key);
	return h("tr", { tabindex: 0, "data-key": key, onclick: open, onkeydown: (e) => {
		if (e.target !== e.currentTarget) return; // a control in the row (a checkbox) keeps its own keys
		if (e.key === "Enter" || e.key === " ") {
			e.preventDefault();
			open();
		}
	} }, cells.map((c) => h("td", {}, c)), h("td", { class: "chev", "aria-hidden": "true", text: "›" }));
}

function emptyRow(cols, text) {
	return h("tr", {}, h("td", { colspan: cols, class: "muted", text }));
}

// --- subscription profiles -----------------------------------------------------------------------------------------

// defaultSubscriptions: a new profile of a platform starts with the catalog's default subscriptions of it.
const defaultSubscriptions = (platform) => (platformOf(platform) || { subscriptions: [] }).subscriptions.filter((sn) => subInfo(sn).default);

function renderProfiles() {
	const names = Object.keys(profiles()).sort();
	$("profilesBody").replaceChildren(...names.map((n) => listRow("profiles", n,
		[n, profiles()[n].platform, profiles()[n].subscriptions.length, profileUsers(n).length])));
	if (!names.length) $("profilesBody").append(emptyRow(5, "No subscription profile yet."));
}

// renameProfile renames a profile in the draft and follows it in the targets, the NetBox assignments and the platform
// defaults.
function renameProfile(oldName, newName) {
	const ps = profiles();
	if (newName === oldName) return;
	const err = renameError(`subscription-profiles.${oldName}`, newName, profileNameRe, "use lower-case letters, digits, _ or -", newName in ps);
	if (err) throw new ApiError(400, [err]);
	ps[newName] = ps[oldName];
	delete ps[oldName];
	for (const t of state.draft.targets) {
		if (t.profile === oldName) t.profile = newName;
	}
	for (const a of Object.values(assignments())) {
		if (a.profile === oldName) a.profile = newName;
	}
	for (const d of Object.values(state.draft["platform-defaults"])) {
		if (d.profile === oldName) d.profile = newName;
	}
}

function profileDrawer(name, params = new URLSearchParams()) {
	let orig = name === "new" ? "" : name;
	const p = orig ? profiles()[orig] : null;
	if (orig && !p) return null;
	const preset = params.get("platform"); // #profiles/new?platform=nxos: the platform of a new profile
	const first = platformNames().includes(preset) ? preset : platformNames()[0] || "";
	const value = p ? { name: orig, platform: p.platform, subscriptions: [...p.subscriptions] }
		: { name: "", platform: first, subscriptions: defaultSubscriptions(first) };
	const spec = {
		title: p ? "Edit profile" : "Add subscription profile",
		value,
		render() {
			const cp = platformOf(value.platform);
			const subs = Object.fromEntries(state.catalog.subscriptions.map((s) => [s.name, s]));
			const boxes = cp ? cp.subscriptions.map((sn) => {
				const s = subs[sn] || {};
				const box = h("input", { type: "checkbox", checked: value.subscriptions.includes(sn) });
				box.addEventListener("change", () => {
					value.subscriptions = cp.subscriptions.filter((n) => (n === sn ? box.checked : value.subscriptions.includes(n)));
				});
				// The technical name stays as a tooltip: it is the subscription label in Splunk and the gnmic config.
				return h("label", { class: "sub", title: sn }, box, " " + (s.title || sn),
					h("span", { class: "desc", text: `${s.description || ""} · every ${s.interval || "?"}` }));
			}) : [];
			return [
				field("Name", textInput(value, "name", { placeholder: "profile name", "aria-label": "profile name" })),
				field("Platform", p ? h("input", { type: "text", readOnly: true, value: value.platform, "aria-label": "platform" })
					: select("platform", platformNames().map((x) => [x, x]), value.platform, (v) => {
						value.platform = v;
						value.subscriptions = defaultSubscriptions(v);
						renderDrawerForm();
					})),
				h("div", { class: "field" }, h("span", { text: "Subscriptions" }), boxes),
			];
		},
		async save() {
			const name = value.name.trim();
			if (!orig) {
				if (!profileNameRe.test(name) || name in profiles()) {
					throw new ApiError(400, [`subscription-profiles.${name || "new"}: name must be lower case letters, digits, _ or -, and free`]);
				}
				await addToDraft(() => { profiles()[name] = { platform: value.platform, subscriptions: [...value.subscriptions] }; });
				return `profile ${name} added in the draft`;
			}
			await addToDraft(() => {
				renameProfile(orig, name);
				profiles()[name].subscriptions = [...value.subscriptions];
			});
			return `profile ${name} saved in the draft`;
		},
	};
	if (orig) {
		spec.remove = async () => {
			const users = profileUsers(orig);
			if (users.length) throw new ApiError(409, [`subscription-profiles.${orig}: used by ${users.join(", ")}: give them another profile first`]);
			await addToDraft(() => { delete profiles()[orig]; });
			return `profile ${orig} deleted in the draft`;
		};
	}
	return spec;
}

// --- credentials ---------------------------------------------------------------------------------------------------

const setNameRe = /^[A-Za-z][A-Za-z0-9_-]*$/;

// derivePrefix is the env prefix of a new set: upper case, only A-Z 0-9 _, starting with a letter.
function derivePrefix(name) {
	let p = name.toUpperCase().replace(/[^A-Z0-9_]/g, "_");
	if (!/^[A-Z]/.test(p)) p = "C_" + p;
	const used = new Set(Object.values(state.draft["credential-sets"]));
	let unique = p;
	for (let i = 2; used.has(unique); i++) unique = `${p}_${i}`;
	return unique;
}

// renameSet renames a set in the draft and follows it in the targets, the NetBox assignments and the platform defaults.
function renameSet(oldName, newName) {
	const cs = state.draft["credential-sets"];
	if (newName === oldName) return;
	const err = renameError(`credential-sets.${oldName}`, newName, setNameRe, "start with a letter, then letters, digits, _ or - (no spaces)", newName in cs);
	if (err) throw new ApiError(400, [err]);
	cs[newName] = cs[oldName];
	delete cs[oldName];
	for (const d of Object.values(state.draft["platform-defaults"])) {
		if (d.credentials === oldName) d.credentials = newName;
	}
	for (const t of state.draft.targets) {
		if (t.credentials === oldName) t.credentials = newName;
	}
	for (const a of Object.values(assignments())) {
		if (a.credentials === oldName) a.credentials = newName;
	}
	const entry = state.creds.find((c) => c.name === oldName);
	if (entry) entry.name = newName;
}

function renderCredentials() {
	const names = sets();
	$("credentialsBody").replaceChildren(...names.map((n) => {
		const entry = state.creds.find((c) => c.name === n);
		const set = !!(entry && entry.set);
		return listRow("credentials", n, [n, state.draft["credential-sets"][n],
			h("span", { class: set ? "status" : "muted", text: set ? "set" : "not set" }), setUsers(n).length]);
	}));
	if (!names.length) $("credentialsBody").append(emptyRow(5, "No credential set yet."));
}

// saveValues writes the write-only values of a set. The draft must be saved first: the server keeps values only for
// a set it knows.
async function saveValues(name, username, password) {
	await api("PUT", "/api/v1/credentials/" + encodeURIComponent(name), { username, password });
	setStatus(`values saved for ${name}; they take effect with the next Deploy`);
	await refreshStatus();
}

// credentialValues is the write-only value form of one set: the first-run wizard shows it for each platform default.
function credentialValues(name) {
	const user = h("input", { type: "text", placeholder: "username", autocomplete: "off", "aria-label": "username of " + name });
	const pass = h("input", { type: "password", placeholder: "password", autocomplete: "new-password", "aria-label": "password of " + name });
	const save = h("button", { type: "button", text: "Save values", onclick: run(async () => {
		await putDraft();
		await saveValues(name, user.value, pass.value);
		user.value = "";
		pass.value = "";
		renderWizard();
	}) });
	const entry = state.creds.find((c) => c.name === name);
	const set = !!(entry && entry.set);
	return h("div", { class: "card" },
		h("div", { class: "row" }, h("span", { text: name + " " }), h("span", { text: set ? "set" : "not set", class: set ? "status" : "muted" })),
		h("div", { class: "row" }, user, pass, save));
}

function credentialDrawer(name) {
	let orig = name === "new" ? "" : name;
	if (orig && !(orig in state.draft["credential-sets"])) return null;
	const value = { name: orig, user: "", pass: "" };
	const spec = {
		title: orig ? "Edit credential set" : "Add credential set",
		value,
		render() {
			const entry = state.creds.find((c) => c.name === orig);
			const set = !!(entry && entry.set);
			return [
				orig ? field("Values", h("span", { class: set ? "status" : "muted", text: set ? "set" : "not set" })) : null,
				field("Name", textInput(value, "name", { placeholder: "set name", "aria-label": "set name" })),
				orig ? field("Env prefix", h("input", { type: "text", readOnly: true, value: state.draft["credential-sets"][orig], "aria-label": "env prefix" })) : null,
				field("Username", textInput(value, "user", { placeholder: orig ? "unchanged" : "optional", "aria-label": "username" })),
				field("Password", textInput(value, "pass", { type: "password", autocomplete: "new-password", placeholder: orig ? "unchanged" : "optional", "aria-label": "password" })),
				h("p", { class: "muted", text: orig
					? "Write-only: the values are never shown again. Leave the password empty to keep them. A username and a password go together."
					: "The env prefix is derived from the name (upper case) and cannot change once the set has values. Give a username and a password together, or neither." }),
			];
		},
		async save() {
			const name = value.name.trim();
			const { user, pass } = value;
			if ((user === "") !== (pass === "")) {
				throw new ApiError(400, [`credential-sets.${name || "new"}: give a username and a password together, or neither`]);
			}
			if (!orig) {
				if (!setNameRe.test(name) || name in state.draft["credential-sets"]) {
					throw new ApiError(400, [`credential-sets.${name || "new"}: name must start with a letter, then letters, digits, _ or -, and be free`]);
				}
				await addToDraft(() => { state.draft["credential-sets"][name] = derivePrefix(name); });
				orig = name;
			} else if (name !== orig) {
				await addToDraft(() => renameSet(orig, name));
				orig = name;
			} else {
				await putDraft();
			}
			if (user === "") return `credential set ${name} saved in the draft`;
			try {
				await saveValues(name, user, pass);
			} catch (e) {
				throw new Error(`${name} is saved, but its values are not: ${errorText(e)}`);
			}
			return `values saved for ${name}; they take effect with the next Deploy`;
		},
	};
	if (orig) {
		spec.remove = async () => {
			const users = setUsers(orig);
			if (users.length) throw new ApiError(409, [`credential-sets.${orig}: used by ${users.join(", ")}: give them another set first`]);
			// The server must not reference the set when its values go: save the draft, delete the values (404 when
			// there are none), then save the draft without the set.
			await putDraft();
			try {
				await api("DELETE", "/api/v1/credentials/" + encodeURIComponent(orig));
			} catch (e) {
				if (!(e instanceof ApiError && e.status === 404)) throw e;
			}
			await addToDraft(() => { delete state.draft["credential-sets"][orig]; });
			await refreshStatus();
			return `set ${orig} removed; the values go with the next Deploy`;
		};
	}
	return spec;
}

// --- sites ---------------------------------------------------------------------------------------------------------

function renderSites() {
	const names = Object.keys(sitesOf()).sort();
	const targets = allTargets();
	$("sitesBody").replaceChildren(...names.map((n) => listRow("sites", n,
		[n, sitesOf()[n].description || "", targets.filter((e) => e.t.site === n).length])));
	if (!names.length) $("sitesBody").append(emptyRow(4, "No site yet."));
}

function siteDrawer(name) {
	let orig = name === "new" ? "" : name;
	if (orig && !(orig in sitesOf())) return null;
	const value = { name: orig, description: orig ? sitesOf()[orig].description || "" : "" };
	const spec = {
		title: orig ? "Edit site" : "Add site",
		value,
		render: () => [
			field("Name", textInput(value, "name", { placeholder: "site name", "aria-label": "site name" })),
			field("Description", textInput(value, "description", { placeholder: "description", "aria-label": "description" })),
		],
		async save() {
			const name = value.name.trim();
			const description = value.description.trim();
			const err = renameError(`sites.${orig || "new"}`, name, siteNameRe, "start with a lower-case letter or digit, then lower-case letters, digits or -", name !== orig && name in sitesOf());
			if (err) throw new ApiError(400, [err]);
			await addToDraft(() => {
				if (orig && name !== orig) {
					for (const t of state.draft.targets) {
						if (t.site === orig) t.site = name;
					}
					for (const a of Object.values(assignments())) {
						if (a.site === orig) a.site = name;
					}
					delete sitesOf()[orig];
				}
				sitesOf()[name] = { description };
			});
			return `site ${name} saved in the draft`;
		},
	};
	if (orig) {
		spec.remove = async () => {
			const users = siteUsers(orig);
			if (users.length) throw new ApiError(409, [`sites.${orig}: used by ${users.join(", ")}: give them another site first`]);
			await addToDraft(() => { delete sitesOf()[orig]; });
			return `site ${orig} deleted in the draft`;
		};
	}
	return spec;
}

// --- targets -------------------------------------------------------------------------------------------------------

// allTargets are the manual targets of the draft and the NetBox devices the import resolved (read-only, with their
// effective values). A NetBox device whose name a manual target has is left out, as the server does.
function allTargets() {
	const manual = state.draft.targets.map((t) => ({ source: "manual", t }));
	const names = new Set(state.draft.targets.map((t) => t.name));
	const netbox = state.netbox.targets.filter((t) => !names.has(t.name)).map((t) => ({ source: "NetBox", t }));
	return [...manual, ...netbox];
}

// probeText is the short text of a failed probe; the raw error goes into the tooltip.
function probeText(r, t) {
	if (r.code === "DeadlineExceeded" || r.code === "Unavailable") return `no answer from ${t.address}:${t.port} within 10 s`;
	if (r.code === "Unauthenticated") return `login failed (credential set ${t.credentials})`;
	return r.error;
}

// testTarget runs Test connection for a target as the drawer has it; the target is not saved.
async function testTarget(t) {
	try {
		const r = await api("POST", "/api/v1/targets/test", { address: t.address, port: parseInt(t.port, 10) || 0, platform: t.platform, credentials: t.credentials });
		return r.ok
			? { ok: true, text: `ok: gNMI ${r.gnmiVersion || "?"}, ${r.models} models` }
			: { ok: false, text: `failed: ${probeText(r, t)}`, title: r.error };
	} catch (e) {
		return { ok: false, text: `failed: ${errorText(e)}` };
	}
}

// testControl is the Test connection button of a target and the line with its last result. The result is also the
// target's Status in the list.
function testControl(spec, value, orig) {
	const line = h("span", {});
	const show = (p) => {
		line.className = p ? `test-result ${p.ok ? "ok" : "fail"}` : "muted";
		line.textContent = p ? p.text : "not tested";
		line.title = (p && p.title) || "";
	};
	show(spec.test);
	const button = h("button", { type: "button", text: "Test connection", onclick: async () => {
		button.disabled = true;
		show(null);
		line.textContent = "testing…";
		const p = await testTarget(value);
		spec.test = p;
		if (orig) state.probes[orig] = p;
		show(p);
		button.disabled = false;
		renderTargets();
	} });
	return h("div", { class: "row" }, button, line);
}

let shownNames = []; // the targets the list shows, in order: the range of a Shift-click
let lastPicked = ""; // the target whose checkbox was clicked last

// targetRows are the targets the filters show: platform, site, source and the search text (name or address).
function targetRows() {
	const q = state.targetSearch.trim().toLowerCase();
	return allTargets().filter(({ source, t }) => (!state.targetPlatform || t.platform === state.targetPlatform)
		&& (!state.targetSite || (state.targetSite === NONE ? !t.site : t.site === state.targetSite))
		&& (!state.targetSource || state.targetSource === source)
		&& (!q || t.name.toLowerCase().includes(q) || String(t.address).toLowerCase().includes(q)));
}

// pickTarget sets the selection of one row from its checkbox; a Shift-click sets the rows from the last picked one to this.
function pickTarget(name, on, shift) {
	const from = shownNames.indexOf(lastPicked);
	const to = shownNames.indexOf(name);
	const range = shift && from >= 0 ? shownNames.slice(Math.min(from, to), Math.max(from, to) + 1) : [name];
	for (const n of range) {
		if (on) state.selected.add(n);
		else state.selected.delete(n);
	}
	lastPicked = name;
	renderTargets();
	document.querySelector(`#targetsBody tr[data-key="${CSS.escape(name)}"] input`)?.focus();
}

function renderTargets() {
	const all = allTargets();
	// A target that is gone (deleted, renamed or dropped by NetBox) leaves the selection.
	const names = new Set(all.map(({ t }) => t.name));
	for (const n of state.selected) {
		if (!names.has(n)) state.selected.delete(n);
	}
	const platformOpts = [["", "all platforms"], ...platformNames().map((p) => [p, p])];
	const siteOpts = [["", "all sites"], [NONE, "(hostname)"], ...Object.keys(sitesOf()).sort().map((s) => [s, s])];
	const sourceOpts = [["", "all sources"], ["manual", "manual"], ["NetBox", "NetBox"]];
	const filter = (id, opts, value, set) => {
		$(id).replaceChildren(...opts.map(([v, t]) => h("option", { value: v, text: t, selected: v === value })));
		$(id).onchange = (e) => { set(e.target.value); renderTargets(); };
	};
	filter("targetPlatform", platformOpts, state.targetPlatform, (v) => { state.targetPlatform = v; });
	filter("targetSite", siteOpts, state.targetSite, (v) => { state.targetSite = v; });
	filter("targetSource", sourceOpts, state.targetSource, (v) => { state.targetSource = v; });

	const rows = targetRows();
	shownNames = rows.map(({ t }) => t.name);
	$("targetsBody").replaceChildren(...rows.map(({ source, t }) => {
		const p = state.probes[t.name];
		const s = !p ? "untested" : p.ok ? "ok" : "failed";
		const box = h("input", { type: "checkbox", checked: state.selected.has(t.name), "aria-label": "select " + t.name,
			onclick: (e) => {
				e.stopPropagation(); // the row opens the drawer, the checkbox only selects
				pickTarget(t.name, box.checked, e.shiftKey);
			} });
		const row = listRow("targets", t.name, [t.name, t.address, t.platform, t.port, t.profile || "", t.credentials || "",
			t.site || "(hostname)", source, h("span", { title: (p && p.title) || null }, h("span", { class: "dot " + s }), s)]);
		row.prepend(h("td", {}, box));
		return row;
	}));
	if (!all.length) $("targetsBody").append(emptyRow(11, "No target yet."));
	else if (!rows.length) $("targetsBody").append(emptyRow(11, "No target matches the filters."));

	const headAll = $("targetAll");
	headAll.checked = rows.length > 0 && rows.every(({ t }) => state.selected.has(t.name));
	headAll.onchange = () => {
		for (const { t } of rows) {
			if (headAll.checked) state.selected.add(t.name);
			else state.selected.delete(t.name);
		}
		renderTargets();
	};
	$("targetCount").textContent = `${rows.length} shown, ${state.selected.size} selected`;
	renderBulk();
	$("bulkBar").hidden = !state.selected.size;
	$("bulkCount").textContent = `${state.selected.size} selected`;
	$("targetsSection").classList.toggle("has-bulk", state.selected.size > 0);
}

// targetDrawer edits a manual target or the assignment of a NetBox device (its name, address and platform come from
// NetBox). A new target starts with its platform's port, profile and credential set.
function targetDrawer(name) {
	const item = name === "new" ? null : allTargets().find((e) => e.t.name === name);
	if (name !== "new" && !item) return null;
	const add = !item;
	const manual = add || item.source === "manual";
	const orig = add ? "" : name;
	const first = platformNames()[0] || "";
	const d0 = state.draft["platform-defaults"][first] || {};
	const cp0 = platformOf(first);
	const value = add
		? { name: "", address: "", platform: first, port: cp0 ? String(cp0.port) : "", profile: d0.profile || "", credentials: d0.credentials || "", site: "" }
		: { ...item.t };
	// The port follows the platform until the user types one; an edited target moves its port only when it has the old
	// platform's default.
	let portTyped = !add;
	const changePlatform = (v) => {
		const old = platformOf(value.platform);
		const cp = platformOf(v);
		const d = state.draft["platform-defaults"][v] || {};
		if (cp && (!portTyped || (old && String(value.port) === String(old.port)))) value.port = String(cp.port);
		value.platform = v;
		if (add) value.credentials = d.credentials || "";
		if (add || !profilesFor(v).includes(value.profile)) value.profile = d.profile || "";
		renderDrawerForm();
	};
	const spec = {
		title: add ? "Add target" : "Edit target",
		value,
		test: orig ? state.probes[orig] : undefined,
		render() {
			const siteOpts = [["", "(hostname)"], ...Object.keys(sitesOf()).sort().map((s) => [s, s])];
			const profOpts = [["", "(none)"], ...profilesFor(value.platform).map((p) => [p, p])];
			const credOpts = [["", "(none)"], ...sets().map((s) => [s, s])];
			const portInput = textInput(value, "port", { size: 6, readOnly: !manual, "aria-label": "port" });
			portInput.addEventListener("input", () => { portTyped = true; });
			return [
				field("Name", textInput(value, "name", { readOnly: !manual, placeholder: "name (lower case)", "aria-label": "name" })),
				field("Address", textInput(value, "address", { readOnly: !manual, placeholder: "address", "aria-label": "address" })),
				field("Platform", manual ? select("platform", platformNames().map((p) => [p, p]), value.platform, changePlatform)
					: h("input", { type: "text", readOnly: true, value: value.platform, "aria-label": "platform" })),
				field("Port", portInput),
				field("Subscription profile", select("subscription profile", profOpts, value.profile, (v) => { value.profile = v; })),
				field("Credential set", select("credential set", credOpts, value.credentials, (v) => { value.credentials = v; })),
				field("Site", select("site", siteOpts, value.site || "", (v) => { value.site = v; })),
				h("div", { class: "field" }, h("span", { text: "Connection" }), testControl(spec, value, orig)),
				manual ? null : h("p", { class: "muted", text: "Imported from NetBox: the profile, credential set and site are saved as its assignment. The rest comes from NetBox." }),
			];
		},
		async save() {
			if (!manual) {
				await addToDraft(() => assignNetBox({ name: orig, profile: value.profile, credentials: value.credentials, site: value.site }));
				return `NetBox device ${orig}: assignment saved in the draft`;
			}
			const name = value.name.trim();
			const address = value.address.trim();
			const label = orig || "new";
			if (!hostNameRe.test(name) || state.draft.targets.some((x) => x.name === name && x.name !== orig)) {
				throw new ApiError(400, [`targets[${label}].name: ${name || "name is required"} must be a free lower case host name`]);
			}
			if (!address) throw new ApiError(400, [`targets[${label}].address: required`]);
			if (!value.profile) throw new ApiError(400, [`targets[${label}].profile: required; no subscription profile of ${value.platform}`]);
			if (!value.credentials) throw new ApiError(400, [`targets[${label}].credentials: required`]);
			const port = parseInt(value.port, 10) || 0;
			await addToDraft(() => {
				const t = { name, address, port, platform: value.platform, profile: value.profile, credentials: value.credentials, site: value.site };
				if (add) {
					state.draft.targets.push(t);
					return;
				}
				Object.assign(state.draft.targets.find((x) => x.name === orig), t);
				if (name !== orig) state.selected.delete(orig);
			});
			return `target ${name} saved in the draft`;
		},
	};
	if (manual && !add) {
		spec.remove = async () => {
			await addToDraft(() => {
				const i = state.draft.targets.findIndex((x) => x.name === orig);
				if (i >= 0) state.draft.targets.splice(i, 1);
				state.selected.delete(orig);
			});
			return `target ${orig} removed in the draft`;
		};
	}
	return spec;
}

// --- drawer: the edit panel of a list page -------------------------------------------------------------------------

// A list page opens its drawer for an item: "new" adds one, a name edits it. The drawer edits a copy (spec.value); save
// writes the copy into the draft through addToDraft, so the server checks it before the page keeps it. Delete removes
// the item. The drawer is outside #settingsView, so onEdit never saves a half-edited copy.
const EDITORS = { profiles: profileDrawer, credentials: credentialDrawer, sites: siteDrawer, targets: targetDrawer };
const ADD_BUTTONS = { profiles: "addProfileBtn", credentials: "addSetBtn", sites: "addSiteBtn", targets: "addTargetBtn" };
let drawer = null; // {tab, item, spec, initial}: the open drawer; initial is the copy as it opened (JSON)
let drawerBusy = false;

// textInput binds a text (or password) input to obj[key].
function textInput(obj, key, props = {}) {
	const input = h("input", { type: "text", autocomplete: "off", value: obj[key] || "", ...props });
	input.addEventListener("input", () => { obj[key] = input.value; });
	return input;
}

// field is a labelled row of the drawer form.
function field(label, control) {
	return h("label", { class: "field" }, h("span", { text: label }), control);
}

// renderDrawerForm builds the fields of the open drawer from its copy.
function renderDrawerForm() {
	$("drawerForm").replaceChildren(...drawer.spec.render().filter(Boolean));
}

function setDrawerError(msg) {
	$("drawerError").textContent = msg;
	$("drawerError").hidden = !msg;
}

// openItem puts the item in the hash (#sites/lab-test, #sites/new) and opens its drawer. The status pages open their
// read-only drawers through it too.
function openItem(tab, item) {
	history.replaceState(null, "", `#${tab}/${encodeURIComponent(item)}`);
	syncDrawer(tab, item);
}
window.openItem = openItem;

// drawerSpec builds the drawer of an item: a status item (overview, system), a Deploy version, or a list page's editor.
// null when the data has no such item.
function drawerSpec(tab, item, params) {
	if (READONLY_TABS.includes(tab)) {
		const edit = state.user !== "" && !!state.draft && allTargets().some((x) => x.t.name === item);
		return window.statusView.drawer(tab, item, { edit });
	}
	if (tab === "deploy") return versionDrawer(item);
	return EDITORS[tab](item, params);
}

// syncDrawer shows the drawer the hash names. It runs on every route, once the draft is loaded and on each status poll, so
// a reload opens the drawer again; an item that does not exist drops the item from the hash. The status drawers are read
// by everyone; the editors and the Deploy drawer need the settings view (a login and the draft).
function syncDrawer(tab, item, params) {
	const open = !!item && (READONLY_TABS.includes(tab) || !$("settingsView").hidden && (!!EDITORS[tab] || tab === "deploy"));
	if (drawer && open && drawer.tab === tab && drawer.item === item) {
		if (drawer.spec.readonly) refreshDrawer();
		return;
	}
	dropDrawer();
	if (!open) return;
	const spec = drawerSpec(tab, item, params);
	if (spec) openDrawer(tab, item, spec);
	else if (!(READONLY_TABS.includes(tab) && !window.statusView.ready())) history.replaceState(null, "", `#${tab}`); // the status data may still come
}

// refreshDrawer re-renders the open read-only drawer from the latest data, keeping the focus inside it. An item that is
// gone closes the drawer.
function refreshDrawer() {
	if (!drawer || !drawer.spec.readonly) return;
	const { tab, item } = drawer;
	const spec = drawerSpec(tab, item, new URLSearchParams());
	if (!spec) {
		dropDrawer();
		if (location.hash.startsWith(`#${tab}/`)) history.replaceState(null, "", `#${tab}`);
		return;
	}
	drawer.spec = spec;
	const focusId = $("drawerForm").contains(document.activeElement) ? document.activeElement.id : "";
	renderDrawerForm();
	if (focusId && $(focusId)) $(focusId).focus();
}

// The status poll re-renders the open status drawer, or opens the item the hash names once its data is in.
document.addEventListener("statusupdate", () => {
	const [path, qs] = location.hash.slice(1).split("?");
	const [name, item] = path.split("/");
	if (READONLY_TABS.includes(name) && item) syncDrawer(name, decodeURIComponent(item), new URLSearchParams(qs || ""));
});

function openDrawer(tab, item, spec) {
	drawer = { tab, item, spec, initial: JSON.stringify(spec.value) };
	$("drawerTitle").textContent = spec.title;
	renderDrawerForm();
	$("drawerDelete").hidden = !spec.remove;
	$("drawerDiscard").hidden = true;
	$("drawerFoot").hidden = !!spec.readonly; // a read-only drawer closes with the × button, Escape or a click outside
	setDrawerError("");
	$("drawerBackdrop").classList.add("open");
	$("drawer").classList.add("open");
	const first = $("drawerForm").querySelector("input:not([readonly]), select");
	(first || $("drawerClose")).focus();
}

// dropDrawer hides the drawer without touching the hash or the focus.
function dropDrawer() {
	drawer = null;
	$("drawer").classList.remove("open");
	$("drawerBackdrop").classList.remove("open");
}

// closeDrawer closes the drawer, puts the list's hash back and moves the focus to the row of focusItem (the Add button
// when there is no row).
function closeDrawer(focusItem = drawer.item) {
	const { tab } = drawer;
	dropDrawer();
	history.replaceState(null, "", `#${tab}`);
	const row = focusItem && document.querySelector(`[data-tab="${tab}"] tr[data-key="${CSS.escape(focusItem)}"]`);
	const add = ADD_BUTTONS[tab];
	(row || (add && $(add)))?.focus();
}

// requestClose closes the drawer, or asks first when the form has edits.
function requestClose() {
	if (!drawer) return;
	if (JSON.stringify(drawer.spec.value) !== drawer.initial) {
		$("drawerDiscard").hidden = false;
		$("drawerDiscardBtn").focus();
		return;
	}
	closeDrawer();
}

async function drawerFailed(e) {
	if (e instanceof ApiError && (e.status === 401 || e.status === 403)) await refreshMe();
	setDrawerError(errorText(e));
}

async function saveDrawer() {
	if (!drawer || drawerBusy) return;
	const d = drawer;
	drawerBusy = true;
	setDrawerError("");
	try {
		const msg = await d.spec.save();
		renderAll();
		if (drawer === d) closeDrawer(d.spec.value.name.trim());
		setStatus(msg);
	} catch (e) {
		await drawerFailed(e);
	} finally {
		drawerBusy = false;
	}
}

async function deleteDrawer() {
	if (!drawer || !drawer.spec.remove || drawerBusy) return;
	const d = drawer;
	drawerBusy = true;
	setDrawerError("");
	try {
		const msg = await d.spec.remove();
		renderAll();
		if (drawer === d) closeDrawer(null);
		setStatus(msg);
	} catch (e) {
		await drawerFailed(e);
	} finally {
		drawerBusy = false;
	}
}

for (const [tab, id] of Object.entries(ADD_BUTTONS)) $(id).addEventListener("click", () => openItem(tab, "new"));
$("drawerForm").addEventListener("submit", (e) => {
	e.preventDefault();
	saveDrawer();
});
$("drawerDelete").addEventListener("click", deleteDrawer);
$("drawerCancel").addEventListener("click", requestClose);
$("drawerClose").addEventListener("click", requestClose);
$("drawerBackdrop").addEventListener("click", requestClose);
$("drawerDiscardBtn").addEventListener("click", () => closeDrawer());
$("drawerKeep").addEventListener("click", () => { $("drawerDiscard").hidden = true; });
document.addEventListener("keydown", (e) => {
	if (e.key === "Escape" && drawer) requestClose();
});

// --- netbox --------------------------------------------------------------------------------------------------------

// syncText is the line under Sync now: the last import, or its error with the devices kept.
function syncText() {
	const n = state.netbox;
	if (!n.enabled) return "NetBox is off in the draft.";
	if (n.error) return `error: ${n.error}; keeping ${n.targets.length} devices (last sync ${new Date(n.fetchedAt).toLocaleString()})`;
	if (!n.fetchedAt || n.fetchedAt.startsWith("0001")) return "never imported";
	return `${n.targets.length} devices, ${n.skipped} skipped, last sync ${new Date(n.fetchedAt).toLocaleString()}`;
}

// The Sync now button and its hint, as renderNetBox drew them. renderSyncState keeps them in step with the pending
// changes without a full redraw (a redraw would drop the focus of a field being typed in).
let netboxSync = null;
let netboxHint = null;

// renderSyncState: Sync now imports with the deployed settings, so it waits while the target source has pending changes.
function renderSyncState() {
	if (!netboxSync) return;
	const pending = state.changes.summary.some((s) => s.section === "target-source");
	netboxSync.disabled = pending;
	netboxHint.textContent = pending ? "Deploy first: Sync now uses the deployed settings." : "Sync now uses the deployed settings.";
}

// renderNetBox: the enabled switch, then three cards. With NetBox off the Connection and Import cards stay visible but
// disabled (their values are kept).
function renderNetBox() {
	const n = state.draft["target-source"].netbox;
	const enabled = switchField("Enabled", n, "enabled", "target-source.netbox.enabled");
	// Re-render after the change event: onEdit (on document) must still see the switch inside #netbox to save it.
	enabled.querySelector("input").addEventListener("change", () => setTimeout(renderNetBox));
	const sync = h("button", { type: "button", text: "Sync now", onclick: run(async () => {
		state.netbox = await api("POST", "/api/v1/netbox/sync");
		renderAll();
		setStatus("NetBox import done");
	}) });
	// Re-render after the click: onEdit (on document) must still see the button inside #netbox to save the filter.
	const reset = h("button", { type: "button", text: "Reset to default", onclick: () => {
		n.filter = state.netbox.defaultFilter;
		setTimeout(renderNetBox);
	} });
	netboxSync = sync;
	netboxHint = h("span", { class: "muted" });
	$("netbox").replaceChildren(
		h("div", { class: "card" }, h("h3", { text: "Source" }), enabled,
			n.enabled ? null : h("p", { class: "muted", text: "NetBox is off: targets come only from the Targets page." }),
			h("p", { class: "muted", text: "Field changes take effect with Deploy. Devices come and go with NetBox and need no Deploy; a device's profile, credential set and site are set on the Targets page or in the target drawer." })),
		h("fieldset", { class: "off-rest", disabled: !n.enabled },
			h("div", { class: "card" }, h("h3", { text: "Connection" }),
				h("div", { class: "row" }, textField("URL", n, "url", "target-source.netbox.url", { required: true })),
				tokenRow("API token", "/api/v1/netbox/token", "netboxToken", "NetBox token saved; Sync now uses it", renderNetBox),
				h("div", { class: "row" }, switchField("Skip TLS verify", n, "skip-verify", "target-source.netbox.skip-verify")),
				h("p", { class: "muted", text: "The token saves at once and Sync now uses it right away." })),
			h("div", { class: "card" }, h("h3", { text: "Import" }),
				h("p", { class: "muted", text: "Devices tagged for monitoring are imported every 5 minutes and on Sync now. A device needs a primary IPv4 address and a telemetry_profile; the others are skipped and counted." }),
				h("div", { class: "row" }, textField("Filter", n, "filter", "target-source.netbox.filter", { class: "wide-input" }), reset),
				h("div", { class: "row" }, sync, netboxHint),
				h("div", { class: "row" }, h("span", { class: "muted", text: syncText() }),
					h("a", { href: "#targets", text: "Show in Targets" })),
				state.netbox.warnings.length ? h("ul", { class: "field-error" }, state.netbox.warnings.map((w) => h("li", { text: w }))) : null)));
	renderSyncState();
}

// --- targets: bulk assign (the bar under the list) ----------------------------------------------------------------

// assignNetBox saves the choice of a NetBox device as its netbox-assignments entry (in the draft).
function assignNetBox(t) {
	state.draft["netbox-assignments"][t.name] = { profile: t.profile, credentials: t.credentials, ...(t.site ? { site: t.site } : {}) };
}

// renderBulk fills the bulk choices: every profile (with its platform), every set, every site.
function renderBulk() {
	const profOpts = [[KEEP, "keep"], ...Object.keys(profiles()).sort().map((p) => [p, `${p} (${profiles()[p].platform})`])];
	const setOpts = [[KEEP, "keep"], ...sets().map((s) => [s, s])];
	const siteOpts = [[KEEP, "keep"], [NONE, "(hostname)"], ...Object.keys(sitesOf()).sort().map((s) => [s, s])];
	// The choices stay as they were picked: a redraw after a checkbox click must not reset them.
	const fill = (id, opts) => {
		const prev = $(id).value;
		$(id).replaceChildren(...opts.map(([v, t]) => h("option", { value: v, text: t })));
		$(id).value = prev;
		if ($(id).selectedIndex < 0) $(id).selectedIndex = 0;
	};
	fill("bulkProfile", profOpts);
	fill("bulkCredentials", setOpts);
	fill("bulkSite", siteOpts);
}

$("targetSearch").addEventListener("input", (e) => {
	state.targetSearch = e.target.value;
	renderTargets();
});
$("bulkClearBtn").addEventListener("click", () => {
	state.selected.clear();
	renderTargets();
});
$("bulkApplyBtn").addEventListener("click", run(async () => {
	const pr = $("bulkProfile").value;
	const cr = $("bulkCredentials").value;
	const si = $("bulkSite").value;
	if (!state.selected.size) throw new ApiError(400, ["targets: no target selected"]);
	let changed = 0;
	let skipped = 0;
	for (const { source, t } of allTargets()) {
		if (!state.selected.has(t.name)) continue;
		if (pr !== KEEP) {
			if (profiles()[pr].platform !== t.platform) {
				skipped++;
				continue;
			}
			t.profile = pr;
		}
		if (cr !== KEEP) t.credentials = cr;
		if (si !== KEEP) t.site = si === NONE ? "" : si;
		if (source === "NetBox") assignNetBox(t);
		changed++;
	}
	renderAll();
	setStatus(`${changed} targets changed in the draft${skipped ? `, ${skipped} skipped (profile of another platform)` : ""}`);
}));

// --- platform defaults ---------------------------------------------------------------------------------------------

function renderDefaults() {
	const rows = platformNames().map((platform) => {
		const d = state.draft["platform-defaults"][platform] || { profile: "", credentials: "" };
		const profOpts = profilesFor(platform).map((p) => [p, p]);
		const change = (field) => (v) => {
			const cur = state.draft["platform-defaults"][platform] || { profile: "", credentials: "" };
			cur[field] = v;
			state.draft["platform-defaults"][platform] = cur;
		};
		const profile = profOpts.length ? select("default profile of " + platform, profOpts, d.profile, change("profile"))
			: h("span", {}, h("span", { class: "muted", text: "No profile yet · " }),
				h("a", { href: "#profiles/new?platform=" + encodeURIComponent(platform), text: "Add profile" }));
		const targets = allTargets().filter(({ t }) => t.platform === platform).length;
		return h("tr", { "data-field": "platform-defaults." + platform },
			h("td", { text: platform }),
			h("td", { text: String(platformOf(platform).port) }),
			h("td", {}, profile),
			h("td", {}, select("default credential set of " + platform, sets().map((s) => [s, s]), d.credentials, change("credentials"))),
			h("td", { text: String(targets) }));
	});
	$("defaults").replaceChildren(h("div", { class: "card" },
		h("div", { class: "table-wrapper" }, h("table", {},
			h("thead", {}, h("tr", {}, ["Platform", "Port", "Subscription profile", "Credential set", "Targets"].map((t) => h("th", { text: t })))),
			h("tbody", {}, rows))),
		h("p", { class: "muted" }, "Existing targets keep their profile and credential set; change them on the ",
			h("a", { href: "#targets", text: "Targets page" }), ".")));
}

// --- otel ----------------------------------------------------------------------------------------------------------

function textField(label, obj, key, field, props = {}) {
	const input = h("input", { type: "text", value: obj[key] || "", "aria-label": label, ...props });
	input.addEventListener("input", () => { obj[key] = input.value; });
	return h("label", { "data-field": field }, label + " ", input);
}

// switchField is a boolean draft field drawn as a switch with its data-field. visible=false keeps the label
// for screen readers only (a table cell names the row instead).
function switchField(label, obj, key, field, visible = true) {
	const box = h("input", { type: "checkbox", checked: !!obj[key] });
	box.addEventListener("change", () => { obj[key] = box.checked; });
	return h("label", { class: "switch", "data-field": field },
		visible ? label : h("span", { class: "visually-hidden", text: label }), box, h("span", { class: "track" }));
}

// tokenControls is a write-only token as row cells: a label, a password input (props as for textField), a button that
// stores it at once and the set/not set pill. stateKey is the state flag of the pill; after runs once the token is saved.
// The hint shows only while renderSplunkMarker marks the input required.
function tokenControls(label, path, stateKey, saved, after, props = {}) {
	const input = h("input", { type: "password", autocomplete: "new-password", "aria-label": label, ...props });
	const btn = h("button", { type: "button", text: "Save token", onclick: run(async () => {
		await api("PUT", path, { token: input.value });
		input.value = "";
		state[stateKey] = (await api("GET", path)).set;
		setStatus(saved);
		after();
	}) });
	return [h("span", { text: label + " " }), input, h("span", { class: "required-hint", text: "required" }), btn,
		h("span", { class: state[stateKey] ? "pill ok" : "pill", text: state[stateKey] ? "set" : "not set" })];
}

function tokenRow(label, path, stateKey, saved, after) {
	return h("div", { class: "row" }, tokenControls(label, path, stateKey, saved, after));
}

// renderSplunkMarker marks the Connections menu item and the Splunk heading: an orange dot while the collector is on and the HEC
// endpoint or token is missing; the missing inputs get the required mark. Called after every render of the page
// and after the token status changes.
function renderSplunkMarker() {
	const endpoint = $("splunkEndpoint");
	if (!state.draft || !endpoint) return; // the Splunk part is not drawn yet
	const o = state.draft.otel;
	const endpointMissing = o.enabled && String(o["hec-endpoint"] || "").trim() === "";
	const tokenMissing = o.enabled && !state.tokenSet;
	const needed = endpointMissing || tokenMissing;
	$("splunkSetupDot").hidden = !needed;
	$("connectionsSetupDot").hidden = !needed;
	$("tabConnections").title = needed ? "Splunk HEC endpoint or token missing" : "Connections";
	for (const [input, missing] of [[endpoint, endpointMissing], [$("splunkToken"), tokenMissing]]) {
		input.classList.toggle("required-missing", missing);
		input.setAttribute("aria-invalid", String(missing));
	}
}

// renderOtel: the Splunk HEC card (its Enabled switch in the title row), then the data paths and the add-on download.
// With the collector off the switch stays usable and the other fields stay visible but disabled (their values are kept).
function renderOtel() {
	const o = state.draft.otel;
	const ix = o.indexes;
	const enabled = switchField("Enabled", o, "enabled", "otel.enabled");
	// Re-render after the change event: onEdit (on document) must still see the switch inside #otel to save it.
	enabled.querySelector("input").addEventListener("change", () => setTimeout(renderOtel));
	const endpoint = textField("HEC endpoint", o, "hec-endpoint", "otel.hec-endpoint",
		{ id: "splunkEndpoint", placeholder: "from SPLUNK_HEC_ENDPOINT (environment)" });
	endpoint.classList.add("grow");
	endpoint.querySelector("input").addEventListener("input", renderSplunkMarker);
	endpoint.append(h("span", { class: "required-hint", text: "required" }));
	const row = (...cells) => h("tr", {}, cells.map((c) => h("td", {}, c)));
	$("otel").replaceChildren(
		h("div", { class: "card" },
			h("div", { class: "card-head" }, h("h3", { text: "Splunk HEC" }), enabled),
			o.enabled ? null : h("p", { class: "muted", text: "The collector is off: no data is sent to Splunk." }),
			h("fieldset", { class: "off-rest", disabled: !o.enabled },
				h("div", { class: "row" }, endpoint,
					tokenControls("HEC token", "/api/v1/otel/token", "tokenSet", "HEC token saved; it takes effect with the next Deploy", () => { renderOtel(); renderWizard(); }, { id: "splunkToken" }),
					switchField("Skip TLS verify", o, "skip-verify", "otel.skip-verify")),
				h("p", { class: "muted", text: "Token saves at once; all settings apply with Deploy." }))),
		h("fieldset", { class: "off-rest", disabled: !o.enabled },
			h("div", { class: "card" }, h("h3", { text: "Data paths" }),
				h("div", { class: "table-wrapper" }, h("table", {},
					h("thead", {}, h("tr", {}, ["Path", "Receives", "On", "Index"].map((t) => h("th", { text: t })))),
					h("tbody", {},
						row(h("strong", { text: "gNMI metrics" }), "Telemetry from gnmic", h("span", { class: "muted", text: "always" }),
							textField("Metrics index", ix, "metrics", "otel.indexes.metrics")),
						row(h("strong", { text: "Syslog" }), "Syslog from switches", switchField("Syslog", o, "syslog", "otel.syslog", false),
							textField("Syslog index", ix, "syslog", "otel.indexes.syslog")),
						row(h("strong", { text: "gRPC dial-out" }), "Devices that dial in to the collector",
							switchField("Dial-out", o, "dial-out", "otel.dial-out", false), h("span", { class: "muted", text: "Metrics index" })),
						row(h("strong", { text: "PAN-OS logs" }), "Firewall logs", h("span", { class: "muted", text: "with Syslog" }),
							h("div", { class: "row" },
								textField("PAN index", ix, "pan", "otel.indexes.pan"),
								textField("PAN-OS timezone", o, "pan-timezone", "otel.pan-timezone")))))),
				h("p", { class: "muted", text: "Switches and indexes apply with Deploy. Turning off Syslog also stops the PAN-OS logs." })),
			h("div", { class: "card" }, h("h3", { text: "Existing collector" }),
				h("p", { class: "muted", text: "For a collector you run yourself: the receivers and exporters for this draft." }),
				// The server renders no add-on while the collector is off: a link would give a 404.
				o.enabled
					? h("a", { class: "btn-link", href: "/api/v1/render/otel-addon.yaml", download: "otel-addon.yaml", text: "Download otel-addon.yaml" })
					: h("p", { class: "muted", text: "No add-on while the collector is off." }))));
	renderSplunkMarker();
}

// --- changes: autosave, pending changes and Deploy -----------------------------------------------------------------

// The draft saves itself: an edit schedules a save AUTOSAVE_MS later, and one save runs at a time (an edit made during
// a save starts the next one when it ends). A rejected draft keeps the page's edits; draftError says why.
const AUTOSAVE_MS = 800;
let savedDraft = ""; // the draft as the server last accepted it (JSON)
let edited = false; // an edit the save loop has not sent yet
let saveTimer = null;
let pendingSave = null; // the running save loop

// onEdit marks an edit of the settings forms and schedules the save. The Deploy page has no draft to save.
function onEdit(e) {
	if (state.draft === null || !$("settingsView").contains(e.target) || e.target.closest('[data-tab="deploy"]')) return;
	edited = true;
	clearTimeout(saveTimer);
	saveTimer = setTimeout(flushNow, AUTOSAVE_MS);
}

// flushDraft saves the edits now: a save in flight is joined, not repeated.
function flushDraft() {
	clearTimeout(saveTimer);
	saveTimer = null;
	if (!pendingSave) pendingSave = saveLoop().finally(() => { pendingSave = null; });
	return pendingSave;
}

async function saveLoop() {
	while (edited) {
		edited = false;
		const json = JSON.stringify(state.draft);
		if (json === savedDraft) continue;
		try {
			await api("PUT", "/api/v1/draft", state.draft);
			savedDraft = json;
			state.draftError = "";
		} catch (e) {
			if (!(e instanceof ApiError) || e.status !== 400) throw e;
			state.draftError = e.errors.join("; ");
		}
		await refreshChanges();
		await refreshNetBox();
	}
	renderChanges();
}

const flushNow = run(flushDraft);

document.addEventListener("input", onEdit);
document.addEventListener("change", onEdit);
document.addEventListener("click", onEdit);
window.addEventListener("beforeunload", (e) => {
	if (!state.draftError && saveTimer === null && pendingSave === null) return;
	e.preventDefault();
	e.returnValue = "";
});

// hasPending: a settings change, a secret change or an invalid draft: the history's rollback waits for it.
function hasPending() {
	return state.changes.total > 0 || state.draftError !== "";
}

// describeSection says what changed in a section, e.g. "targets: 2 added, 1 changed".
function describeSection(s) {
	const parts = [[s.added, "added"], [s.changed, "changed"], [s.removed, "removed"]]
		.filter(([n]) => n > 0)
		.map(([n, what]) => `${n} ${what}`);
	return `${s.section}: ${parts.join(", ")}`;
}

// renderDiff shows the Diff card. A long diff (more than 40 lines) starts collapsed: the summary above has the changes.
function renderDiff() {
	const diff = state.changes.diff || "";
	if (diff !== state.lastDiff) {
		state.lastDiff = diff;
		state.diffOpen = diff.split("\n").length <= 40;
	}
	$("diff").textContent = diff || "No pending changes.";
	$("diff").hidden = !state.diffOpen;
	$("diffToggle").hidden = !diff;
	$("diffToggle").textContent = state.diffOpen ? "Hide diff" : "Show diff";
	$("diffToggle").setAttribute("aria-expanded", String(state.diffOpen));
}
$("diffToggle").addEventListener("click", () => {
	state.diffOpen = !state.diffOpen;
	renderDiff();
});

// renderChanges shows the pending changes: the header pill, the count on the Deploy menu item and the Deploy page.
function renderChanges() {
	const c = state.changes;
	const secrets = c.summary.find((s) => s.section === "secrets");
	const settingsChanges = c.total - (secrets ? secrets.changed : 0);
	$("changeSummary").replaceChildren(...c.summary.map((s) => h("li", { text: describeSection(s) })));
	renderDiff();
	$("deployBtn").disabled = c.total === 0 || state.draftError !== "";
	$("discardBtn").disabled = settingsChanges === 0 && state.draftError === "";
	$("deployCount").hidden = c.total === 0;
	$("deployCount").textContent = c.total;
	renderSyncState();
	renderRestart();
	const pill = $("pendingPill");
	pill.hidden = state.user === "" || !hasPending();
	if (state.draftError) {
		pill.className = "pending-pill error";
		pill.textContent = "Draft invalid: " + state.draftError;
		pill.title = state.draftError;
	} else {
		pill.className = "pending-pill warn";
		pill.textContent = `● ${c.total} pending ${c.total === 1 ? "change" : "changes"}`;
		pill.title = "Show the pending changes";
	}
	renderHistory();
}

// renderRestart shows the podman restart: the host restarts the containers after a deploy (restartPending is the time the
// request was written). It polls every 5 s until the marker is gone and warns after 2 minutes. Kubernetes never sends it.
let restartTimer = null;
function renderRestart() {
	const since = state.changes.restartPending;
	const note = $("restartNote");
	note.hidden = !since;
	if (!since) {
		clearTimeout(restartTimer);
		restartTimer = null;
		return;
	}
	const minutes = (Date.now() - Date.parse(since)) / 60000;
	note.textContent = minutes > 2
		? "Restart pending for more than 2 min: check mdt-apply.service on the host."
		: "Deployed, waiting for restart.";
	if (!restartTimer) {
		restartTimer = setTimeout(async () => {
			restartTimer = null;
			await refreshChanges();
			renderChanges();
		}, 5000);
	}
}

const deployNow = run(async () => {
	await putDraft();
	const entry = await api("POST", "/api/v1/apply");
	await loadDraft();
	await refreshStatus();
	await refreshChanges();
	renderAll();
	setStatus("deployed: " + entry.summary);
});
$("deployBtn").addEventListener("click", deployNow);

// discardNow drops the settings draft. Pending secret changes stay: they are written already.
const discardNow = run(async () => {
	edited = false;
	clearTimeout(saveTimer);
	saveTimer = null;
	if (pendingSave) await pendingSave.catch(() => {});
	await api("DELETE", "/api/v1/draft");
	await loadDraft();
	await refreshStatus();
	renderAll();
	setStatus("changes discarded");
});
$("discardBtn").addEventListener("click", discardNow);


// --- history -------------------------------------------------------------------------------------------------------

function renderHistory() {
	const body = $("historyBody");
	body.replaceChildren(...state.history.map((e) => listRow("deploy", String(e.id), [e.id, new Date(e.time).toLocaleString(), e.who, e.summary])));
	if (!state.history.length) body.append(emptyRow(5, "No history yet."));
	if (drawer && drawer.tab === "deploy") refreshDrawer(); // the version drawer: its Rollback waits for pending changes
}

// versionDrawer is the drawer of a history entry: its facts and Rollback, which applies that version again as a new entry.
// Rollback waits while changes are pending.
function versionDrawer(id) {
	const e = state.history.find((x) => String(x.id) === id);
	if (!e) return null;
	const pending = hasPending();
	return {
		title: `Version ${e.id}`,
		readonly: true,
		value: {},
		render: () => [
			h("dl", { class: "detail" },
				h("dt", { text: "Time" }), h("dd", { text: new Date(e.time).toLocaleString() }),
				h("dt", { text: "Who" }), h("dd", { text: e.who }),
				h("dt", { text: "Summary" }), h("dd", { text: e.summary })),
			h("p", { class: "muted", text: pending ? "Deploy or discard pending changes first." : "" }),
			h("div", { class: "row" }, h("button", { type: "button", id: "rollbackBtn", text: "Rollback", disabled: pending, onclick: run(async () => {
				await api("POST", "/api/v1/rollback/" + e.id);
				await refreshStatus();
				renderAll();
				setStatus(`rolled back to version ${e.id}`);
			}) })),
		],
	};
}

// --- wizard --------------------------------------------------------------------------------------------------------

const wizardSteps = ["HEC endpoint and token", "Credentials of the platform defaults", "Review the changes", "Deploy"];

// wizardNeeded: the history has no entry from an admin apply, only the baseline the monitor writes at its start.
function wizardNeeded() {
	return !state.wizardSkipped && state.history.every((e) => e.who === "mdt");
}

function renderWizard() {
	const box = $("wizard");
	box.hidden = !wizardNeeded();
	if (box.hidden) return;
	const step = state.wizardStep;
	const o = state.draft.otel;
	let content;
	if (step === 0) {
		content = [textField("HEC endpoint", o, "hec-endpoint", "otel.hec-endpoint"),
			tokenRow("HEC token", "/api/v1/otel/token", "tokenSet", "HEC token saved; it takes effect with the next Deploy", () => { renderOtel(); renderWizard(); })];
	} else if (step === 1) {
		const used = [...new Set(Object.values(state.draft["platform-defaults"]).map((d) => d.credentials))].sort();
		content = used.length ? used.map((n) => credentialValues(n)) : [h("p", { text: "No platform default has a credential set." })];
	} else if (step === 2) {
		content = [h("pre", { text: state.changes.diff || "No pending changes." })];
	} else {
		content = [h("p", { text: "Deploy applies the draft and the stored values to the collectors." }),
			h("button", { type: "button", class: "primary", text: "Deploy", onclick: deployNow })];
	}
	box.replaceChildren(
		h("h2", { text: `First-run setup: step ${step + 1} of ${wizardSteps.length}, ${wizardSteps[step]}` }),
		...content,
		h("div", { class: "row" },
			h("button", { type: "button", text: "Back", disabled: step === 0, onclick: () => { state.wizardStep--; renderWizard(); } }),
			step < wizardSteps.length - 1 ? h("button", { type: "button", text: "Next", onclick: run(async () => {
				if (step < 2) await putDraft(); // the review and the Deploy work on the saved draft
				state.wizardStep++;
				renderWizard();
			}) }) : null,
			h("button", { type: "button", text: "Skip", onclick: () => { state.wizardSkipped = true; renderWizard(); } })));
}

// --- start ---------------------------------------------------------------------------------------------------------

// setNavCollapsed turns the sidebar into the icon rail (or back); the state is kept in localStorage.
function setNavCollapsed(collapsed) {
	$("app").classList.toggle("nav-collapsed", collapsed);
	const label = collapsed ? "Expand sidebar" : "Collapse sidebar";
	$("navToggle").setAttribute("aria-expanded", String(!collapsed));
	$("navToggle").setAttribute("aria-label", label);
	$("navToggle").title = label;
}

$("navToggle").addEventListener("click", () => {
	const collapsed = !$("app").classList.contains("nav-collapsed");
	setNavCollapsed(collapsed);
	try {
		localStorage.setItem("mdt-nav-collapsed", collapsed ? "1" : "0");
	} catch (e) {
		// storage is off: the sidebar state lasts for this page only
	}
});

try {
	setNavCollapsed(localStorage.getItem("mdt-nav-collapsed") === "1");
} catch (e) {
	setNavCollapsed(false);
}

window.addEventListener("hashchange", route);
route();
run(async () => {
	if (await refreshMe()) await loadAll();
})();
