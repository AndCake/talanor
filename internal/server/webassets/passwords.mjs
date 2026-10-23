// Passwords web app: unlocks the end-to-end encrypted vault in the browser.
// The master password and the decrypted data never leave this page.
import sodium from "./libsodium-wrappers.mjs";
import { createCrypto, isBackupKey, DEFAULT_FOLDER } from "./pwcrypto.mjs";

const app = document.getElementById("pw-app");
const csrf = app.dataset.csrf;
const apiBase = app.dataset.api;
const setupUrl = app.dataset.setup;
const $ = (id) => document.getElementById(id);

let C = null;            // crypto helpers
let session = null;      // X-API-SESSION
let keychain = null;
let master = null;
let salts = null;        // current challenge salts
let passwords = [];
let folders = new Map(); // id -> label

function show(section) {
  for (const id of ["pw-loading", "pw-setup", "pw-unlock", "pw-vault"]) $(id).hidden = id !== section;
}

function message(text, error = false) {
  const m = $("pw-msg");
  m.textContent = text || "";
  m.className = error ? "err" : "msg";
  m.hidden = !text;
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

// --- setup / unlock / lock ---

async function setup(newPw, repeat) {
  if (newPw !== repeat) throw new Error("The passwords do not match.");
  C.checkMaster(newPw);
  const challenge = C.createChallenge(newPw);
  const kc = C.newKeychain();
  await postSetup({ salts: challenge.salts, secret: challenge.secret, keychain: C.encryptKeychain(newPw, kc) });
  message("Encryption is enabled.");
  await unlock(newPw);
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
  await loadVault();
  show("pw-vault");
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
  $("pw-list").replaceChildren();
  closeEditor();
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
  await unlock(newPw);
  message("The master password was changed. Use the new one on all your devices.");
}

// --- vault ---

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
  render();
  fillFolderSelect();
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

async function copyText(text, button) {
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
  const old = button.textContent;
  button.textContent = "Copied";
  setTimeout(() => { button.textContent = old; }, 1200);
}

function safeUrl(u) {
  try {
    const parsed = new URL(u.includes("://") ? u : "https://" + u);
    return ["http:", "https:"].includes(parsed.protocol) ? parsed.href : null;
  } catch { return null; }
}

function render() {
  const q = $("pw-search").value.trim().toLowerCase();
  const list = $("pw-list");
  list.replaceChildren();
  const shown = passwords.filter((p) => !q || [p.label, p.username, p.url, p.notes].some((v) => (v || "").toLowerCase().includes(q)));
  $("pw-count").textContent = `${shown.length} of ${passwords.length}`;
  if (!shown.length) {
    list.append(el("tr", {}, el("td", { colspan: "4", class: "muted" }, passwords.length ? "Nothing found." : "No passwords yet.")));
    return;
  }
  for (const p of shown) {
    const protectedEntry = isBackupKey(p);
    const pwCell = el("code", { class: "pw" }, "••••••••");
    let visible = false;
    const toggle = el("button", { class: "btn small light", type: "button", onclick: () => {
      visible = !visible;
      pwCell.textContent = visible ? p.password : "••••••••";
      toggle.textContent = visible ? "Hide" : "Show";
    } }, "Show");
    const copy = el("button", { class: "btn small light", type: "button", onclick: (ev) => copyText(p.password, ev.target) }, "Copy");
    const url = safeUrl(p.url || "");
    const title = el("div", {}, el("b", {}, p.label || "(no name)"));
    if (protectedEntry) title.append(el("span", { class: "badge" }, "Murena backup key – protected"));
    if (p.favorite) title.append(el("span", { class: "badge" }, "★"));
    const sub = el("div", { class: "muted" });
    if (url && !protectedEntry) sub.append(el("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, p.url));
    else if (p.url) sub.append(p.url);
    const folder = folders.get(p.folder);
    if (folder) sub.append(" · 📁 " + folder);
    const actions = el("td", { class: "r acts" }, toggle, " ", copy);
    if (!protectedEntry && !p.broken) {
      actions.append(" ", el("button", { class: "btn small light", type: "button", onclick: () => openEditor(p) }, "Edit"));
      actions.append(" ", el("button", { class: "btn small danger", type: "button", onclick: (ev) => remove(p, ev.target) }, "Delete"));
    }
    list.append(el("tr", {},
      el("td", { class: "n" }, title, sub),
      el("td", { class: "hide" }, p.username || ""),
      el("td", {}, pwCell),
      actions,
    ));
    if (p.notes && !protectedEntry) list.append(el("tr", { class: "notes" }, el("td", { colspan: "4", class: "muted" }, p.notes)));
  }
}

function fillFolderSelect() {
  const sel = $("ed-folder");
  sel.replaceChildren(el("option", { value: DEFAULT_FOLDER }, "(no folder)"));
  for (const [id, label] of folders) if (id !== DEFAULT_FOLDER) sel.append(el("option", { value: id }, label));
}

function openEditor(p) {
  $("ed-id").value = p ? p.id : "";
  $("ed-label").value = p ? p.label : "";
  $("ed-username").value = p ? p.username : "";
  $("ed-password").value = p ? p.password : "";
  $("ed-url").value = p ? p.url : "";
  $("ed-notes").value = p ? p.notes : "";
  $("ed-folder").value = p && folders.has(p.folder) ? p.folder : DEFAULT_FOLDER;
  $("ed-favorite").checked = !!(p && p.favorite);
  $("ed-title").textContent = p ? "Edit password" : "New password";
  $("pw-editor").hidden = false;
  $("ed-label").focus();
}

function closeEditor() {
  $("pw-editor").hidden = true;
  $("ed-form").reset();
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
  } else {
    await api("POST", "password/create", C.encryptPassword(plain, keychain));
  }
  closeEditor();
  await loadVault();
  message(old ? "Saved." : "Password added.");
}

async function remove(p, button) {
  if (!confirm(`Delete "${p.label}"? This cannot be undone.`)) return;
  await busy(button, "…", async () => {
    await api("DELETE", "password/delete", { id: p.id, revision: p.revision }); // moves to trash
    await api("DELETE", "password/delete", { id: p.id });                        // deletes for good
    await loadVault();
    message("Deleted.");
  });
}

async function generate() {
  const { data } = await api("POST", "service/password", { strength: 2, numbers: true, special: true });
  $("ed-password").value = data.password;
  $("ed-password").type = "text";
}

// --- wiring ---

$("setup-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  busy(ev.submitter || $("setup-btn"), "Encrypting…", () => setup($("setup-new").value, $("setup-repeat").value));
});
$("unlock-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  message("");
  busy(ev.submitter || $("unlock-btn"), "Unlocking…", () => unlock($("unlock-pw").value));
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
$("ed-generate").addEventListener("click", (ev) => busy(ev.target, "…", generate));
$("ed-showpw").addEventListener("click", () => {
  const f = $("ed-password");
  f.type = f.type === "password" ? "text" : "password";
});
$("pw-add").addEventListener("click", () => openEditor(null));
$("pw-lock").addEventListener("click", () => lock("Locked."));
$("pw-search").addEventListener("input", render);
const resetForm = $("reset-form");
if (resetForm) resetForm.addEventListener("submit", (ev) => {
  if (!confirm("Really delete all passwords and the encryption setup?")) ev.preventDefault();
});

await sodium.ready;
C = createCrypto(sodium);
show(app.dataset.enabled === "1" ? "pw-unlock" : "pw-setup");
