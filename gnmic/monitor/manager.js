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
	selected: new Set(), // target names selected in the matrix
	matrixPlatform: "",
	matrixSite: "",
	matrixSource: "",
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
const SETTINGS_TABS = ["profiles", "credentials", "sites", "targets", "netbox", "matrix", "defaults", "otel", "deploy"];

// PAGE_INFO: the page title and the one-line subtitle of each tab, in the header.
const PAGE_INFO = {
	overview: ["Overview", "Pipeline health"],
	system: ["System", "Hosts and containers"],
	metrics: ["Metrics", "Prometheus series from gnmic"],
	profiles: ["Subscription profiles", "What each platform subscribes to"],
	credentials: ["Credential sets", "Write-only secrets for the targets"],
	sites: ["Sites", "Telemetry sites of the targets"],
	targets: ["Targets", "Devices mdt subscribes to"],
	netbox: ["NetBox", "Device import from NetBox"],
	matrix: ["Matrix", "Profile, credential set and site per target"],
	defaults: ["Platform defaults", "What a new target of a platform gets"],
	otel: ["OpenTelemetry and Splunk", "Exporters, receivers and the HEC output"],
	deploy: ["Deploy", "Pending changes, the history and rollback"],
};

// route shows the tab named in the hash (#metrics?filters for the metrics tab): its menu item, its panel, and the status
// or settings part of the page. A settings tab needs a login. Without manager mode there are no settings: the tab is overview.
function route() {
	if (edited) flushNow();
	const [name, qs] = location.hash.slice(1).split("?");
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
	$("loginBtn").hidden = !manager || loggedIn;
	$("loginForm").hidden = !(manager && !loggedIn && (state.loginWanted || settings));
	$("passwordForm").hidden = !(loggedIn && state.mustChange);
	$("whoami").hidden = !loggedIn;
	$("whoami").textContent = loggedIn ? state.user + " ·" : "";
	$("logoutBtn").hidden = !loggedIn;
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
	renderMatrix();
	renderDefaults();
	renderOtel();
	renderChanges();
}

// --- add popups ----------------------------------------------------------------------------------------------------

function errorText(e) {
	return e instanceof ApiError ? e.errors.join("; ") : String(e.message || e);
}

// addPopup wires an Add button to its popup. The button resets the popup and runs prepare (it fills the selects),
// then shows it. Add runs submit: a throw keeps the popup open with the error; a return closes it. Cancel and Escape
// close it without a change.
function addPopup(buttonId, dialogId, submit, prepare = () => {}) {
	const dialog = $(dialogId);
	const form = dialog.querySelector("form");
	const err = dialog.querySelector(".dialog-error");
	const fail = (msg) => {
		err.textContent = msg;
		err.hidden = !msg;
	};
	$(buttonId).addEventListener("click", () => {
		form.reset();
		fail("");
		prepare();
		dialog.showModal();
		form.querySelector("input, select").focus();
	});
	dialog.querySelector("[data-cancel]").addEventListener("click", () => dialog.close());
	let busy = false; // a second Enter while the add runs would add twice
	form.addEventListener("submit", async (e) => {
		e.preventDefault();
		if (busy) return;
		busy = true;
		fail("");
		try {
			await submit();
			form.reset();
			dialog.close();
		} catch (x) {
			fail(errorText(x));
		} finally {
			busy = false;
		}
	});
}

// addToDraft adds to the draft and saves it now. A draft the server rejects is undone, so the popup shows why and
// the draft is as it was.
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

// --- subscription profiles -----------------------------------------------------------------------------------------

function renderProfiles() {
	const root = $("profiles");
	const subs = Object.fromEntries(state.catalog.subscriptions.map((s) => [s.name, s]));
	const names = Object.keys(profiles()).sort();
	root.replaceChildren(...names.map((n) => profileCard(n, profiles()[n], subs)));
	if (!names.length) root.append(h("p", { class: "muted", text: "No subscription profile yet." }));
}

// profileCard is one profile: name, platform, the subscriptions of the platform as checkboxes, and delete.
function profileCard(name, p, subs) {
	const cp = platformOf(p.platform);
	const nameIn = h("input", { type: "text", value: name, "aria-label": "name of the profile" });
	nameIn.addEventListener("change", run(revertOnError(nameIn, name, () => renameProfile(name, nameIn.value.trim()))));
	const boxes = cp ? cp.subscriptions.map((sn) => {
		const s = subs[sn] || {};
		const box = h("input", { type: "checkbox", checked: p.subscriptions.includes(sn) });
		box.addEventListener("change", () => {
			p.subscriptions = cp.subscriptions.filter((n) => (n === sn ? box.checked : p.subscriptions.includes(n)));
		});
		// The technical name stays as a tooltip: it is the subscription label in Splunk and the gnmic config.
		return h("label", { class: "sub", title: sn }, box, " " + (s.title || sn),
			h("span", { class: "desc", text: `${s.description || ""} · every ${s.interval || "?"}` }));
	}) : [];
	const del = h("button", { type: "button", text: "Delete profile", onclick: run(async () => {
		const users = profileUsers(name);
		if (users.length) throw new ApiError(409, [`subscription-profiles.${name}: used by ${users.join(", ")}: give them another profile first`]);
		delete profiles()[name];
		renderAll();
		setStatus(`profile ${name} deleted in the draft`);
	}) });
	return h("div", { class: "card", "data-field": "subscription-profiles." + name },
		h("div", { class: "row" }, h("span", { text: "Name " }), nameIn,
			h("span", { text: "Platform " }), select("platform of " + name, platformNames().map((x) => [x, x]), p.platform, (v) => {
				p.platform = v;
				p.subscriptions = (platformOf(v) || { subscriptions: [] }).subscriptions.filter((n) => p.subscriptions.includes(n));
				renderAll();
			}),
			h("span", { class: "muted", text: `${profilesFor(p.platform).length} profiles on ${p.platform}` }), del),
		h("div", { "data-field": `subscription-profiles.${name}.subscriptions` }, boxes));
}

async function renameProfile(oldName, newName) {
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
	renderAll();
}

addPopup("addProfileBtn", "profileDialog", () => {
	const name = $("profileName").value.trim();
	const platform = $("profilePlatform").value;
	if (!profileNameRe.test(name) || name in profiles()) {
		throw new ApiError(400, [`subscription-profiles.${name || "new"}: name must be lower case letters, digits, _ or -, and free`]);
	}
	const subscriptions = platformOf(platform).subscriptions.filter((sn) => subInfo(sn).default);
	return addToDraft(() => { state.draft["subscription-profiles"][name] = { platform, subscriptions }; });
}, () => $("profilePlatform").replaceChildren(...platformNames().map((p) => h("option", { value: p, text: p }))));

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
	renderAll();
}

// credentialCard is one set: name, prefix, status, the write-only username and password, and delete.
function credentialCard(name) {
	const prefix = state.draft["credential-sets"][name];
	const entry = state.creds.find((c) => c.name === name);
	const user = h("input", { type: "text", placeholder: "username", autocomplete: "off", "aria-label": "username of " + name });
	const pass = h("input", { type: "password", placeholder: "password", autocomplete: "new-password", "aria-label": "password of " + name });
	const nameIn = h("input", { type: "text", value: name, "aria-label": "name of the set" });
	nameIn.addEventListener("change", run(revertOnError(nameIn, name, () => renameSet(name, nameIn.value.trim()))));
	const save = h("button", { type: "button", text: "Save values", onclick: run(async () => {
		await putDraft();
		await saveValues(name, user.value, pass.value);
		user.value = "";
		pass.value = "";
		renderCredentials();
	}) });
	const del = h("button", { type: "button", text: "Delete set", onclick: run(async () => {
		const users = setUsers(name);
		if (users.length) throw new ApiError(409, [`credential-sets.${name}: used by ${users.join(", ")}: give them another set first`]);
		// The server must not reference the set when its values go: save the draft, delete the values (404 when
		// there are none), then save the draft without the set.
		await putDraft();
		try {
			await api("DELETE", "/api/v1/credentials/" + encodeURIComponent(name));
		} catch (e) {
			if (!(e instanceof ApiError && e.status === 404)) throw e;
		}
		delete state.draft["credential-sets"][name];
		await putDraft();
		await refreshStatus();
		renderAll();
		setStatus(`set ${name} removed; the values go with the next Deploy`);
	}) });
	return h("div", { class: "card", "data-field": "credential-sets." + name },
		h("div", { class: "row" }, h("span", { text: "Name " }), nameIn, h("span", { class: "muted", text: "prefix " + prefix }),
			h("span", { text: entry && entry.set ? "set" : "not set", class: entry && entry.set ? "status" : "muted" })),
		h("div", { class: "row" }, user, pass, save, del));
}

function renderCredentials() {
	const root = $("credentials");
	const names = sets();
	root.replaceChildren(...names.map(credentialCard));
	if (!names.length) root.append(h("p", { class: "muted", text: "No credential set yet." }));
}

// saveValues writes the write-only values of a set. The draft must be saved first: the server keeps values only for
// a set it knows.
async function saveValues(name, username, password) {
	await api("PUT", "/api/v1/credentials/" + encodeURIComponent(name), { username, password });
	setStatus(`values saved for ${name}; they take effect with the next Deploy`);
	await refreshStatus();
}

addPopup("addSetBtn", "setDialog", async () => {
	const name = $("setName").value.trim();
	const user = $("setUser").value;
	const pass = $("setPass").value;
	if (!setNameRe.test(name) || name in state.draft["credential-sets"]) {
		throw new ApiError(400, [`credential-sets.${name || "new"}: name must start with a letter, then letters, digits, _ or -, and be free`]);
	}
	if ((user === "") !== (pass === "")) {
		throw new ApiError(400, [`credential-sets.${name}: give a username and a password together, or neither`]);
	}
	await addToDraft(() => { state.draft["credential-sets"][name] = derivePrefix(name); });
	if (user === "") return;
	try {
		await saveValues(name, user, pass);
	} catch (e) {
		renderAll();
		throw new Error(`${name} is added, but its values are not saved: ${errorText(e)}`);
	}
	renderAll();
});

// --- sites ---------------------------------------------------------------------------------------------------------

function renderSites() {
	const root = $("sites");
	const names = Object.keys(sitesOf()).sort();
	root.replaceChildren(...names.map((n) => siteCard(n, sitesOf()[n])));
	if (!names.length) root.append(h("p", { class: "muted", text: "No site yet." }));
}

function siteCard(name, site) {
	const nameIn = h("input", { type: "text", value: name, "aria-label": "name of the site" });
	nameIn.addEventListener("change", run(revertOnError(nameIn, name, async () => {
		const to = nameIn.value.trim();
		if (to === name) return;
		const err = renameError(`sites.${name}`, to, siteNameRe, "start with a lower-case letter or digit, then lower-case letters, digits or -", to in sitesOf());
		if (err) throw new ApiError(400, [err]);
		sitesOf()[to] = site;
		delete sitesOf()[name];
		for (const t of state.draft.targets) {
			if (t.site === name) t.site = to;
		}
		for (const a of Object.values(assignments())) {
			if (a.site === name) a.site = to;
		}
		renderAll();
	})));
	const desc = h("input", { type: "text", value: site.description || "", placeholder: "description", "aria-label": "description of " + name });
	desc.addEventListener("input", () => { site.description = desc.value; });
	const del = h("button", { type: "button", text: "Delete site", onclick: run(async () => {
		const users = siteUsers(name);
		if (users.length) throw new ApiError(409, [`sites.${name}: used by ${users.join(", ")}: give them another site first`]);
		delete sitesOf()[name];
		renderAll();
	}) });
	return h("div", { class: "card", "data-field": "sites." + name },
		h("div", { class: "row" }, h("span", { text: "Name " }), nameIn, h("span", { text: "Description " }), desc, del));
}

addPopup("addSiteBtn", "siteDialog", () => {
	const name = $("siteName").value.trim();
	const description = $("siteDescription").value.trim();
	if (!siteNameRe.test(name) || name in sitesOf()) {
		throw new ApiError(400, [`sites.${name || "new"}: name must be lower case letters, digits and dashes, and free`]);
	}
	return addToDraft(() => { state.draft.sites[name] = { description }; });
});

// --- targets -------------------------------------------------------------------------------------------------------

// allTargets are the manual targets of the draft and the NetBox devices the import resolved (read-only, with their
// effective values). A NetBox device whose name a manual target has is left out, as the server does.
function allTargets() {
	const manual = state.draft.targets.map((t) => ({ source: "manual", t }));
	const names = new Set(state.draft.targets.map((t) => t.name));
	const netbox = state.netbox.targets.filter((t) => !names.has(t.name)).map((t) => ({ source: "NetBox", t }));
	return [...manual, ...netbox];
}

function renderTargets() {
	const body = $("targetsBody");
	const rows = allTargets();
	body.replaceChildren(...rows.map((e, i) => (e.source === "manual" ? targetRow(e.t, i) : netboxTargetRow(e.t))));
	if (!rows.length) body.append(h("tr", {}, h("td", { colspan: 8, class: "muted", text: "No target yet." })));
}

// probeText is the short text of a failed probe; the raw error goes into the tooltip.
function probeText(r, t) {
	if (r.code === "DeadlineExceeded" || r.code === "Unavailable") return `no answer from ${t.address}:${t.port} within 10 s`;
	if (r.code === "Unauthenticated") return `login failed (credential set ${t.credentials})`;
	return r.error;
}

// probeCell is the Test connection button of a target and the line its result is written to.
function probeCell(t) {
	const result = h("span", { class: "muted" });
	const test = h("button", { type: "button", text: "Test connection", onclick: run(async () => {
		result.className = "muted";
		result.textContent = "testing…";
		result.title = "";
		const r = await api("POST", "/api/v1/targets/test", { address: t.address, port: t.port, platform: t.platform, credentials: t.credentials });
		result.className = r.ok ? "test-result ok" : "test-result fail";
		result.textContent = r.ok ? `ok: gNMI ${r.gnmiVersion || "?"}, ${r.models} models` : `failed: ${probeText(r, t)}`;
		result.title = r.ok ? "" : r.error;
	}) });
	return h("div", { class: "row" }, test, result);
}

// targetRow is one manual target. Changing the platform moves the port and the profile with it when they were the old
// platform's defaults.
function targetRow(t, i) {
	const nameIn = h("input", { type: "text", value: t.name, "aria-label": "name of target " + (i + 1) });
	nameIn.addEventListener("change", run(revertOnError(nameIn, t.name, async () => {
		const to = nameIn.value.trim();
		if (!hostNameRe.test(to) || state.draft.targets.some((x, j) => j !== i && x.name === to)) {
			throw new ApiError(400, [`targets[${i}].name: ${to || "name is required"} must be a free lower case host name`]);
		}
		state.selected.delete(t.name);
		t.name = to;
		renderAll();
	})));
	const addr = h("input", { type: "text", value: t.address, "aria-label": "address of " + t.name });
	addr.addEventListener("input", () => { t.address = addr.value.trim(); });
	const port = h("input", { type: "text", value: t.port, "aria-label": "port of " + t.name, size: 6 });
	port.addEventListener("input", () => { t.port = parseInt(port.value, 10) || 0; });
	const remove = h("button", { type: "button", text: "Remove", onclick: () => {
		state.selected.delete(t.name);
		state.draft.targets.splice(i, 1);
		renderAll();
	} });
	return h("tr", { "data-field": "targets" },
		h("td", {}, nameIn),
		h("td", {}, addr),
		h("td", {}, select("platform of " + t.name, platformNames().map((p) => [p, p]), t.platform, (v) => {
			const old = platformOf(t.platform);
			const cp = platformOf(v);
			if (old && cp && t.port === old.port) t.port = cp.port;
			t.platform = v;
			if (!profilesFor(v).includes(t.profile)) {
				const d = state.draft["platform-defaults"][v];
				t.profile = d ? d.profile : "";
			}
			renderAll();
		})),
		h("td", {}, port),
		h("td", { text: t.site || "(hostname)" }),
		h("td", { text: "manual" }),
		h("td", {}, probeCell(t)),
		h("td", {}, remove));
}

// netboxTargetRow is a device from NetBox: read-only here (its profile, credential set and site are set in the matrix).
function netboxTargetRow(t) {
	return h("tr", { "data-field": "netbox" },
		h("td", { text: t.name }),
		h("td", { text: t.address }),
		h("td", { text: t.platform }),
		h("td", { text: t.port }),
		h("td", { text: t.site || "(hostname)" }),
		h("td", { text: "NetBox" }),
		h("td", {}, probeCell(t)),
		h("td", {}));
}

// The target popup: the port, profile and credential set follow the platform's defaults until the user types a port.
let targetPortTyped = false;
$("targetPort").addEventListener("input", () => { targetPortTyped = true; });
$("targetPlatform").addEventListener("change", () => fillTargetDefaults());

function prepareTargetPopup() {
	targetPortTyped = false;
	$("targetPlatform").replaceChildren(...platformNames().map((p) => h("option", { value: p, text: p })));
	$("targetSite").replaceChildren(h("option", { value: "", text: "(hostname)" }),
		...Object.keys(sitesOf()).sort().map((s) => h("option", { value: s, text: s })));
	$("targetCredentials").replaceChildren(...sets().map((s) => h("option", { value: s, text: s })));
	fillTargetDefaults();
}

function fillTargetDefaults() {
	const platform = $("targetPlatform").value;
	const cp = platformOf(platform);
	const d = state.draft["platform-defaults"][platform] || {};
	if (cp && !targetPortTyped) $("targetPort").value = cp.port;
	$("targetProfile").replaceChildren(...profilesFor(platform).map((n) => h("option", { value: n, text: n })));
	$("targetProfile").value = d.profile || "";
	$("targetCredentials").value = d.credentials || "";
}

addPopup("addTargetBtn", "targetDialog", () => {
	const name = $("targetName").value.trim();
	const address = $("targetAddress").value.trim();
	const platform = $("targetPlatform").value;
	const profile = $("targetProfile").value;
	const credentials = $("targetCredentials").value;
	if (!hostNameRe.test(name) || state.draft.targets.some((t) => t.name === name)) {
		throw new ApiError(400, [`targets[new].name: ${name || "name is required"} must be a free lower case host name`]);
	}
	if (!address) throw new ApiError(400, ["targets[new].address: required"]);
	if (!profile) throw new ApiError(400, [`targets[new].profile: required; no subscription profile of ${platform}`]);
	if (!credentials) throw new ApiError(400, ["targets[new].credentials: required"]);
	const port = parseInt($("targetPort").value, 10) || 0;
	const site = $("targetSite").value;
	return addToDraft(() => {
		state.draft.targets.push({ name, address, port, platform, profile, credentials, site });
	});
}, prepareTargetPopup);

// --- netbox --------------------------------------------------------------------------------------------------------

// syncText is the line under Sync now: the last import, or its error with the devices kept.
function syncText() {
	const n = state.netbox;
	if (!n.enabled) return "NetBox is off in the draft.";
	if (n.error) return `error: ${n.error}; keeping ${n.targets.length} devices (last sync ${new Date(n.fetchedAt).toLocaleString()})`;
	if (!n.fetchedAt || n.fetchedAt.startsWith("0001")) return "never imported";
	return `${n.targets.length} devices, ${n.skipped} skipped, last sync ${new Date(n.fetchedAt).toLocaleString()}`;
}

function renderNetBox() {
	const n = state.draft["target-source"].netbox;
	const tokenInput = h("input", { type: "password", autocomplete: "new-password", "aria-label": "NetBox API token" });
	const saveToken = h("button", { type: "button", text: "Save token", onclick: run(async () => {
		await api("PUT", "/api/v1/netbox/token", { token: tokenInput.value });
		tokenInput.value = "";
		state.netboxToken = (await api("GET", "/api/v1/netbox/token")).set;
		setStatus("NetBox token saved; Sync now uses it");
		renderNetBox();
	}) });
	const sync = h("button", { type: "button", text: "Sync now", onclick: run(async () => {
		state.netbox = await api("POST", "/api/v1/netbox/sync");
		renderAll();
		setStatus("NetBox import done");
	}) });
	$("netbox").replaceChildren(
		h("div", { class: "row" },
			boolField("Enabled", n, "enabled", "target-source.netbox.enabled"),
			boolField("Skip TLS verify", n, "skip-verify", "target-source.netbox.skip-verify")),
		h("div", { class: "row" },
			textField("URL", n, "url", "target-source.netbox.url"),
			textField("Filter", n, "filter", "target-source.netbox.filter")),
		h("div", { class: "row" }, h("span", { text: "API token " }), tokenInput, saveToken,
			h("span", { class: state.netboxToken ? "status" : "muted", text: state.netboxToken ? "set" : "not set" })),
		h("div", { class: "row" }, sync, h("span", { class: "muted", text: syncText() })),
		state.netbox.warnings.map((w) => h("div", { class: "field-error", text: w })),
		h("p", { class: "muted", text: "Enabled, URL, skip-verify and the filter take effect with Deploy. Sync now imports with the applied settings. Devices come and go with NetBox and need no Deploy; a device's profile, credential set and site are set in the matrix." }));
}

// --- matrix --------------------------------------------------------------------------------------------------------

// matrixEntries are the rows the filters show: platform, site and source.
function matrixEntries() {
	return allTargets().filter(({ source, t }) => (!state.matrixPlatform || t.platform === state.matrixPlatform)
		&& (!state.matrixSite || (state.matrixSite === NONE ? !t.site : t.site === state.matrixSite))
		&& (!state.matrixSource || state.matrixSource === source));
}

function renderMatrix() {
	const platformOpts = [["", "all platforms"], ...platformNames().map((p) => [p, p])];
	const siteOpts = [["", "all sites"], [NONE, "(hostname)"], ...Object.keys(sitesOf()).sort().map((s) => [s, s])];
	const sourceOpts = [["", "all sources"], ["manual", "manual"], ["NetBox", "NetBox"]];
	$("matrixPlatform").replaceChildren(...platformOpts.map(([v, t]) => h("option", { value: v, text: t, selected: v === state.matrixPlatform })));
	$("matrixSite").replaceChildren(...siteOpts.map(([v, t]) => h("option", { value: v, text: t, selected: v === state.matrixSite })));
	$("matrixSource").replaceChildren(...sourceOpts.map(([v, t]) => h("option", { value: v, text: t, selected: v === state.matrixSource })));
	$("matrixPlatform").onchange = (e) => { state.matrixPlatform = e.target.value; renderMatrix(); };
	$("matrixSite").onchange = (e) => { state.matrixSite = e.target.value; renderMatrix(); };
	$("matrixSource").onchange = (e) => { state.matrixSource = e.target.value; renderMatrix(); };

	const rows = matrixEntries();
	const body = $("matrixBody");
	body.replaceChildren(...rows.map((e) => matrixRow(e)));
	if (!rows.length) body.append(h("tr", {}, h("td", { colspan: 7, class: "muted", text: "No target matches the filters." })));
	const all = $("matrixAll");
	all.checked = rows.length > 0 && rows.every((e) => state.selected.has(e.t.name));
	all.onchange = () => {
		for (const e of rows) {
			if (all.checked) state.selected.add(e.t.name);
			else state.selected.delete(e.t.name);
		}
		renderMatrix();
	};
	$("matrixCount").textContent = `${rows.length} shown, ${state.selected.size} selected`;
	renderBulk();
}

// assignNetBox saves the matrix choice of a NetBox device as its netbox-assignments entry (in the draft).
function assignNetBox(t) {
	state.draft["netbox-assignments"][t.name] = { profile: t.profile, credentials: t.credentials, ...(t.site ? { site: t.site } : {}) };
}

// matrixRow is one target. A NetBox device's change is saved as its assignment; a manual target is its draft object.
function matrixRow({ source, t }) {
	const box = h("input", { type: "checkbox", checked: state.selected.has(t.name), "aria-label": "select " + t.name });
	box.addEventListener("change", () => {
		if (box.checked) state.selected.add(t.name);
		else state.selected.delete(t.name);
		renderMatrix();
	});
	const save = (fn) => (v) => {
		fn(v);
		if (source === "NetBox") assignNetBox(t);
	};
	const profileOpts = profilesFor(t.platform).map((p) => [p, p]);
	const siteOpts = [["", "(hostname)"], ...Object.keys(sitesOf()).sort().map((s) => [s, s])];
	return h("tr", { "data-field": source === "NetBox" ? "netbox" : "targets" },
		h("td", {}, box),
		h("td", { text: t.name }),
		h("td", { text: t.platform }),
		h("td", {}, profileOpts.length ? select("profile of " + t.name, profileOpts, t.profile, save((v) => { t.profile = v; })) : h("span", { class: "muted", text: "no profile for " + t.platform })),
		h("td", {}, select("credential set of " + t.name, sets().map((s) => [s, s]), t.credentials, save((v) => { t.credentials = v; }))),
		h("td", {}, select("site of " + t.name, siteOpts, t.site || "", save((v) => { t.site = v; }))),
		h("td", { text: source }));
}

// renderBulk fills the bulk choices: every profile (with its platform), every set, every site.
function renderBulk() {
	const profOpts = [[KEEP, "keep"], ...Object.keys(profiles()).sort().map((p) => [p, `${p} (${profiles()[p].platform})`])];
	const setOpts = [[KEEP, "keep"], ...sets().map((s) => [s, s])];
	const siteOpts = [[KEEP, "keep"], [NONE, "(hostname)"], ...Object.keys(sitesOf()).sort().map((s) => [s, s])];
	$("bulkProfile").replaceChildren(...profOpts.map(([v, t]) => h("option", { value: v, text: t })));
	$("bulkCredentials").replaceChildren(...setOpts.map(([v, t]) => h("option", { value: v, text: t })));
	$("bulkSite").replaceChildren(...siteOpts.map(([v, t]) => h("option", { value: v, text: t })));
}

$("bulkApplyBtn").addEventListener("click", run(async () => {
	const pr = $("bulkProfile").value;
	const cr = $("bulkCredentials").value;
	const si = $("bulkSite").value;
	if (!state.selected.size) throw new ApiError(400, ["matrix: no target selected"]);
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
	const root = $("defaults");
	root.replaceChildren(...platformNames().map((platform) => {
		const d = state.draft["platform-defaults"][platform] || { profile: "", credentials: "" };
		const profOpts = profilesFor(platform).map((p) => [p, p]);
		const change = (field) => (v) => {
			const cur = state.draft["platform-defaults"][platform] || { profile: "", credentials: "" };
			cur[field] = v;
			state.draft["platform-defaults"][platform] = cur;
		};
		return h("div", { class: "card", "data-field": "platform-defaults." + platform },
			h("div", { class: "row" }, h("span", { text: platform + " " }),
				h("span", { class: "muted", text: "profile " }),
				profOpts.length ? select("default profile of " + platform, profOpts, d.profile, change("profile"))
					: h("span", { class: "muted", text: "no profile for " + platform + " yet" }),
				h("span", { class: "muted", text: "credential set " }),
				select("default credential set of " + platform, sets().map((s) => [s, s]), d.credentials, change("credentials"))));
	}));
}

// --- otel ----------------------------------------------------------------------------------------------------------

function boolField(label, obj, key, field) {
	const box = h("input", { type: "checkbox", checked: !!obj[key] });
	box.addEventListener("change", () => { obj[key] = box.checked; });
	return h("label", { class: "check", "data-field": field }, box, label);
}

function textField(label, obj, key, field) {
	const input = h("input", { type: "text", value: obj[key] || "", "aria-label": label });
	input.addEventListener("input", () => { obj[key] = input.value; });
	return h("label", { "data-field": field }, label + " ", input);
}

// tokenRow is the write-only HEC token: a password input and a button that stores it at once.
function tokenRow() {
	const input = h("input", { type: "password", autocomplete: "new-password", "aria-label": "HEC token" });
	const btn = h("button", { type: "button", text: "Save token", onclick: run(async () => {
		await api("PUT", "/api/v1/otel/token", { token: input.value });
		input.value = "";
		const tok = await api("GET", "/api/v1/otel/token");
		state.tokenSet = tok.set;
		setStatus("HEC token saved; it takes effect with the next Deploy");
		renderOtel();
		renderWizard();
	}) });
	return h("div", { class: "row" }, h("span", { text: "HEC token " }), input, btn,
		h("span", { class: state.tokenSet ? "status" : "muted", text: state.tokenSet ? "set" : "not set" }));
}

function renderOtel() {
	const o = state.draft.otel;
	const ix = o.indexes;
	$("otel").replaceChildren(
		h("div", { class: "row" },
			boolField("Enabled", o, "enabled", "otel.enabled"),
			boolField("Skip TLS verify", o, "skip-verify", "otel.skip-verify"),
			boolField("Syslog", o, "syslog", "otel.syslog"),
			boolField("Dial-out", o, "dial-out", "otel.dial-out")),
		h("div", { class: "row" }, textField("HEC endpoint", o, "hec-endpoint", "otel.hec-endpoint")),
		h("div", { class: "row" },
			textField("Metrics index", ix, "metrics", "otel.indexes.metrics"),
			textField("Syslog index", ix, "syslog", "otel.indexes.syslog"),
			textField("PAN index", ix, "pan", "otel.indexes.pan")),
		h("div", { class: "row" }, textField("PAN-OS timezone", o, "pan-timezone", "otel.pan-timezone")),
		tokenRow(),
		h("p", { class: "muted", text: "The HEC endpoint and the indexes apply with Deploy. The token is write-only." }),
		h("a", { href: "/api/v1/render/otel-addon.yaml", text: "Download otel-addon.yaml for an existing collector (rendered from the saved draft)" }));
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

// renderChanges shows the pending changes: the header pill, the count on the Deploy menu item and the Deploy page.
function renderChanges() {
	const c = state.changes;
	const secrets = c.summary.find((s) => s.section === "secrets");
	const settingsChanges = c.total - (secrets ? secrets.changed : 0);
	$("changeSummary").replaceChildren(...c.summary.map((s) => h("li", { text: describeSection(s) })));
	$("diff").textContent = c.diff || "No pending changes.";
	$("deployBtn").disabled = c.total === 0 || state.draftError !== "";
	$("discardBtn").disabled = settingsChanges === 0 && state.draftError === "";
	$("deployCount").hidden = c.total === 0;
	$("deployCount").textContent = c.total;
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

const deployNow = run(async () => {
	await putDraft();
	const entry = await api("POST", "/api/v1/apply");
	await loadDraft();
	await refreshStatus();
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
	const pending = hasPending();
	body.replaceChildren(...state.history.map((e) => h("tr", {},
		h("td", { text: e.id }),
		h("td", { text: new Date(e.time).toLocaleString() }),
		h("td", { text: e.who }),
		h("td", { text: e.summary }),
		h("td", {}, h("button", { type: "button", text: "Rollback", disabled: pending,
			title: pending ? "Deploy or discard pending changes first" : null, onclick: run(async () => {
			await api("POST", "/api/v1/rollback/" + e.id);
			await refreshStatus();
			renderAll();
			setStatus(`rolled back to version ${e.id}`);
		}) })))));
	if (!state.history.length) body.append(h("tr", {}, h("td", { colspan: 5, text: "No history yet." })));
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
		content = [textField("HEC endpoint", o, "hec-endpoint", "otel.hec-endpoint"), tokenRow()];
	} else if (step === 1) {
		const used = [...new Set(Object.values(state.draft["platform-defaults"]).map((d) => d.credentials))].sort();
		content = used.length ? used.map((n) => credentialCard(n)) : [h("p", { text: "No platform default has a credential set." })];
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
