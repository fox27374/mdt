// The manager page (ADR 0001, phase 3b): forms on the draft, the diff, Apply, history and the write-only values.
// The draft is edited as JSON (GET /api/v1/draft?format=json); the API takes it back as JSON too. Secret values go
// straight to their endpoints and are never kept in this page after the request.
"use strict";

const state = {
	catalog: { subscriptions: [], profiles: [] },
	draft: null,
	creds: [], // [{name, set}] from GET /api/v1/credentials
	tokenSet: false,
	history: [],
	diff: "",
	user: "",
	mustChange: false,
	wizardSkipped: false,
	wizardStep: 0,
};

const $ = (id) => document.getElementById(id);

// h builds an element: props are attributes, boolean properties (checked, disabled, hidden) or text; children are
// nodes or strings.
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

// --- login ---------------------------------------------------------------------------------------------------------

function renderAuth() {
	const loggedIn = state.user !== "";
	$("whoami").hidden = !loggedIn;
	$("whoami").textContent = loggedIn ? state.user + " ·" : "";
	$("logoutBtn").hidden = !loggedIn;
	$("loginForm").hidden = loggedIn;
	$("passwordForm").hidden = !(loggedIn && state.mustChange);
	$("main").hidden = !(loggedIn && !state.mustChange);
}

// refreshMe reads the login state and returns true when the page can load its data.
async function refreshMe() {
	const r = await fetch("/api/v1/me");
	state.user = "";
	state.mustChange = false;
	if (r.ok) {
		const me = await r.json();
		state.user = me.user;
		state.mustChange = me.mustChange;
	}
	renderAuth();
	return state.user !== "" && !state.mustChange;
}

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
	const body = { old: form.old.value, new: form.new.value };
	form.old.value = "";
	form.new.value = "";
	await api("POST", "/api/v1/password", body);
	if (await refreshMe()) await loadAll();
}));

$("logoutBtn").addEventListener("click", run(async () => {
	await fetch("/api/v1/logout", { method: "POST" });
	await refreshMe();
}));

// --- loading -------------------------------------------------------------------------------------------------------

async function loadAll() {
	const [catalog, draft] = await Promise.all([api("GET", "/api/v1/catalog"), api("GET", "/api/v1/draft?format=json")]);
	state.catalog = catalog;
	state.draft = draft;
	ensureShape();
	await refreshStatus();
	renderAll();
}

// refreshStatus reads what the server holds besides the draft: credential status, token status, history and diff.
async function refreshStatus() {
	const [creds, tok, hist, diff] = await Promise.all([
		api("GET", "/api/v1/credentials"),
		api("GET", "/api/v1/otel/token"),
		api("GET", "/api/v1/history"),
		api("GET", "/api/v1/diff"),
	]);
	state.creds = creds;
	state.tokenSet = tok.set;
	state.history = hist;
	state.diff = diff;
}

// ensureShape fills in the parts of the draft the forms write to. A catalog profile missing from the draft gets an
// empty subscription list, which the server refuses until a subscription is checked.
function ensureShape() {
	const d = state.draft;
	d["credential-sets"] = d["credential-sets"] || {};
	d.profiles = d.profiles || {};
	d.otel = d.otel || {};
	d.otel.indexes = d.otel.indexes || {};
	for (const p of state.catalog.profiles) {
		if (!d.profiles[p.name]) d.profiles[p.name] = { subscriptions: [], credentials: p.credentials };
	}
}

async function refreshDiff() {
	state.diff = await api("GET", "/api/v1/diff");
}

// putDraft saves the form state as the draft. Every action that depends on the server's draft calls it first.
async function putDraft() {
	await api("PUT", "/api/v1/draft", state.draft);
	await refreshDiff();
}

function renderAll() {
	renderWizard();
	renderSubscriptions();
	renderCredentials();
	renderOtel();
	renderChanges();
	renderHistory();
}

// --- subscriptions -------------------------------------------------------------------------------------------------

function renderSubscriptions() {
	const root = $("subscriptions");
	const subs = Object.fromEntries(state.catalog.subscriptions.map((s) => [s.name, s]));
	const sets = Object.keys(state.draft["credential-sets"]).sort();
	root.replaceChildren(...state.catalog.profiles.map((p) => {
		const dp = state.draft.profiles[p.name];
		const select = h("select", { "aria-label": "credential set of " + p.name, onchange: (e) => { dp.credentials = e.target.value; } },
			sets.map((s) => h("option", { value: s, text: s, selected: s === dp.credentials })));
		const group = h("div", { "data-field": `profiles.${p.name}.subscriptions` },
			p.subscriptions.map((name) => {
				const s = subs[name];
				const box = h("input", { type: "checkbox", checked: dp.subscriptions.includes(name) });
				box.addEventListener("change", () => {
					dp.subscriptions = p.subscriptions.filter((n) => (n === name ? box.checked : dp.subscriptions.includes(n)));
				});
				const dashboards = s && s.dashboards && s.dashboards.length ? "used by " + s.dashboards.join(", ") : "no dashboard";
				return h("label", { class: "sub" }, box, " " + name,
					h("span", { class: "desc", text: `${s ? s.description : ""} · every ${s ? s.interval : "?"} · ${dashboards}` }));
			}));
		return h("div", { class: "card" },
			h("h3", { text: `${p.name} (port ${p.port})` }),
			h("div", { class: "row" }, h("span", { text: "Credential set: " }), select, select.options.length ? "" : h("span", { class: "muted", text: "add a set below first" })),
			group);
	}));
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

function usedBy(name) {
	return Object.entries(state.draft.profiles).filter(([, p]) => p.credentials === name).map(([n]) => n);
}

function renameSet(oldName, newName) {
	const sets = state.draft["credential-sets"];
	if (newName === oldName) return;
	if (!setNameRe.test(newName) || newName in sets) {
		showErrors([`credential-sets.${oldName}: ${newName ? "name is not free or not valid" : "name is required"}`]);
		return;
	}
	sets[newName] = sets[oldName];
	delete sets[oldName];
	for (const p of Object.values(state.draft.profiles)) {
		if (p.credentials === oldName) p.credentials = newName;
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
	nameIn.addEventListener("change", run(async () => renameSet(name, nameIn.value.trim())));
	const save = h("button", { type: "button", text: "Save values", onclick: run(async () => {
		await putDraft();
		await api("PUT", "/api/v1/credentials/" + encodeURIComponent(name), { username: user.value, password: pass.value });
		user.value = "";
		pass.value = "";
		setStatus(`values saved for ${name}; they take effect with the next Apply`);
		await refreshStatus();
		renderCredentials();
	}) });
	const del = h("button", { type: "button", text: "Delete set", onclick: run(async () => {
		const users = usedBy(name);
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
		setStatus(`set ${name} removed; the values go with the next Apply`);
	}) });
	return h("div", { class: "card", "data-field": "credential-sets." + name },
		h("div", { class: "row" }, h("span", { text: "Name " }), nameIn, h("span", { class: "muted", text: "prefix " + prefix }),
			h("span", { text: entry && entry.set ? "set" : "not set", class: entry && entry.set ? "status" : "muted" })),
		h("div", { class: "row" }, user, pass, save, del));
}

function renderCredentials() {
	const root = $("credentials");
	const names = Object.keys(state.draft["credential-sets"]).sort();
	root.replaceChildren(...names.map(credentialCard));
	if (!names.length) root.append(h("p", { class: "muted", text: "No credential set yet." }));
}

$("addSetBtn").addEventListener("click", run(async () => {
	const input = $("newSetName");
	const name = input.value.trim();
	if (!setNameRe.test(name) || name in state.draft["credential-sets"]) {
		showErrors([`credential-sets.${name || "new"}: name must start with a letter, then letters, digits, _ or -, and be free`]);
		return;
	}
	state.draft["credential-sets"][name] = derivePrefix(name);
	input.value = "";
	renderAll();
}));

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
		setStatus("HEC token saved; it takes effect with the next Apply");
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
		h("p", { class: "muted", text: "The HEC endpoint and the indexes apply with Save draft and Apply. The token is write-only." }),
		h("a", { href: "/api/v1/render/otel-addon.yaml", text: "Download otel-addon.yaml for an existing collector (rendered from the saved draft)" }));
}

// --- changes -------------------------------------------------------------------------------------------------------

function renderChanges() {
	$("diff").textContent = state.diff || "No pending changes.";
}

$("saveDraftBtn").addEventListener("click", run(async () => {
	await putDraft();
	renderChanges();
	setStatus("draft saved");
}));

const applyNow = run(async () => {
	await putDraft();
	const entry = await api("POST", "/api/v1/apply");
	state.draft = await api("GET", "/api/v1/draft?format=json");
	ensureShape();
	await refreshStatus();
	renderAll();
	setStatus("applied: " + entry.summary);
});
$("applyBtn").addEventListener("click", applyNow);

// --- history -------------------------------------------------------------------------------------------------------

function renderHistory() {
	const body = $("historyBody");
	body.replaceChildren(...state.history.map((e) => h("tr", {},
		h("td", { text: e.id }),
		h("td", { text: new Date(e.time).toLocaleString() }),
		h("td", { text: e.who }),
		h("td", { text: e.summary }),
		h("td", {}, h("button", { type: "button", text: "Rollback", onclick: run(async () => {
			if (!confirm(`Roll back to version ${e.id}? It is applied as a new version.`)) return;
			await api("POST", "/api/v1/rollback/" + e.id);
			await refreshStatus();
			renderAll();
			setStatus(`rolled back to version ${e.id}`);
		}) })))));
	if (!state.history.length) body.append(h("tr", {}, h("td", { colspan: 5, text: "No history yet." })));
}

// --- wizard --------------------------------------------------------------------------------------------------------

const wizardSteps = ["HEC endpoint and token", "Credentials for the profiles", "Review the changes", "Apply"];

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
		const used = [...new Set(Object.values(state.draft.profiles).map((p) => p.credentials))].sort();
		content = used.length ? used.map((n) => credentialCard(n)) : [h("p", { text: "No profile has a credential set." })];
	} else if (step === 2) {
		content = [h("pre", { text: state.diff || "No pending changes." })];
	} else {
		content = [h("p", { text: "Apply deploys the draft and the stored values to the collectors." }),
			h("button", { type: "button", class: "primary", text: "Apply", onclick: applyNow })];
	}
	box.replaceChildren(
		h("h2", { text: `First-run setup: step ${step + 1} of ${wizardSteps.length}, ${wizardSteps[step]}` }),
		...content,
		h("div", { class: "row" },
			h("button", { type: "button", text: "Back", disabled: step === 0, onclick: () => { state.wizardStep--; renderWizard(); } }),
			step < wizardSteps.length - 1 ? h("button", { type: "button", text: "Next", onclick: run(async () => {
				if (step < 2) await putDraft(); // the review and the Apply work on the saved draft
				state.wizardStep++;
				renderWizard();
			}) }) : null,
			h("button", { type: "button", text: "Skip", onclick: () => { state.wizardSkipped = true; renderWizard(); } })));
}

// --- start ---------------------------------------------------------------------------------------------------------

run(async () => {
	if (await refreshMe()) await loadAll();
})();
