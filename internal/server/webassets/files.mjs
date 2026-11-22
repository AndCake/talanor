// Enhancements for the Files page: context menu, selection, live filter,
// drag and drop uploads with progress. The page works without this file.

import { openViewer } from './viewer.mjs';

document.documentElement.classList.add('js');

const root = document.getElementById('fx');
const $ = (id) => document.getElementById(id);
const rows = () => [...document.querySelectorAll('#fx-rows tr.fx-row')];

// --- menus (row ⋯ menus, upload, new folder) ---

function closeMenus(except) {
  for (const d of document.querySelectorAll('details.dd[open]')) {
    if (d !== except && !d.contains(except)) d.open = false;
  }
}

function resetPop(d) {
  const pop = d.querySelector('.pop');
  if (pop?.classList.contains('at')) {
    pop.classList.remove('at');
    pop.style.left = pop.style.top = '';
  }
}

document.addEventListener('toggle', (e) => {
  const d = e.target;
  if (!(d instanceof HTMLDetailsElement) || !d.classList.contains('dd')) return;
  if (d.open) {
    closeMenus(d);
    d.querySelector('.pop input[type=text]')?.focus();
  } else {
    resetPop(d);
  }
}, true);

document.addEventListener('click', (e) => {
  if (!e.target.closest('details.dd')) closeMenus();
});

addEventListener('keydown', (e) => {
  if (e.key === 'Escape') {
    const open = document.querySelector('details.dd[open]');
    if (open) {
      open.open = false;
      open.querySelector('summary')?.focus();
    }
  }
  if (e.key === '/' && !/^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName)) {
    e.preventDefault();
    $('fx-q')?.focus();
  }
});

// Right click on a row opens its menu at the pointer.
$('fx-rows')?.addEventListener('contextmenu', (e) => {
  const row = e.target.closest('tr.fx-row');
  if (!row || e.shiftKey) return; // shift + right click: the browser's menu
  const d = row.querySelector('details.rowmenu');
  if (!d) return;
  e.preventDefault();
  closeMenus();
  d.open = true;
  const pop = d.querySelector('.pop');
  pop.classList.add('at');
  const w = pop.offsetWidth;
  const h = pop.offsetHeight;
  pop.style.left = `${Math.max(8, Math.min(e.clientX, innerWidth - w - 8))}px`;
  pop.style.top = `${Math.max(8, Math.min(e.clientY, innerHeight - h - 8))}px`;
  pop.querySelector('.mi')?.focus({ preventScroll: true });
});
addEventListener('scroll', () => {
  const at = document.querySelector('details.dd[open] .pop.at');
  if (at) at.closest('details').open = false;
}, { passive: true });

// Clicking the empty part of a row opens it; ctrl/cmd-click selects.
$('fx-rows')?.addEventListener('click', (e) => {
  const row = e.target.closest('tr.fx-row');
  if (!row || e.target.closest('a,button,input,details,label')) return;
  if (e.ctrlKey || e.metaKey) {
    const cb = row.querySelector('.ck input');
    cb.checked = !cb.checked;
    updateSelection();
    return;
  }
  if (row.dataset.view) preview(row);
  else location.href = row.dataset.href;
});

// --- preview ---

function preview(row) {
  const files = rows().filter((r) => r.dataset.view && !r.hidden);
  const items = files.map((r) => ({
    name: r.dataset.name,
    mime: r.dataset.mime,
    size: Number(r.dataset.size),
    src: r.dataset.view,
    download: r.dataset.dl,
    image: r.dataset.big || '',
    actions: r.querySelector('[data-act=move]') ? [{ label: 'Move or copy…', run: () => (openMove([r.dataset.path], r.dataset.name), true) }] : [],
  }));
  openViewer(items, Math.max(0, files.indexOf(row)));
}

document.addEventListener('click', (e) => {
  const a = e.target.closest('.fx-name, .fx-open');
  if (!a || e.ctrlKey || e.metaKey || e.shiftKey || e.button !== 0) return;
  const row = a.closest('tr.fx-row');
  if (!row?.dataset.view) return;
  e.preventDefault();
  closeMenus();
  preview(row);
});

// Confirm deletes.
document.addEventListener('submit', (e) => {
  const what = e.target.dataset?.confirm;
  if (!what) return;
  const n = selected().length;
  const msg = what === 'selected' ? `Delete ${n} selected item${n === 1 ? '' : 's'}?` : `Delete “${what}”?`;
  if (!confirm(msg)) e.preventDefault();
});

// --- rename dialog ---

const renameDlg = $('fx-rename');
document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-act=rename]');
  if (!b) return;
  closeMenus();
  const f = renameDlg.querySelector('form').elements;
  f.namedItem('dir').value = b.dataset.dir;
  f.namedItem('name').value = b.dataset.name;
  const input = f.namedItem('newname');
  input.value = b.dataset.name;
  renameDlg.showModal();
  // Select the name without the extension.
  const dot = b.dataset.name.lastIndexOf('.');
  input.focus();
  input.setSelectionRange(0, dot > 0 ? dot : b.dataset.name.length);
});
renameDlg?.querySelector('[data-close]')?.addEventListener('click', () => renameDlg.close());
renameDlg?.addEventListener('click', (e) => {
  if (e.target === renameDlg) renameDlg.close();
});

// --- selection ---

const selected = () => rows().filter((r) => r.querySelector('.ck input')?.checked);

function updateSelection() {
  const sel = selected();
  for (const r of rows()) r.classList.toggle('sel', !!r.querySelector('.ck input')?.checked);
  const bar = $('fx-bulk');
  if (!bar) return;
  bar.hidden = sel.length === 0;
  $('fx-selcount').textContent = `${sel.length} selected`;
  const q = new URLSearchParams();
  for (const r of sel) q.append('path', r.dataset.path);
  $('fx-bulk-dl').href = `${new URL('zip', location.href).pathname}?${q}`;
  const visible = rows().filter((r) => !r.hidden);
  const all = $('fx-all');
  if (all) {
    all.checked = visible.length > 0 && visible.every((r) => r.querySelector('.ck input').checked);
    all.indeterminate = !all.checked && sel.length > 0;
  }
}

$('fx-rows')?.addEventListener('change', (e) => {
  if (e.target.matches('.ck input')) updateSelection();
});
$('fx-all')?.addEventListener('change', (e) => {
  for (const r of rows()) if (!r.hidden) r.querySelector('.ck input').checked = e.target.checked;
  updateSelection();
});
$('fx-bulk-clear')?.addEventListener('click', () => {
  for (const r of rows()) r.querySelector('.ck input').checked = false;
  updateSelection();
});
updateSelection(); // the browser may restore checkboxes on back

// --- live filter ---

const search = $('fx-q');
const searching = root?.dataset.searching === '1';
search?.addEventListener('input', () => {
  if (searching) return; // server results: Enter searches again
  const q = search.value.trim().toLowerCase();
  let shown = 0;
  for (const r of rows()) {
    r.hidden = q !== '' && !r.dataset.name.toLowerCase().includes(q);
    if (r.hidden) r.querySelector('.ck input').checked = false; // never act on what is not shown
    else shown++;
  }
  $('fx-nomatch').hidden = !(q && shown === 0 && rows().length);
  $('fx-hint').hidden = !q;
  updateSelection();
});
search?.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && search.value) {
    search.value = '';
    search.dispatchEvent(new Event('input'));
  }
});

// --- relative times ---

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' });
for (const t of document.querySelectorAll('time[data-t]')) {
  const d = new Date(Number(t.dataset.t) * 1000);
  const s = (Date.now() - d) / 1000;
  t.title = d.toLocaleString();
  if (s < 0) continue;
  if (s < 60) t.textContent = 'just now';
  else if (s < 3600) t.textContent = rtf.format(-Math.round(s / 60), 'minute');
  else if (s < 86400) t.textContent = rtf.format(-Math.round(s / 3600), 'hour');
  else if (s < 7 * 86400) t.textContent = rtf.format(-Math.round(s / 86400), 'day');
  else t.textContent = d.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: d.getFullYear() === new Date().getFullYear() ? undefined : 'numeric' });
}

// --- uploads ---

const upForm = $('fx-upload');

function fmtSize(n) {
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n < 10 && i ? n.toFixed(1) : Math.round(n)} ${u[i]}`;
}

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

let panel = null;

function uploadPanel() {
  if (panel) return panel;
  const box = el('div', 'fx-up');
  box.setAttribute('role', 'status');
  const head = el('div', 'fx-up-head');
  const title = el('span');
  const close = el('button', 'btn small light', 'Close');
  close.hidden = true;
  close.addEventListener('click', () => location.reload());
  head.append(title, close);
  const bar = el('div', 'fx-up-bar');
  const fill = el('i');
  bar.append(fill);
  const list = el('ul');
  box.append(head, bar, list);
  document.body.append(box);
  panel = { box, title, close, fill, list };
  return panel;
}

// upload sends the files one by one; each item is {file, sub}.
async function upload(items) {
  if (!upForm || !items.length) return;
  closeMenus();
  const p = uploadPanel();
  const total = items.reduce((n, i) => n + i.file.size, 0) || 1;
  let sent = 0;
  let failed = 0;
  const lis = items.map(({ file, sub }) => {
    const li = el('li');
    const pb = el('div', 'pb');
    pb.append(el('i'));
    li.append(el('span', 'nm', sub ? `${sub}/${file.name}` : file.name), el('span', 'st', fmtSize(file.size)), pb);
    p.list.append(li);
    return li;
  });
  for (let i = 0; i < items.length; i++) {
    const { file, sub } = items[i];
    const li = lis[i];
    p.title.textContent = `Uploading ${i + 1} of ${items.length}…`;
    li.scrollIntoView({ block: 'nearest' });
    try {
      await send(file, sub, (loaded) => {
        li.querySelector('.pb i').style.width = `${(loaded / (file.size || 1)) * 100}%`;
        p.fill.style.width = `${((sent + loaded) / total) * 100}%`;
      });
      li.classList.add('ok');
      li.querySelector('.st').textContent = '✓';
    } catch (err) {
      failed++;
      li.classList.add('bad');
      li.querySelector('.st').textContent = err.message;
    }
    sent += file.size;
    p.fill.style.width = `${(sent / total) * 100}%`;
  }
  const ok = items.length - failed;
  if (!failed) {
    p.title.textContent = `${ok} file${ok === 1 ? '' : 's'} uploaded`;
    setTimeout(() => location.reload(), 500);
  } else {
    p.title.textContent = `${ok} uploaded, ${failed} failed`;
    p.close.hidden = false;
  }
}

function send(file, sub, progress) {
  return new Promise((resolve, reject) => {
    const url = new URL(upForm.action);
    url.searchParams.set('ajax', '1');
    if (sub) url.searchParams.set('sub', sub);
    const fd = new FormData();
    fd.append('files', file, file.name);
    const x = new XMLHttpRequest();
    x.open('POST', url);
    x.upload.onprogress = (e) => progress(e.loaded);
    x.onload = () => {
      let body = {};
      try {
        body = JSON.parse(x.responseText);
      } catch (e) {
        // not JSON: logged out, proxy error page, …
      }
      if (x.status === 200 && body.uploaded > 0) resolve();
      else reject(new Error(body.error?.replace(/^[^:]*: /, '') || (x.status === 413 ? 'too large' : x.status === 200 ? 'invalid name' : `failed (${x.status})`)));
    };
    x.onerror = () => reject(new Error('connection lost'));
    x.send(fd);
  });
}

const fromInput = (input) => [...input.files].map((file) => {
  const rel = file.webkitRelativePath || '';
  return { file, sub: rel.includes('/') ? rel.slice(0, rel.lastIndexOf('/')) : '' };
});

$('fx-files')?.addEventListener('change', (e) => upload(fromInput(e.target)));
$('fx-folder')?.addEventListener('change', (e) => upload(fromInput(e.target)));

// Drag and drop, including folders.
async function entryFiles(entry, sub, out) {
  if (entry.isFile) {
    const file = await new Promise((res, rej) => entry.file(res, rej));
    out.push({ file, sub });
  } else if (entry.isDirectory) {
    const dir = sub ? `${sub}/${entry.name}` : entry.name;
    const reader = entry.createReader();
    for (;;) {
      const batch = await new Promise((res, rej) => reader.readEntries(res, rej));
      if (!batch.length) break;
      for (const e of batch) await entryFiles(e, dir, out);
    }
  }
}

if (upForm) {
  const overlay = el('div', 'fx-drop');
  overlay.hidden = true;
  const inner = el('div');
  inner.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 16V4M7 9l5-5 5 5M4 15v3a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-3"/></svg>';
  const crumbs = [...document.querySelectorAll('.crumbs a')].map((a) => a.textContent);
  inner.append('Drop to upload', el('small', null, `into ${crumbs.join(' / ')}`));
  overlay.append(inner);
  document.body.append(overlay);

  let depth = 0;
  const hasFiles = (e) => [...(e.dataTransfer?.types || [])].includes('Files');
  addEventListener('dragenter', (e) => {
    if (!hasFiles(e)) return;
    depth++;
    overlay.hidden = false;
  });
  addEventListener('dragleave', (e) => {
    if (!hasFiles(e)) return;
    depth = Math.max(0, depth - 1);
    if (!depth) overlay.hidden = true;
  });
  addEventListener('dragover', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'copy';
  });
  addEventListener('drop', async (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    depth = 0;
    overlay.hidden = true;
    const entries = [...e.dataTransfer.items].map((i) => i.webkitGetAsEntry?.()).filter(Boolean);
    const plain = [...e.dataTransfer.files];
    const items = [];
    if (entries.length) {
      try {
        for (const en of entries) await entryFiles(en, '', items);
      } catch (err) {
        items.length = 0;
        for (const file of plain) items.push({ file, sub: '' });
      }
    } else {
      for (const file of plain) items.push({ file, sub: '' });
    }
    upload(items);
  });
}

// --- move or copy ---

const moveDlg = $('fx-move');
const FOLDER = 'M3 6.5A1.5 1.5 0 0 1 4.5 5h4.6l2 2h8.4A1.5 1.5 0 0 1 21 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z';
// The people drawn on a shared folder (kindIcons["folder-shared"] in webfiles.go).
const SHARED_GLYPH = '<circle cx="10" cy="11.4" r="1.9"/><path d="M6.6 17a3.4 3.4 0 0 1 6.8 0"/><circle cx="15.3" cy="11.9" r="1.6"/><path d="M14.9 14.5a2.9 2.9 0 0 1 3.3 2.5"/>';
let moving = null; // {paths, dir}

function svgIcon(d, cls) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 24 24');
  s.setAttribute('aria-hidden', 'true');
  if (cls) s.setAttribute('class', cls);
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  p.setAttribute('d', d);
  if (d === FOLDER) p.setAttribute('class', 'fill');
  s.append(p);
  return s;
}

function openMove(paths, label) {
  if (!moveDlg || !paths.length) return;
  closeMenus();
  moving = { paths };
  $('fx-move-title').textContent = label ? `Move or copy “${label}”` : `Move or copy ${paths.length} item${paths.length === 1 ? '' : 's'}`;
  $('fx-move-paths').replaceChildren(...paths.map((p) => {
    const i = el('input');
    i.type = 'hidden';
    i.name = 'path';
    i.value = p;
    return i;
  }));
  moveDlg.showModal();
  loadFolders(root.dataset.dir || '/');
}

const parentOf = (p) => p.slice(0, p.lastIndexOf('/')) || '/';

async function loadFolders(dir) {
  moving.dir = dir;
  const list = $('fx-move-list');
  list.replaceChildren(Object.assign(el('li', 'none'), { textContent: 'Loading…' }));
  let data;
  try {
    const r = await fetch(`${new URL('folders', location.href).pathname}?dir=${encodeURIComponent(dir)}`, { credentials: 'same-origin' });
    data = await r.json();
    if (!r.ok) throw new Error(data.error);
  } catch (e) {
    list.replaceChildren(Object.assign(el('li', 'none'), { textContent: 'The folders could not be loaded.' }));
    return;
  }
  if (moving.dir !== dir) return;
  // Breadcrumbs
  const crumbs = $('fx-move-crumbs');
  crumbs.replaceChildren();
  const segs = dir.split('/').filter(Boolean);
  const parts = [['Files', '/'], ...segs.map((s, i) => [s, `/${segs.slice(0, i + 1).join('/')}`])];
  parts.forEach(([name, p], i) => {
    if (i) crumbs.append(el('span', 'sep', '›'));
    const b = el('button', null, name);
    b.type = 'button';
    b.addEventListener('click', () => loadFolders(p));
    crumbs.append(b);
  });
  // Folders; the moved folders themselves cannot be entered.
  const inside = (p) => moving.paths.some((m) => p === m || p.startsWith(`${m}/`));
  list.replaceChildren(...data.folders.map((f) => {
    const b = el('button');
    b.type = 'button';
    b.disabled = inside(f.path);
    const icon = svgIcon(FOLDER);
    if (f.shared) {
      const g = document.createElementNS('http://www.w3.org/2000/svg', 'g');
      g.setAttribute('class', 'glyph');
      g.innerHTML = SHARED_GLYPH;
      icon.append(g);
    }
    b.append(icon, f.name);
    if (f.shared) b.append(el('span', 'badge', 'shared'));
    b.append(svgIcon('M9 6l6 6-6 6', 'chev'));
    b.addEventListener('click', () => loadFolders(f.path));
    const li = el('li');
    li.append(b);
    return li;
  }));
  if (!data.folders.length) list.append(Object.assign(el('li', 'none'), { textContent: 'No sub folders' }));
  // Buttons
  const here = moving.paths.every((p) => parentOf(p) === dir);
  const blocked = !data.writable || inside(dir);
  $('fx-move-btn').disabled = blocked || here;
  $('fx-copy-btn').disabled = blocked;
  $('fx-move-note').textContent = !data.writable ? 'You cannot add files to this folder.' : here ? 'The selection is already in this folder.' : '';
  moveDlg.querySelector('input[name=dest]').value = dir;
}

document.addEventListener('click', (e) => {
  const b = e.target.closest('[data-act=move]');
  if (b) openMove([b.dataset.path], b.dataset.name);
});
$('fx-bulk-move')?.addEventListener('click', () => {
  const sel = selected();
  openMove(sel.map((r) => r.dataset.path), sel.length === 1 ? sel[0].dataset.name : '');
});
moveDlg?.querySelector('[data-close]')?.addEventListener('click', () => moveDlg.close());
moveDlg?.addEventListener('click', (e) => {
  if (e.target === moveDlg) moveDlg.close();
});

// ?open=<name> (links from search and notifications): show that file.
{
  const want = new URLSearchParams(location.search).get('open');
  const row = want && rows().find((r) => r.dataset.name === want);
  if (row) {
    row.scrollIntoView({ block: 'center' });
    row.classList.add('fx-hl');
    if (row.dataset.view) preview(row);
  }
}
