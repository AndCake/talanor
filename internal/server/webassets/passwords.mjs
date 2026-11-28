// Passwords web app: unlocks the end-to-end encrypted vault in the browser.
// The master password and the decrypted data never leave this page.
import sodium from "./libsodium-wrappers.mjs";
import { createCrypto, isBackupKey, DEFAULT_FOLDER } from "./pwcrypto.mjs";
import { parseCSV, importEntries, entryKey, strength, hostOf } from "./pwimport.mjs";

const app = document.getElementById("pw-app");
const csrf = app.dataset.csrf;
const apiBase = app.dataset.api;
const setupUrl = app.dataset.setup;
const $ = (id) => document.getElementById(id);

const IDLE_LOCK_MS = 10 * 60 * 1000;   // lock after 10 minutes without activity
const CLIPBOARD_CLEAR_MS = 30 * 1000;  // clear copied secrets after 30 seconds

let C = null;            // crypto helpers
let session = null;      // X-API-SESSION
let keychain = null;
let master = null;
let salts = null;        // current challenge salts
let passwords = [];
let folders = new Map(); // id -> label
let section = "pw-loading";
let view = { kind: "all", id: "" }; // all | fav | reused | weak | folder
let selected = null;     // id of the open item
let editing = false;
let reuse = new Map();   // password -> count
let idleTimer = null;

// --- small helpers ---

const ICONS = {
  lock: '<rect x="4.5" y="10.5" width="15" height="10" rx="2.5"/><path d="M8 10.5V8a4 4 0 0 1 8 0v2.5"/>',
  search: '<circle cx="11" cy="11" r="6.5"/><path d="m16 16 4.5 4.5"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  import: '<path d="M12 4v11"/><path d="m7.5 10.5 4.5 4.5 4.5-4.5"/><path d="M5 19.5h14"/>',
  export: '<path d="M12 15V4"/><path d="m7.5 8.5 4.5-4.5 4.5 4.5"/><path d="M5 19.5h14"/>',
  gear: '<circle cx="12" cy="12" r="3"/><path d="M12 3v2.5M12 18.5V21M3 12h2.5M18.5 12H21M5.6 5.6l1.8 1.8M16.6 16.6l1.8 1.8M5.6 18.4l1.8-1.8M16.6 7.4l1.8-1.8"/>',
  copy: '<rect x="8.5" y="8.5" width="11" height="11" rx="2.5"/><path d="M15.5 8.5V6.5a2 2 0 0 0-2-2h-7a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h2"/>',
  eye: '<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12Z"/><circle cx="12" cy="12" r="3"/>',
  eyeoff: '<path d="M3 3l18 18"/><path d="M10 6a9 9 0 0 1 2-.5c6 0 9.5 6.5 9.5 6.5a16 16 0 0 1-3 3.8M6.5 7.6A16 16 0 0 0 2.5 12S6 18.5 12 18.5c1.4 0 2.7-.3 3.8-.8"/><path d="M9.9 9.9a3 3 0 0 0 4.2 4.2"/>',
  star: '<path d="m12 4 2.4 5 5.4.7-4 3.7 1 5.4L12 16.1 7.2 18.8l1-5.4-4-3.7 5.4-.7Z"/>',
  edit: '<path d="M4 20h4l11-11-4-4L4 16v4Z"/><path d="m13.5 6.5 4 4"/>',
  trash: '<path d="M5 7h14M10 7V4.5h4V7M7 7l1 12.5h8L17 7"/>',
  open: '<path d="M14 5h5v5"/><path d="M19 5l-8 8"/><path d="M18 14v4.5a1.5 1.5 0 0 1-1.5 1.5h-11A1.5 1.5 0 0 1 4 18.5v-11A1.5 1.5 0 0 1 5.5 6H10"/>',
  folder: '<path d="M3.5 7.5a2 2 0 0 1 2-2H9l2 2.5h7.5a2 2 0 0 1 2 2v7.5a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2Z"/>',
  all: '<rect x="4" y="4" width="7" height="7" rx="1.5"/><rect x="13" y="4" width="7" height="7" rx="1.5"/><rect x="4" y="13" width="7" height="7" rx="1.5"/><rect x="13" y="13" width="7" height="7" rx="1.5"/>',
  warn: '<path d="M12 4 3 19.5h18Z"/><path d="M12 10v4.5M12 17v.2"/>',
  reuse: '<path d="M7 7h10l-3-3M17 17H7l3 3"/>',
  back: '<path d="m14.5 5-7 7 7 7"/>',
  x: '<path d="m6 6 12 12M18 6 6 18"/>',
  check: '<circle cx="12" cy="12" r="9"/><path d="m8 12.5 3 3 5-6"/>',
  file: '<path d="M6 3.5h8l4 4v13H6Z"/><path d="M14 3.5v4h4M9 12.5h6M9 16h6"/>',
};

function svg(name) {
  const s = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  s.setAttribute("viewBox", "0 0 24 24");
  s.setAttribute("aria-hidden", "true");
  s.innerHTML = ICONS[name] || ""; // trusted constant strings
  return s;
}

function el(tag, attrs = {}, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") e.className = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v);
  }
  for (const c of children) if (c != null) e.append(c);
  return e;
}

function decorateIcons(root = document) {
  for (const e of root.querySelectorAll("[data-ic]")) {
    if (!e.firstChild) e.append(svg(e.dataset.ic));
  }
  const fixed = { "pw-add": "plus", "ed-back": "back" };
  for (const [id, ic] of Object.entries(fixed)) if (!$(id).firstChild) $(id).append(svg(ic));
  for (const b of document.querySelectorAll(".pw-x")) if (!b.firstChild) b.append(svg("x"));
  for (const id of ["unlock-eye", "ed-showpw"]) if (!$(id).firstChild) $(id).append(svg("eye"));
}

let toastTimer = null;
function toast(text) {
  const t = $("pw-toast");
  t.textContent = text;
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.hidden = true; }, 2200);
}

function message(text, error = false) {
  // Unlock and setup pages have a message box on the page, the vault uses toasts and a banner.
  const id = section === "pw-setup" ? "pw-msg-setup" : section === "pw-vault" ? "pw-msg-vault" : "pw-msg";
  for (const x of ["pw-msg", "pw-msg-setup", "pw-msg-vault"]) { $(x).hidden = true; }
  const m = $(id);
  m.textContent = text || "";
  m.className = error ? "err" : "msg";
  m.hidden = !text;
  if (section === "pw-vault" && text && !error) { m.hidden = true; toast(text); }
}

function show(name) {
  section = name;
  for (const id of ["pw-loading", "pw-setup", "pw-unlock", "pw-vault"]) $(id).hidden = id !== name;
  if (name === "pw-unlock") $("unlock-pw").focus();
  resetIdle();
}

async function busy(button, label, fn) {
  const old = button.textContent;
  button.disabled = true;
  button.textContent = label;
  try {
    await fn();
  } catch (e) {
    message(e.message || String(e), true);
  } finally {
    button.disabled = false;
    button.textContent = old;
  }
}

async function run(fn) {
  try { await fn(); } catch (e) { message(e.message || String(e), true); }
}

async function api(method, route, body) {
  const headers = { requesttoken: csrf, "OCS-APIRequest": "true" };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (session) headers["X-API-SESSION"] = session;
  const r = await fetch(apiBase + route, {
    method, headers, credentials: "same-origin",
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await r.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { /* not JSON */ }
  if (r.status === 412 && route !== "session/open") {
    lock("The session expired. Please unlock again.");
    throw new Error("The session expired.");
  }
  if (!r.ok) throw new Error((data && data.message) || `Request failed (HTTP ${r.status})`);
  return { data, headers: r.headers };
}

async function postSetup(payload) {
  const r = await fetch(setupUrl, {
    method: "POST", credentials: "same-origin",
    headers: { requesttoken: csrf, "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.message || `Request failed (HTTP ${r.status})`);
}

function resetIdle() {
  clearTimeout(idleTimer);
  if (session) idleTimer = setTimeout(() => lock("Locked after 10 minutes without activity."), IDLE_LOCK_MS);
}
for (const ev of ["pointerdown", "keydown", "wheel", "touchstart"]) document.addEventListener(ev, resetIdle, { passive: true });

// --- setup / unlock / lock ---

async function setup(newPw, repeat) {
  if (newPw !== repeat) throw new Error("The passwords do not match.");
  C.checkMaster(newPw);
  const challenge = C.createChallenge(newPw);
  const kc = C.newKeychain();
  await postSetup({ salts: challenge.salts, secret: challenge.secret, keychain: C.encryptKeychain(newPw, kc) });
  await unlock(newPw);
  message("Encryption is enabled.");
}

async function unlock(pw) {
  const { data: req } = await api("GET", "session/request");
  if (!req || !req.challenge) {
    show("pw-setup");
    return;
  }
  salts = req.challenge.salts;
  const secret = C.solveChallenge(pw, salts);
  let opened;
  try {
    opened = await api("POST", "session/open", { challenge: secret });
  } catch (e) {
    throw new Error("Wrong master password.");
  }
  const kc = C.decryptKeychain(pw, opened.data.keys.CSEv1r1);
  session = opened.headers.get("X-API-SESSION");
  keychain = kc;
  master = pw;
  $("unlock-pw").value = "";
  view = { kind: "all", id: "" };
  selected = null;
  editing = false;
  $("pw-search").value = "";
  show("pw-vault");
  await loadVault();
}

function lock(text) {
  if (session) {
    fetch(apiBase + "session/close", {
      headers: { "X-API-SESSION": session, requesttoken: csrf }, credentials: "same-origin",
    }).catch(() => {});
  }
  session = keychain = master = null;
  passwords = [];
  folders = new Map();
  selected = null;
  $("pw-list").replaceChildren();
  $("pw-view").replaceChildren();
  $("pw-nav").replaceChildren();
  closeImport(true);
  for (const id of ["pw-import", "pw-export", "pw-settings"]) if ($(id).open) $(id).close();
  clipboardClear();
  $("pw-shell").classList.remove("detail");
  editing = false;
  show("pw-unlock");
  message(text || "");
}

async function changeMaster(oldPw, newPw, repeat) {
  if (oldPw !== master) throw new Error("The current master password is wrong.");
  if (newPw !== repeat) throw new Error("The new passwords do not match.");
  C.checkMaster(newPw);
  const challenge = C.createChallenge(newPw);
  await postSetup({
    salts: challenge.salts, secret: challenge.secret,
    keychain: C.encryptKeychain(newPw, keychain),
    currentSecret: C.solveChallenge(oldPw, salts),
  });
  session = null; // the server ended all sessions
  for (const id of ["cm-old", "cm-new", "cm-repeat"]) $(id).value = "";
  $("cm-details").open = false;
  $("pw-settings").close();
  await unlock(newPw);
  message("The master password was changed. Use the new one on all your devices.");
}

// --- vault data ---

async function loadVault() {
  const [{ data: fl }, { data: pl }] = await Promise.all([api("GET", "folder/list"), api("GET", "password/list")]);
  folders = new Map([[DEFAULT_FOLDER, ""]]);
  for (const f of fl || []) {
    if (f.trashed) continue;
    try { folders.set(f.id, C.decryptFolder(f, keychain).label); } catch { folders.set(f.id, "(encrypted)"); }
  }
  passwords = [];
  for (const p of pl || []) {
    if (p.trashed) continue;
    try {
      passwords.push(C.decryptPassword(p, keychain));
    } catch {
      passwords.push({ ...p, label: "(cannot be decrypted)", username: "", password: "", url: "", notes: "", broken: true });
    }
  }
  passwords.sort((a, b) => (a.label || "").localeCompare(b.label || "", undefined, { sensitivity: "base" }));
  reuse = new Map();
  for (const p of passwords) if (p.password && !p.broken) reuse.set(p.password, (reuse.get(p.password) || 0) + 1);
  if (view.kind === "folder" && !folders.has(view.id)) view = { kind: "all", id: "" };
  if (selected && !passwords.some((p) => p.id === selected)) selected = null;
  fillFolderSelect();
  render();
}

const isReused = (p) => !!p.password && (reuse.get(p.password) || 0) > 1 && !isBackupKey(p);
const isWeak = (p) => !!p.password && !p.broken && !isBackupKey(p) && strength(p.password) <= 1;

function matches(p) {
  switch (view.kind) {
    case "fav": if (!p.favorite) return false; break;
    case "reused": if (!isReused(p)) return false; break;
    case "weak": if (!isWeak(p)) return false; break;
    case "folder": if (p.folder !== view.id) return false; break;
  }
  const q = $("pw-search").value.trim().toLowerCase();
  return !q || [p.label, p.username, p.url, p.notes].some((v) => (v || "").toLowerCase().includes(q));
}

// --- rendering ---

const COLORS = ["#5b8def", "#e0674d", "#3aa57a", "#b06ad8", "#d99a1f", "#2fa4b8", "#d9568a", "#7a8896", "#6a7bd8", "#8bab3a"];
function colorFor(text) {
  let h = 0;
  for (const c of text || "?") h = (h * 31 + c.codePointAt(0)) >>> 0;
  return COLORS[h % COLORS.length];
}

function avatar(p, large) {
  const name = (p.label || "?").trim();
  const a = el("span", { class: "pw-av" + (large ? " lg" : ""), "aria-hidden": "true" }, [...name][0] || "?");
  a.style.setProperty("--ac", colorFor(hostOf(p.url || "") || name));
  return a;
}

function render() {
  renderNav();
  renderList();
  renderDetail();
}

function renderNav() {
  const nav = $("pw-nav");
  const real = passwords.filter((p) => !p.broken);
  const entries = [
    ["all", "", "All items", "all", passwords.length],
    ["fav", "", "Favorites", "star", real.filter((p) => p.favorite).length],
  ];
  const reused = real.filter(isReused).length, weak = real.filter(isWeak).length;
  if (reused) entries.push(["reused", "", "Reused", "reuse", reused]);
  if (weak) entries.push(["weak", "", "Weak", "warn", weak]);
  nav.replaceChildren();
  const btn = (kind, id, label, ic, n) => {
    const on = view.kind === kind && view.id === id;
    const b = el("button", { type: "button", class: on ? "on" : "", "aria-current": on ? "true" : "false",
      onclick: () => { view = { kind, id }; $("pw-search").value = ""; render(); } },
      el("span", { class: "ic" }), el("span", { class: "lbl" }, label), el("span", { class: "n" }, String(n)));
    b.firstChild.append(svg(ic));
    return b;
  };
  for (const [k, i, l, ic, n] of entries) nav.append(btn(k, i, l, ic, n));
  nav.append(el("div", { class: "grp" }, "Folders"));
  const list = [...folders].filter(([id]) => id !== DEFAULT_FOLDER)
    .sort((a, b) => a[1].localeCompare(b[1], undefined, { sensitivity: "base" }));
  for (const [id, label] of list) nav.append(btn("folder", id, label, "folder", passwords.filter((p) => p.folder === id).length));
  const add = el("button", { type: "button", onclick: newFolder }, el("span", { class: "ic" }), el("span", { class: "lbl" }, "New folder…"));
  add.firstChild.append(svg("plus"));
  nav.append(add);
  const titles = { all: "All items", fav: "Favorites", reused: "Reused passwords", weak: "Weak passwords" };
  $("pw-title").textContent = view.kind === "folder" ? folders.get(view.id) : titles[view.kind];
}

function renderList() {
  const list = $("pw-list");
  list.replaceChildren();
  const shown = passwords.filter(matches);
  $("pw-count").textContent = shown.length === passwords.length ? String(shown.length) : `${shown.length} of ${passwords.length}`;
  if (!shown.length) {
    const none = el("div", { class: "pw-none" });
    if (!passwords.length) {
      none.append(el("p", {}, "Your vault is empty."));
      none.append(el("button", { class: "btn", type: "button", onclick: openImport }, "Import from another password manager"));
      none.append(" ", el("button", { class: "btn light", type: "button", onclick: () => openEditor(null) }, "Add a password"));
    } else none.append(el("p", {}, "Nothing found."));
    list.append(none);
    return;
  }
  let letter = "";
  const grouped = !$("pw-search").value && shown.length > 12;
  for (const p of shown) {
    if (grouped) {
      const l = ([...(p.label || "#")][0] || "#").toUpperCase();
      const key = /\p{L}/u.test(l) ? l : "#";
      if (key !== letter) { letter = key; list.append(el("div", { class: "pw-letter" }, key)); }
    }
    const t = el("span", { class: "t" }, el("b", {}, p.label || "(no name)"), el("span", {}, p.username || hostOf(p.url || "") || ""));
    const item = el("button", { type: "button", class: "pw-item" + (p.id === selected && !editing ? " on" : ""), role: "option",
      "data-id": p.id, "aria-selected": p.id === selected ? "true" : "false", onclick: () => select(p.id) }, avatar(p), t);
    if (p.favorite) item.append(el("span", { class: "star", title: "Favorite" }, "★"));
    if (isReused(p) || isWeak(p)) item.append(el("span", { class: "flag", title: isReused(p) ? "Reused password" : "Weak password" }));
    list.append(item);
  }
}

function select(id) {
  selected = id;
  editing = false;
  render();
  $("pw-shell").classList.add("detail");
}

function field(key, valueNode, tools = []) {
  const f = el("div", { class: "pw-field" },
    el("div", { class: "body" }, el("div", { class: "k" }, key), valueNode),
    el("div", { class: "tools" }, ...tools));
  return f;
}

function tool(label, ic, onclick) {
  const b = el("button", { type: "button", class: "pw-tool", title: label, "aria-label": label, onclick });
  b.append(svg(ic), label ? el("span", {}, label) : "");
  return b;
}

function copyTool(text, what) {
  return tool("Copy", "copy", () => copyText(text, what));
}

function bigPassword(pw) {
  const v = el("div", { class: "v mono pw-big" });
  for (const ch of pw) v.append(/[0-9]/.test(ch) ? el("span", { class: "d" }, ch) : /[^a-zA-Z0-9]/.test(ch) ? el("span", { class: "s" }, ch) : ch);
  return v;
}

function parseCustom(p) {
  try {
    const a = JSON.parse(p.customFields || "[]");
    return Array.isArray(a) ? a.filter((f) => f && f.value) : [];
  } catch { return []; }
}

function renderDetail() {
  const view$ = $("pw-view");
  view$.replaceChildren();
  $("pw-editor").hidden = !editing;
  const p = passwords.find((x) => x.id === selected);
  $("pw-empty").hidden = !!p || editing;
  view$.hidden = editing;
  if (!p || editing) return;
  const prot = isBackupKey(p);
  const url = safeUrl(p.url || "");

  const head = el("div", { class: "pw-dhd" },
    el("button", { class: "pw-back", type: "button", "aria-label": "Back", onclick: () => $("pw-shell").classList.remove("detail") }, svg("back")),
    avatar(p, true),
    el("div", {}, el("h2", {}, p.label || "(no name)"), el("div", { class: "sub" }, folders.get(p.folder) || (hostOf(p.url || "") || "No folder"))));
  if (!prot && !p.broken) {
    const acts = el("div", { class: "acts" });
    const fav = el("button", { class: "btn light small", type: "button", title: p.favorite ? "Remove from favorites" : "Add to favorites",
      onclick: () => run(() => update(p, { favorite: !p.favorite })) }, svg("star"));
    fav.firstChild.style.cssText = "width:16px;height:16px;vertical-align:-3px;" + (p.favorite ? "fill:#e0a800;stroke:#e0a800" : "");
    acts.append(fav, el("button", { class: "btn light", type: "button", onclick: () => openEditor(p) }, "Edit"),
      el("button", { class: "btn light", type: "button", onclick: () => run(() => remove(p)) }, "Delete"));
    head.append(acts);
  }
  view$.append(head);

  const tags = el("div", { class: "pw-tags" });
  if (prot) tags.append(el("span", { class: "pw-tag" }, "Murena backup key – protected"));
  if (isReused(p)) tags.append(el("span", { class: "pw-tag warn" }, `Used for ${reuse.get(p.password)} items`));
  if (isWeak(p)) tags.append(el("span", { class: "pw-tag warn" }, "Weak password"));
  if (tags.children.length) view$.append(tags);

  const card = el("div", { class: "pw-card" });
  if (p.username) card.append(field("Username", el("div", { class: "v" }, p.username), [copyTool(p.username, "Username")]));
  if (p.password) {
    const mask = el("div", { class: "v mono" }, "••••••••••");
    const holder = el("div", {}, mask);
    const s = strength(p.password);
    const meter = el("div", { class: "meter" }, el("div", { class: "pw-meter", "data-s": String(s) }, el("i"), el("i"), el("i"), el("i")));
    let open = false;
    const eye = tool("Show", "eye", () => {
      open = !open;
      holder.replaceChildren(open ? bigPassword(p.password) : mask);
      eye.replaceChildren(svg(open ? "eyeoff" : "eye"), el("span", {}, open ? "Hide" : "Show"));
    });
    holder.append(meter);
    card.append(field("Password", holder, [eye, copyTool(p.password, "Password")]));
  }
  if (p.url) {
    const v = el("div", { class: "v" });
    if (url && !prot) v.append(el("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, p.url));
    else v.append(p.url);
    card.append(field("Website", v, [url && !prot ? tool("Open", "open", () => window.open(url, "_blank", "noopener,noreferrer")) : null, copyTool(p.url, "Website")].filter(Boolean)));
  }
  for (const f of parseCustom(p)) {
    const secret = f.type === "secret";
    const v = el("div", { class: "v" + (secret ? " mono" : "") }, secret ? "••••••••" : String(f.value));
    const tools = [];
    if (secret) {
      let o = false;
      const e = tool("Show", "eye", () => {
        o = !o; v.textContent = o ? String(f.value) : "••••••••";
        e.replaceChildren(svg(o ? "eyeoff" : "eye"), el("span", {}, o ? "Hide" : "Show"));
      });
      tools.push(e);
    }
    tools.push(copyTool(String(f.value), f.label || "Value"));
    card.append(field(f.label || "Field", v, tools));
  }
  if (card.children.length) view$.append(card);
  if (p.notes && !prot) view$.append(el("div", { class: "pw-card" }, field("Notes", el("div", { class: "v pw-note" }, p.notes), [copyTool(p.notes, "Notes")])));
  if (p.edited) view$.append(el("div", { class: "pw-foot" }, "Last modified " + new Date(p.edited * 1000).toLocaleString()));
}

function safeUrl(u) {
  try {
    const parsed = new URL(u.includes("://") ? u : "https://" + u);
    return ["http:", "https:"].includes(parsed.protocol) ? parsed.href : null;
  } catch { return null; }
}

// --- clipboard ---

let clipText = null, clipTimer = null;
async function copyText(text, what) {
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    // Clipboard API needs https; fall back to a temporary text area.
    const ta = el("textarea");
    ta.value = text;
    document.body.append(ta);
    ta.select();
    document.execCommand("copy");
    ta.remove();
  }
  toast(`${what || "Text"} copied`);
  clipText = text;
  clearTimeout(clipTimer);
  clipTimer = setTimeout(clipboardClear, CLIPBOARD_CLEAR_MS);
}

async function clipboardClear() {
  clearTimeout(clipTimer);
  if (clipText === null) return;
  const mine = clipText;
  clipText = null;
  try {
    // Only clear when it still holds what we copied.
    if ((await navigator.clipboard.readText()) === mine) await navigator.clipboard.writeText("");
  } catch { /* no permission to read: leave it alone */ }
}

// --- editor ---

function fillFolderSelect() {
  for (const id of ["ed-folder", "im-folder"]) {
    const sel = $(id);
    const keep = sel.value;
    sel.replaceChildren(el("option", { value: DEFAULT_FOLDER }, "(no folder)"));
    for (const [fid, label] of folders) if (fid !== DEFAULT_FOLDER) sel.append(el("option", { value: fid }, label));
    if (keep && folders.has(keep)) sel.value = keep;
  }
}

function updateMeter(inputId, meterId) {
  $(meterId).dataset.s = String(strength($(inputId).value));
}

function openEditor(p) {
  editing = true;
  $("ed-id").value = p ? p.id : "";
  $("ed-label").value = p ? p.label : "";
  $("ed-username").value = p ? p.username : "";
  $("ed-password").value = p ? p.password : "";
  $("ed-password").type = "password";
  $("ed-url").value = p ? p.url : "";
  $("ed-notes").value = p ? p.notes : "";
  $("ed-folder").value = p && folders.has(p.folder) ? p.folder : (!p && view.kind === "folder" ? view.id : DEFAULT_FOLDER);
  $("ed-favorite").checked = !!(p && p.favorite) || (!p && view.kind === "fav");
  $("ed-title").textContent = p ? "Edit password" : "New password";
  $("ed-genbox").hidden = true;
  updateMeter("ed-password", "ed-meter");
  renderList();
  renderDetail();
  $("pw-shell").classList.add("detail");
  $("ed-label").focus();
}

function closeEditor() {
  editing = false;
  $("ed-form").reset();
  render();
  if (!selected) $("pw-shell").classList.remove("detail");
}

function plainOf(p, changes = {}) {
  return {
    label: p.label, username: p.username, password: p.password, url: p.url, notes: p.notes,
    folder: p.folder, favorite: !!p.favorite, customFields: p.customFields || "[]", hidden: !!p.hidden, ...changes,
  };
}

async function update(p, changes) {
  await api("PATCH", "password/update", C.encryptPassword({ ...plainOf(p, changes), id: p.id, revision: p.revision }, keychain));
  await loadVault();
}

async function save() {
  const id = $("ed-id").value;
  const old = passwords.find((p) => p.id === id);
  const plain = {
    label: $("ed-label").value.trim(), username: $("ed-username").value, password: $("ed-password").value,
    url: $("ed-url").value.trim(), notes: $("ed-notes").value, folder: $("ed-folder").value,
    favorite: $("ed-favorite").checked, customFields: old ? old.customFields || "[]" : "[]",
    hidden: old ? old.hidden : false,
  };
  if (!plain.label) throw new Error("Please enter a name.");
  if (old) {
    await api("PATCH", "password/update", C.encryptPassword({ ...plain, id: old.id, revision: old.revision }, keychain));
    selected = old.id;
  } else {
    const { data } = await api("POST", "password/create", C.encryptPassword(plain, keychain));
    selected = data && data.id;
  }
  editing = false;
  $("ed-form").reset();
  await loadVault();
  toast(old ? "Saved" : "Password added");
}

async function remove(p) {
  if (!confirm(`Delete "${p.label}"? This cannot be undone.`)) return;
  await api("DELETE", "password/delete", { id: p.id, revision: p.revision }); // moves to trash
  await api("DELETE", "password/delete", { id: p.id });                        // deletes for good
  selected = null;
  $("pw-shell").classList.remove("detail");
  await loadVault();
  toast("Deleted");
}

async function newFolder() {
  const name = (prompt("Name of the new folder") || "").trim();
  if (!name) return;
  await run(async () => {
    const id = await ensureFolder(name);
    await loadVault();
    view = { kind: "folder", id };
    render();
  });
}

async function ensureFolder(label) {
  const key = label.toLowerCase();
  for (const [id, l] of folders) if (id !== DEFAULT_FOLDER && l.toLowerCase() === key) return id;
  const { data } = await api("POST", "folder/create", C.encryptFolder({ label }, keychain));
  folders.set(data.id, label);
  return data.id;
}

// --- password generator (local, crypto.getRandomValues) ---

function randomInt(n) {
  const max = Math.floor(0x100000000 / n) * n;
  const buf = new Uint32Array(1);
  do { crypto.getRandomValues(buf); } while (buf[0] >= max);
  return buf[0] % n;
}

function generatePassword(len, upper, digits, symbols) {
  const sets = ["abcdefghijkmnopqrstuvwxyz"];
  if (upper) sets.push("ABCDEFGHJKLMNPQRSTUVWXYZ");
  if (digits) sets.push("23456789");
  if (symbols) sets.push("!@#$%^&*-_=+?");
  const all = sets.join("");
  const out = sets.map((s) => s[randomInt(s.length)]); // at least one of each chosen kind
  while (out.length < len) out.push(all[randomInt(all.length)]);
  for (let i = out.length - 1; i > 0; i--) { const j = randomInt(i + 1); [out[i], out[j]] = [out[j], out[i]]; }
  return out.join("");
}

function refreshGenerated() {
  $("gen-len-v").textContent = $("gen-len").value;
  $("gen-preview").textContent = generatePassword(+$("gen-len").value, $("gen-upper").checked, $("gen-digits").checked, $("gen-symbols").checked);
}

// --- import ---

let parsed = null;     // { format, entries, skipped }
let importing = false;
const IMPORT_MAX = 20 * 1024 * 1024;

function openImport() {
  resetImport();
  const d = $("pw-import");
  if (!d.open) d.showModal();
}

function closeImport(force) {
  if (importing && !force) return;
  const d = $("pw-import");
  if (d.open) d.close();
  resetImport();
}

function resetImport() {
  parsed = null;
  importing = false;
  $("im-step1").hidden = false;
  $("im-step2").hidden = true;
  $("im-step3").hidden = true;
  $("im-file").value = "";
  $("im-progress").hidden = true;
  for (const id of ["im-go", "im-other", "im-cancel", "im-folders", "im-dupes", "im-folder"]) $(id).disabled = false;
  const err = $("im-err");
  if (err) err.remove();
}

function importError(text) {
  let err = $("im-err");
  if (!err) { err = el("div", { class: "err", id: "im-err" }); $("im-step1").prepend(err); }
  err.textContent = text;
}

async function chooseFile(file) {
  if (!file) return;
  const err = $("im-err");
  if (err) err.remove();
  if (file.size > IMPORT_MAX) return importError("The file is larger than 20 MB. This does not look like a password export.");
  try {
    const text = await file.text();
    if (/^PK\u0003\u0004/.test(text.slice(0, 4))) throw new Error("This is a zip file. Please unzip it and choose the CSV file inside.");
    if (text.trimStart().startsWith("{")) throw new Error("This looks like a JSON file. Please export your passwords as CSV.");
    const result = importEntries(parseCSV(text));
    if (!result.entries.length) throw new Error("The file has no entries.");
    parsed = result;
    $("im-file-name").textContent = file.name;
    $("im-step1").hidden = true;
    $("im-step2").hidden = false;
    $("im-folders").checked = result.entries.some((e) => e.folder);
    $("im-folders").disabled = !result.entries.some((e) => e.folder);
    refreshImportPreview();
  } catch (e) {
    importError(e.message || String(e));
  }
}

// Marks entries that are already in the vault or repeated in the file.
function findDuplicates() {
  const seen = new Set(passwords.filter((p) => !p.broken).map(entryKey));
  const dupes = new Set();
  for (const e of parsed.entries) {
    const k = entryKey(e);
    if (seen.has(k)) dupes.add(e); else seen.add(k);
  }
  return dupes;
}

function refreshImportPreview() {
  const dupes = findDuplicates();
  parsed.dupes = dupes;
  const skipDupes = $("im-dupes").checked;
  const fresh = parsed.entries.length - (skipDupes ? dupes.size : 0);
  const folderNames = new Set(parsed.entries.map((e) => e.folder).filter(Boolean));
  $("im-format").textContent = `Detected: ${parsed.format}`;
  const stat = (n, label) => el("div", { class: "pw-stat" }, el("b", {}, String(n)), el("span", {}, label));
  $("im-stats").replaceChildren(stat(fresh, "to import"), stat(dupes.size, skipDupes ? "already here, skipped" : "already here"),
    stat($("im-folders").checked ? folderNames.size : 0, "folders"));
  if (parsed.skipped) $("im-stats").append(stat(parsed.skipped, "empty rows ignored"));
  const body = $("im-preview");
  body.replaceChildren();
  for (const e of parsed.entries.slice(0, 200)) {
    body.append(el("tr", { class: skipDupes && dupes.has(e) ? "dupe" : "" },
      el("td", {}, e.label), el("td", {}, e.username), el("td", { class: "hide" }, e.url), el("td", { class: "hide" }, e.folder)));
  }
  if (parsed.entries.length > 200) body.append(el("tr", {}, el("td", { colspan: "4", class: "muted" }, `… and ${parsed.entries.length - 200} more`)));
  $("im-folder").disabled = false;
  $("im-go").textContent = fresh ? `Import ${fresh} password${fresh === 1 ? "" : "s"}` : "Nothing to import";
  $("im-go").disabled = !fresh;
}

async function doImport() {
  if (!parsed || importing) return;
  importing = true;
  const skipDupes = $("im-dupes").checked;
  const useFolders = $("im-folders").checked;
  const fallback = $("im-folder").value || DEFAULT_FOLDER;
  const todo = parsed.entries.filter((e) => !(skipDupes && parsed.dupes.has(e)));
  const bar = $("im-bar"), text = $("im-progress-text");
  $("im-progress").hidden = false;
  for (const id of ["im-go", "im-other", "im-cancel", "im-folders", "im-dupes", "im-folder"]) $(id).disabled = true;
  let done = 0, failed = 0, firstError = "";
  const tick = () => { bar.style.width = (100 * (done + failed) / todo.length) + "%"; text.textContent = `${done + failed} of ${todo.length}`; };
  tick();
  try {
    const folderIds = new Map();
    if (useFolders) {
      for (const label of new Set(todo.map((e) => e.folder).filter(Boolean))) folderIds.set(label, await ensureFolder(label));
    }
    let next = 0;
    const worker = async () => {
      while (next < todo.length) {
        const e = todo[next++];
        try {
          await api("POST", "password/create", C.encryptPassword({
            label: e.label, username: e.username, password: e.password, url: e.url, notes: e.notes,
            folder: (useFolders && folderIds.get(e.folder)) || fallback, favorite: e.favorite,
            customFields: JSON.stringify(e.customFields || []), hidden: false,
          }, keychain));
          done++;
        } catch (err) {
          if (!session) throw err; // locked meanwhile
          failed++;
          firstError = firstError || err.message;
        }
        tick();
      }
    };
    await Promise.all([worker(), worker(), worker(), worker()]);
  } catch (e) {
    importing = false;
    closeImport(true);
    return message(e.message || String(e), true);
  }
  importing = false;
  await loadVault().catch(() => {});
  $("im-step2").hidden = true;
  $("im-step3").hidden = false;
  $("im-done-title").textContent = done === 1 ? "1 password imported" : `${done} passwords imported`;
  const extra = [];
  if (parsed.dupes.size && skipDupes) extra.push(`${parsed.dupes.size} already here`);
  if (failed) extra.push(`${failed} could not be saved (${firstError})`);
  $("im-done-text").textContent = extra.join(", ") || "Everything from the file is in your vault.";
  for (const id of ["im-other", "im-cancel", "im-folders", "im-dupes", "im-folder"]) $(id).disabled = false;
}

// --- export ---

function csvCell(v) {
  v = String(v ?? "");
  return /[",\r\n]/.test(v) ? '"' + v.replaceAll('"', '""') + '"' : v;
}

function exportCSV() {
  const rows = [["name", "url", "username", "password", "note", "folder", "favorite"]];
  for (const p of passwords) {
    if (p.broken || isBackupKey(p)) continue;
    rows.push([p.label, p.url, p.username, p.password, p.notes, folders.get(p.folder) || "", p.favorite ? "1" : ""]);
  }
  const blob = new Blob(["﻿" + rows.map((r) => r.map(csvCell).join(",")).join("\r\n") + "\r\n"], { type: "text/csv" });
  const a = el("a", { href: URL.createObjectURL(blob), download: `passwords-${new Date().toISOString().slice(0, 10)}.csv` });
  document.body.append(a);
  a.click();
  setTimeout(() => { URL.revokeObjectURL(a.href); a.remove(); }, 1000);
  $("pw-export").close();
  toast(`${rows.length - 1} passwords exported`);
}

// --- wiring ---

$("setup-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  busy(ev.submitter || $("setup-btn"), "Encrypting…", () => setup($("setup-new").value, $("setup-repeat").value));
});
$("setup-new").addEventListener("input", () => updateMeter("setup-new", "setup-meter"));
$("unlock-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  message("");
  busy(ev.submitter || $("unlock-btn"), "Unlocking…", () => unlock($("unlock-pw").value));
});
$("unlock-eye").addEventListener("click", () => {
  const f = $("unlock-pw");
  f.type = f.type === "password" ? "text" : "password";
  $("unlock-eye").replaceChildren(svg(f.type === "password" ? "eye" : "eyeoff"));
});
$("cm-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  busy(ev.submitter || $("cm-btn"), "Changing…", () => changeMaster($("cm-old").value, $("cm-new").value, $("cm-repeat").value));
});
$("ed-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  busy(ev.submitter || $("ed-save"), "Saving…", save);
});
$("ed-cancel").addEventListener("click", closeEditor);
$("ed-back").addEventListener("click", closeEditor);
$("ed-password").addEventListener("input", () => updateMeter("ed-password", "ed-meter"));
$("ed-generate").addEventListener("click", () => {
  $("ed-genbox").hidden = !$("ed-genbox").hidden;
  if (!$("ed-genbox").hidden) refreshGenerated();
});
for (const id of ["gen-len", "gen-upper", "gen-digits", "gen-symbols", "gen-refresh"]) $(id).addEventListener("input", refreshGenerated);
$("gen-refresh").addEventListener("click", refreshGenerated);
$("gen-close").addEventListener("click", () => { $("ed-genbox").hidden = true; });
$("gen-use").addEventListener("click", () => {
  $("ed-password").value = $("gen-preview").textContent;
  $("ed-password").type = "text";
  $("ed-showpw").replaceChildren(svg("eyeoff"));
  $("ed-genbox").hidden = true;
  updateMeter("ed-password", "ed-meter");
});
$("ed-showpw").addEventListener("click", () => {
  const f = $("ed-password");
  f.type = f.type === "password" ? "text" : "password";
  $("ed-showpw").replaceChildren(svg(f.type === "password" ? "eye" : "eyeoff"));
});
$("pw-add").addEventListener("click", () => openEditor(null));
$("pw-lock").addEventListener("click", () => lock("Locked."));
$("pw-search").addEventListener("input", renderList);
$("pw-search").addEventListener("keydown", (ev) => {
  if (ev.key === "Escape") { ev.target.value = ""; renderList(); }
  if (ev.key === "ArrowDown") { ev.preventDefault(); const f = $("pw-list").querySelector(".pw-item"); if (f) f.focus(); }
  if (ev.key === "Enter") { const f = $("pw-list").querySelector(".pw-item"); if (f) select(f.dataset.id); }
});
$("pw-list").addEventListener("keydown", (ev) => {
  const items = [...$("pw-list").querySelectorAll(".pw-item")];
  const i = items.indexOf(document.activeElement);
  if (i < 0) return;
  if (ev.key === "ArrowDown" && items[i + 1]) { ev.preventDefault(); items[i + 1].focus(); }
  if (ev.key === "ArrowUp") { ev.preventDefault(); (items[i - 1] || $("pw-search")).focus(); }
});
document.addEventListener("keydown", (ev) => {
  if (section !== "pw-vault" || ev.ctrlKey || ev.metaKey || ev.altKey) return;
  if (document.querySelector("dialog[open]")) return;
  const t = ev.target;
  if (t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLSelectElement) return;
  if (ev.key === "/") { ev.preventDefault(); $("pw-search").focus(); }
  if (ev.key === "n") { ev.preventDefault(); openEditor(null); }
});

// import / export
$("pw-import-open").addEventListener("click", openImport);
$("pw-import").addEventListener("cancel", (ev) => { if (importing) ev.preventDefault(); });
$("pw-import").addEventListener("close", () => { if (!importing) resetImport(); });
$("im-file").addEventListener("change", (ev) => chooseFile(ev.target.files[0]));
const drop = $("im-drop");
for (const t of ["dragenter", "dragover"]) drop.addEventListener(t, (ev) => { ev.preventDefault(); drop.classList.add("over"); });
for (const t of ["dragleave", "drop"]) drop.addEventListener(t, () => drop.classList.remove("over"));
drop.addEventListener("drop", (ev) => { ev.preventDefault(); chooseFile(ev.dataTransfer.files[0]); });
$("im-other").addEventListener("click", resetImport);
$("im-cancel").addEventListener("click", () => closeImport());
$("im-close").addEventListener("click", () => closeImport());
$("im-go").addEventListener("click", () => run(doImport));
for (const id of ["im-folders", "im-dupes"]) $(id).addEventListener("change", () => parsed && refreshImportPreview());
$("pw-export-open").addEventListener("click", () => $("pw-export").showModal());
$("ex-cancel").addEventListener("click", () => $("pw-export").close());
$("ex-go").addEventListener("click", exportCSV);

const resetForm = $("reset-form");
if (resetForm) resetForm.addEventListener("submit", (ev) => {
  if (!confirm("Really delete all passwords and the encryption setup?")) ev.preventDefault();
});
window.addEventListener("pagehide", () => { clipboardClear(); });

decorateIcons();
await sodium.ready;
C = createCrypto(sodium);
show(app.dataset.enabled === "1" ? "pw-unlock" : "pw-setup");

$("pw-settings-open").addEventListener("click", () => $("pw-settings").showModal());

// Passwords <-> Bitwarden switch (the dropdown in the title)
function applyView(view) {
  const app = $("pw-app");
  if (view === "bitwarden" && !$("pw-bitwarden")) view = "passwords";
  app.classList.toggle("bw", view === "bitwarden");
  if ($("pw-bitwarden")) $("pw-bitwarden").hidden = view !== "bitwarden";
  for (const sel of document.querySelectorAll(".pw-switch")) sel.value = view;
  history.replaceState(null, "", view === "bitwarden" ? "#bitwarden" : location.pathname + location.search);
}
for (const sel of document.querySelectorAll(".pw-switch")) sel.addEventListener("change", () => applyView(sel.value));
applyView($("pw-app").dataset.view === "bitwarden" || location.hash === "#bitwarden" ? "bitwarden" : "passwords");
