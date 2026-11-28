// Vault: files encrypted in the browser (format: vaultcrypt.go). The
// passphrase and the data key never leave this page; the server stores
// only the wrapped key and ciphertext.

import { openViewer, fmtSize } from './viewer.mjs';

const box = document.getElementById('vault');
const API = box.dataset.api;
const CSRF = box.dataset.csrf;
const ROOT = box.dataset.root;
const RAW = box.dataset.raw;
const LOCK = '<svg viewBox="0 0 24 24" aria-hidden="true" style="width:14px;height:14px;vertical-align:-2px;fill:none;stroke:currentColor;stroke-width:2"><rect x="5" y="10.5" width="14" height="10" rx="2"/><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3"/></svg>';
const CHUNK = 1 << 20;
const ITER = 600000;
const AUTO_LOCK = 15 * 60 * 1000;
const te = new TextEncoder();
const td = new TextDecoder();

let dataKey = null; // CryptoKey while unlocked
let rawKey = null;  // its bytes (to wrap it with a new passphrase)
let lockTimer = 0;

function el(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false) continue;
    if (k === 'class') e.className = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v === true ? '' : v);
  }
  e.append(...kids.flat().filter((k) => k != null && k !== false));
  return e;
}

const b64 = (u8) => btoa(String.fromCharCode(...u8));
const unb64 = (s) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0));
const rand = (n) => crypto.getRandomValues(new Uint8Array(n));
const u32 = (n) => { const b = new Uint8Array(4); new DataView(b.buffer).setUint32(0, n); return b; };
const nonce = (prefix, i) => { const n = new Uint8Array(12); n.set(prefix); new DataView(n.buffer).setUint32(8, i >>> 0); return n; };
const chunkAAD = (i, final) => { const a = new Uint8Array(10); a.set(te.encode('GNV1c')); new DataView(a.buffer).setUint32(5, i); a[9] = final ? 1 : 0; return a; };

async function passKey(passphrase, salt, iter) {
  const base = await crypto.subtle.importKey('raw', te.encode(passphrase), 'PBKDF2', false, ['deriveKey']);
  return crypto.subtle.deriveKey({ name: 'PBKDF2', hash: 'SHA-256', salt, iterations: iter }, base, { name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt']);
}

async function wrapKey(raw, passphrase) {
  const salt = rand(16), iv = rand(12);
  const pk = await passKey(passphrase, salt, ITER);
  const ct = new Uint8Array(await crypto.subtle.encrypt({ name: 'AES-GCM', iv }, pk, raw));
  const key = new Uint8Array(12 + ct.length);
  key.set(iv);
  key.set(ct, 12);
  return JSON.stringify({ v: 1, kdf: 'PBKDF2-SHA256', iter: ITER, salt: b64(salt), key: b64(key) });
}

async function unwrapKey(config, passphrase) {
  if (config.v !== 1 || config.kdf !== 'PBKDF2-SHA256') throw new Error('Unknown key file version.');
  const pk = await passKey(passphrase, unb64(config.salt), config.iter);
  const w = unb64(config.key);
  try {
    return new Uint8Array(await crypto.subtle.decrypt({ name: 'AES-GCM', iv: w.slice(0, 12) }, pk, w.slice(12)));
  } catch {
    throw new Error('The passphrase is wrong.');
  }
}

export async function encryptFile(key, file, progress) {
  const prefix = rand(8);
  const header = te.encode(JSON.stringify({ name: file.name, mime: file.type || 'application/octet-stream', size: file.size, mtime: Math.floor((file.lastModified || Date.now()) / 1000) }));
  const head = new Uint8Array(await crypto.subtle.encrypt({ name: 'AES-GCM', iv: nonce(prefix, 0xFFFFFFFF), additionalData: te.encode('GNV1h') }, key, header));
  const parts = [te.encode('GNV1'), prefix, u32(head.length), head];
  const n = Math.max(1, Math.ceil(file.size / CHUNK));
  for (let i = 0; i < n; i++) {
    const pt = new Uint8Array(await file.slice(i * CHUNK, (i + 1) * CHUNK).arrayBuffer());
    const ct = new Uint8Array(await crypto.subtle.encrypt({ name: 'AES-GCM', iv: nonce(prefix, i), additionalData: chunkAAD(i, i === n - 1) }, key, pt));
    parts.push(u32(ct.length), ct);
    progress?.((i + 1) / n);
  }
  return new Blob(parts, { type: 'application/octet-stream' });
}

async function readHeader(key, bytes) {
  if (bytes.length < 16 || td.decode(bytes.slice(0, 4)) !== 'GNV1') throw new Error('Not a vault file.');
  const prefix = bytes.slice(4, 12);
  const hl = new DataView(bytes.buffer, bytes.byteOffset).getUint32(12);
  if (hl < 16 || hl > 65536) throw new Error('Damaged file.');
  if (bytes.length < 16 + hl) return { need: 16 + hl };
  try {
    const pt = await crypto.subtle.decrypt({ name: 'AES-GCM', iv: nonce(prefix, 0xFFFFFFFF), additionalData: te.encode('GNV1h') }, key, bytes.slice(16, 16 + hl));
    return { header: JSON.parse(td.decode(pt)), prefix, end: 16 + hl };
  } catch {
    throw new Error('This file belongs to another vault, or is damaged.');
  }
}

export async function decryptFile(key, buf) {
  const bytes = new Uint8Array(buf);
  const { header, prefix, end, need } = await readHeader(key, bytes);
  if (need) throw new Error('The file is cut short.');
  const dv = new DataView(bytes.buffer, bytes.byteOffset);
  const out = [];
  let pos = end, total = 0;
  for (let i = 0; ; i++) {
    if (pos + 4 > bytes.length) throw new Error('The file is cut short.');
    const cl = dv.getUint32(pos);
    pos += 4;
    if (cl < 16 || pos + cl > bytes.length) throw new Error('The file is cut short.');
    const final = pos + cl === bytes.length;
    let pt;
    try {
      pt = new Uint8Array(await crypto.subtle.decrypt({ name: 'AES-GCM', iv: nonce(prefix, i), additionalData: chunkAAD(i, final) }, key, bytes.slice(pos, pos + cl)));
    } catch {
      throw new Error(`Part ${i + 1} of the file is damaged or the file was cut short.`);
    }
    out.push(pt);
    total += pt.length;
    pos += cl;
    if (final) break;
  }
  if (total !== header.size) throw new Error('The file has the wrong size.');
  return { header, blob: new Blob(out, { type: header.mime || 'application/octet-stream' }) };
}

// --- server ---

async function api(path, opts = {}) {
  const r = await fetch(API + path, { credentials: 'same-origin', ...opts, headers: { requesttoken: CSRF, ...(opts.headers || {}) } });
  if (!r.ok) {
    const j = await r.json().catch(() => ({}));
    throw new Error(j.error || `Request failed (${r.status})`);
  }
  return r;
}

const fileURL = (name) => 'file?name=' + encodeURIComponent(name);

async function headerOf(name) {
  let size = 4096;
  for (;;) {
    const r = await api(fileURL(name), { headers: { Range: `bytes=0-${size - 1}` } });
    const bytes = new Uint8Array(await r.arrayBuffer());
    const res = await readHeader(dataKey, bytes);
    if (!res.need) return res.header;
    if (res.need <= size || bytes.length < size) throw new Error('Damaged file.');
    size = res.need;
  }
}

// --- UI ---

// show replaces the page below the Files › Vault breadcrumbs.
function show(...kids) {
  const pill = el('span', { class: 'badge', title: 'Encrypted in this browser; the server cannot read these files' });
  pill.innerHTML = LOCK + ' end-to-end encrypted';
  const crumbs = el('nav', { class: 'crumbs', 'aria-label': 'Folder' }, el('a', { href: ROOT }, 'Files'), ' › ', el('a', { href: location.pathname + location.search }, 'Vault'), ' ', pill);
  box.replaceChildren(crumbs, ...kids.filter((k) => k != null));
}

function msg(text, cls = 'muted') {
  return el('p', { class: cls }, text);
}

function touch() {
  clearTimeout(lockTimer);
  if (dataKey) lockTimer = setTimeout(lock, AUTO_LOCK);
}

function lock() {
  dataKey = null;
  rawKey = null;
  clearTimeout(lockTimer);
  start();
}

async function unlockWith(raw) {
  rawKey = raw;
  dataKey = await crypto.subtle.importKey('raw', raw, { name: 'AES-GCM' }, false, ['encrypt', 'decrypt']);
  touch();
}

function setupView() {
  const err = msg('', 'err');
  err.hidden = true;
  const form = el('form', { class: 'stack', style: 'max-width:460px' },
    el('label', {}, 'Passphrase', el('input', { type: 'password', name: 'p1', autocomplete: 'new-password', minlength: 10, required: true })),
    el('label', {}, 'Repeat the passphrase', el('input', { type: 'password', name: 'p2', autocomplete: 'new-password', minlength: 10, required: true })),
    el('label', { class: 'row', style: 'gap:8px' }, el('input', { type: 'checkbox', name: 'ok', required: true }),
      'I understand that nobody, not even the administrator, can open my vault files if I forget this passphrase.'),
    err, el('button', { class: 'btn' }, 'Create my vault'));
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    err.hidden = true;
    if (form.p1.value !== form.p2.value) { err.textContent = 'The passphrases do not match.'; err.hidden = false; return; }
    if (form.p1.value.length < 10) { err.textContent = 'Use at least 10 characters (several words are best).'; err.hidden = false; return; }
    form.querySelector('button').disabled = true;
    try {
      const raw = rand(32);
      const config = await wrapKey(raw, form.p1.value);
      await api('config', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: config });
      await unlockWith(raw);
      listView();
    } catch (ex) {
      err.textContent = ex.message;
      err.hidden = false;
      form.querySelector('button').disabled = false;
    }
  });
  show(msg('The Vault is a folder for your most private files. They are encrypted in this browser with a passphrase before they are uploaded: the server, its backups and sync apps only see unreadable files with random names.'),
    msg('Choose a long passphrase you do not use anywhere else. It cannot be reset: without it, the files in the vault are lost.', 'err'),
    form);
}

function unlockView(config, plainCount) {
  const err = msg('', 'err');
  err.hidden = true;
  const form = el('form', { class: 'row', style: 'max-width:520px' },
    el('input', { type: 'password', name: 'p', autocomplete: 'current-password', placeholder: 'Vault passphrase', 'aria-label': 'Vault passphrase', required: true, style: 'flex:1', autofocus: true }),
    el('button', { class: 'btn' }, 'Unlock'));
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    err.hidden = true;
    const btn = form.querySelector('button');
    btn.disabled = true;
    btn.textContent = 'Unlocking…';
    try {
      await unlockWith(await unwrapKey(config, form.p.value));
      listView();
    } catch (ex) {
      err.textContent = ex.message;
      err.hidden = false;
      btn.disabled = false;
      btn.textContent = 'Unlock';
    }
  });
  show(msg('The vault is locked. Enter your vault passphrase to see and add files; it stays in this tab only and locks again after 15 minutes without activity.'), form, err,
    plainCount ? msg(`${plainCount} ${plainCount === 1 ? 'file in this folder is' : 'files in this folder are'} not encrypted yet. Unlock the vault to encrypt ${plainCount === 1 ? 'it' : 'them'}.`, 'err') : null);
  form.p.focus();
}

async function download(name) {
  const r = await api(fileURL(name));
  return decryptFile(dataKey, await r.arrayBuffer());
}

function saveBlob(blob, name) {
  const url = URL.createObjectURL(blob);
  const a = el('a', { href: url, download: name });
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 60000);
}

async function listView() {
  touch();
  show(msg('Loading…'));
  const { files, plain } = await (await api('list')).json();
  const rows = [];
  const status = msg('');
  const input = el('input', { type: 'file', multiple: true, hidden: true });
  const uploads = el('div');
  const table = el('table');
  const lockBtn = el('button', { class: 'btn light small', type: 'button', onclick: lock }, 'Lock');
  const addBtn = el('button', { class: 'btn small', type: 'button', onclick: () => input.click() }, 'Add files');
  input.addEventListener('change', () => { uploadAll([...input.files]); input.value = ''; });

  async function uploadAll(list) {
    for (const f of list) {
      touch();
      const line = msg(`${f.name}: encrypting…`);
      uploads.append(line);
      try {
        const blob = await encryptFile(dataKey, f, (p) => { line.textContent = `${f.name}: encrypting ${Math.round(p * 100)}%`; });
        line.textContent = `${f.name}: uploading ${fmtSize(blob.size)}…`;
        const id = b64(rand(18)).replace(/\+/g, '-').replace(/\//g, '_') + '.gnv';
        await api(fileURL(id), { method: 'PUT', body: blob });
        line.remove();
      } catch (ex) {
        line.className = 'err';
        line.textContent = `${f.name}: ${ex.message}`;
      }
    }
    listView();
  }

  box.ondragover = (e) => { e.preventDefault(); box.classList.add('drop'); };
  box.ondragleave = () => box.classList.remove('drop');
  box.ondrop = (e) => { e.preventDefault(); box.classList.remove('drop'); if (dataKey) uploadAll([...e.dataTransfer.files]); };

  const changePw = el('details', { style: 'margin-top:16px' }, el('summary', {}, 'Change the passphrase'));
  {
    const err = msg('', 'err');
    err.hidden = true;
    const form = el('form', { class: 'stack', style: 'max-width:420px;margin-top:8px' },
      el('label', {}, 'New passphrase', el('input', { type: 'password', name: 'p1', autocomplete: 'new-password', minlength: 10, required: true })),
      el('label', {}, 'Repeat it', el('input', { type: 'password', name: 'p2', autocomplete: 'new-password', minlength: 10, required: true })),
      err, el('button', { class: 'btn small' }, 'Change'));
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      err.hidden = true;
      if (form.p1.value !== form.p2.value) { err.textContent = 'The passphrases do not match.'; err.hidden = false; return; }
      try {
        await api('config?replace=1', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: await wrapKey(rawKey, form.p1.value) });
        form.reset();
        changePw.open = false;
        status.textContent = 'The passphrase was changed. The files did not need to change.';
      } catch (ex) {
        err.textContent = ex.message;
        err.hidden = false;
      }
    });
    changePw.append(msg('The files stay as they are: only the key file is written again with the new passphrase.'), form);
  }

  // Files put into the folder some other way (a sync app, Move in Files):
  // not encrypted until they are encrypted here.
  let plainBox = null;
  if (plain.length) {
    const encryptPlain = async (list, btn) => {
      if (!confirm(`Encrypt ${list.length === 1 ? `“${list[0].name}”` : `${list.length} files`}? The unencrypted ${list.length === 1 ? 'original is' : 'originals are'} then deleted for good (not kept in the trash).`)) return;
      btn.disabled = true;
      for (const p of list) {
        touch();
        btn.textContent = `Encrypting ${p.name}…`;
        try {
          const r = await api('plain?name=' + encodeURIComponent(p.name));
          const type = (r.headers.get('Content-Type') || '').split(';')[0] || 'application/octet-stream';
          const file = new File([await r.blob()], p.name, { type, lastModified: p.mtime * 1000 });
          const blob = await encryptFile(dataKey, file);
          const id = b64(rand(18)).replace(/\+/g, '-').replace(/\//g, '_') + '.gnv';
          await api(fileURL(id), { method: 'PUT', body: blob });
          // Only once the encrypted copy is stored, and it reads back.
          await download(id);
          await api('plain?name=' + encodeURIComponent(p.name), { method: 'DELETE' });
        } catch (ex) {
          alert(`${p.name}: ${ex.message}`);
          break;
        }
      }
      listView();
    };
    const t = el('table', {}, plain.map((p) => el('tr', {},
      el('td', { class: 'n' }, p.name), el('td', { class: 'r' }, fmtSize(p.size)),
      el('td', { class: 'r' }, el('button', { class: 'btn small', type: 'button', onclick: (e) => encryptPlain([p], e.target) }, 'Encrypt')))));
    plainBox = el('div', { class: 'err', style: 'margin:0 0 14px' },
      el('div', { class: 'row', style: 'justify-content:space-between' },
        el('b', {}, `${plain.length} ${plain.length === 1 ? 'file is' : 'files are'} not encrypted`),
        plain.length > 1 ? el('button', { class: 'btn small', type: 'button', onclick: (e) => encryptPlain(plain, e.target) }, 'Encrypt all') : null),
      el('p', { style: 'margin:6px 0' }, 'They were put into this folder without going through the vault (for example by a sync app), so the server can read them.'), t);
  }

  show(plainBox, el('div', { class: 'row', style: 'justify-content:space-between;margin-bottom:8px' },
    el('span', { class: 'muted' }, `${files.length} encrypted ${files.length === 1 ? 'file' : 'files'} · drop files here to add them`),
    el('span', { class: 'row' }, addBtn, lockBtn)), input, uploads, status, table, changePw,
  msg(el('span', {}, 'On your devices the vault syncs as encrypted .gnv files (',
    el('a', { href: RAW }, 'show them'), '). Without this page they can be opened with talanor vault decrypt.')));

  if (!files.length) {
    table.append(el('tr', {}, el('td', { class: 'muted' }, 'The vault is empty.')));
    return;
  }
  files.sort((a, b) => b.mtime - a.mtime);
  const items = [];
  for (const f of files) {
    const nameCell = el('td', { class: 'n' }, el('span', { class: 'muted' }, 'Decrypting…'));
    const sizeCell = el('td', { class: 'r' }, fmtSize(f.size));
    const acts = el('td', { class: 'r acts' });
    table.append(el('tr', {}, nameCell, sizeCell, acts));
    rows.push({ f, nameCell, sizeCell, acts });
  }
  for (const r of rows) {
    try {
      const h = await headerOf(r.f.name);
      const item = { name: h.name, mime: h.mime, size: h.size, file: r.f.name };
      items.push(item);
      const open = el('a', { href: '#', onclick: (e) => { e.preventDefault(); view(item); } }, h.name);
      r.nameCell.replaceChildren(open, el('div', { class: 'muted' }, new Date(h.mtime * 1000).toLocaleString()));
      r.sizeCell.textContent = fmtSize(h.size);
      r.acts.append(
        el('button', { class: 'btn light small', type: 'button', onclick: async () => {
          touch();
          try { const { header, blob } = await download(r.f.name); saveBlob(blob, header.name); } catch (ex) { alert(ex.message); }
        } }, 'Download'), ' ',
        el('button', { class: 'btn danger small', type: 'button', onclick: async () => {
          if (!confirm(`Delete “${h.name}” from the vault? It goes to the trash (still encrypted).`)) return;
          try { await api(fileURL(r.f.name), { method: 'DELETE' }); listView(); } catch (ex) { alert(ex.message); }
        } }, 'Delete'));
    } catch (ex) {
      r.nameCell.replaceChildren(el('span', { class: 'err' }, `${r.f.name}: ${ex.message}`));
    }
  }

  async function view(item) {
    touch();
    try {
      const { blob } = await download(item.file);
      const url = URL.createObjectURL(blob);
      openViewer([{ name: item.name, mime: item.mime, size: item.size, src: url,
        actions: [{ label: 'Download', run: () => { saveBlob(blob, item.name); return false; } }] }]);
      setTimeout(() => URL.revokeObjectURL(url), 10 * 60 * 1000);
    } catch (ex) {
      alert(ex.message);
    }
  }
}

async function start() {
  if (!window.crypto || !crypto.subtle) {
    show(msg('The vault needs a browser with Web Crypto, and the server opened over HTTPS.', 'err'));
    return;
  }
  try {
    const { config, plain } = await (await api('list')).json();
    if (!config) return setupView();
    const cfg = await (await api('config')).json();
    if (dataKey) return listView();
    unlockView(cfg, plain.length);
  } catch (ex) {
    show(msg(ex.message, 'err'));
  }
}

document.addEventListener('pointerdown', touch);
document.addEventListener('keydown', touch);
start();
