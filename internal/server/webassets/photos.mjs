// Photos app: timeline, albums (own and shared), map of places.
// Routes (location hash): #/ library, #/albums, #/album/<id>, #/map.

import { openViewer } from './viewer.mjs';

const root = document.getElementById('ph');
const BASE = root.dataset.base;
const CSRF = root.dataset.csrf;
const FILES = root.dataset.files;
const TILES = root.dataset.tiles;
const ATTRIBUTION = root.dataset.attribution;

const monthFmt = new Intl.DateTimeFormat(undefined, { month: 'long', year: 'numeric', timeZone: 'UTC' });
const dayFmt = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short', timeZone: 'UTC' });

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

async function api(path, body) {
  const opts = body ? { method: 'POST', headers: { 'Content-Type': 'application/json', requesttoken: CSRF }, body: JSON.stringify(body) } : {};
  const r = await fetch(BASE + 'api/' + path, opts);
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || `Request failed (${r.status})`);
  return j;
}

function toast(msg) {
  const t = el('div', { class: 'ph-toast', role: 'status' }, msg);
  document.body.append(t);
  setTimeout(() => t.remove(), 3500);
}

function fail(e) {
  toast(e.message || String(e));
}

const q = (o) => new URLSearchParams(Object.entries(o).filter(([, v]) => v)).toString();
const thumb = (it, album, size = 256) => `${BASE}api/preview?${q({ id: it.id, album, x: size, y: size })}`;
const fileURL = (id, album, dl) => `${BASE}api/file?${q({ id, album, dl: dl ? 1 : 0 })}`;

// --- dialogs ---

function dialog(title, body, buttons) {
  return new Promise((resolve) => {
    const d = el('dialog', { class: 'ph-dlg' }, el('h2', {}, title), body);
    const acts = el('div', { class: 'acts' });
    for (const b of buttons) {
      acts.append(el('button', { class: `ph-btn ${b.cls || ''}`, type: 'button', onclick: () => { d.close(); resolve(b.value); } }, b.label));
    }
    d.append(acts);
    d.addEventListener('close', () => { d.remove(); resolve(undefined); });
    document.body.append(d);
    d.showModal();
  });
}

async function askName(title, value = '', ok = 'Save') {
  const input = el('input', { type: 'text', value, maxlength: 120, 'aria-label': 'Album name' });
  const form = el('form', { method: 'dialog' }, input);
  const p = dialog(title, form, [{ label: 'Cancel' }, { label: ok, cls: 'primary', value: 'ok' }]);
  form.addEventListener('submit', (e) => { e.preventDefault(); form.closest('dialog').querySelector('.primary').click(); });
  setTimeout(() => { input.focus(); input.select(); });
  return (await p) === 'ok' ? input.value.trim() : null;
}

async function confirmDlg(title, text, ok, danger = true) {
  return (await dialog(title, el('p', {}, text), [{ label: 'Cancel' }, { label: ok, cls: danger ? 'danger' : 'primary', value: 'ok' }])) === 'ok';
}

// pickAlbum lets the user choose one of their albums (or the ones shared
// with them) or create a new one; returns an album id or null.
async function pickAlbum(files) {
  let albums;
  try {
    albums = await api('albums');
  } catch (e) {
    fail(e);
    return null;
  }
  let finish;
  const done = new Promise((r) => { finish = r; });
  const list = el('div', { class: 'list' });
  dialog(`Add ${files.length} ${files.length === 1 ? 'item' : 'items'} to an album`, list, [{ label: 'Cancel' }])
    .then((v) => { if (v === undefined && !list.dataset.busy) finish(null); });
  const run = async (fn) => {
    list.dataset.busy = '1';
    list.closest('dialog').close();
    try {
      finish(await fn());
    } catch (e) {
      fail(e);
      finish(null);
    }
  };
  list.append(el('button', { type: 'button', onclick: () => run(async () => {
    const name = await askName('New album', '', 'Create');
    if (!name) return null;
    const r = await api('album', { action: 'create', name, files });
    toast(`Added to “${name}”.`);
    return r.id;
  }) }, el('span', { class: 'ph-noimg' }), el('b', {}, 'New album…')));
  for (const a of [...albums.own, ...albums.shared]) {
    list.append(el('button', { type: 'button', onclick: () => run(async () => {
      const r = await api('album', { action: 'add', id: a.id, files });
      toast(r.added ? `Added to “${a.name}”.` : `Already in “${a.name}”.`);
      return a.id;
    }) }, a.cover ? el('img', { src: thumb({ id: a.cover }, a.id, 96), alt: '' }) : el('span', { class: 'ph-noimg' }),
    el('span', {}, el('b', {}, a.name), a.owner ? el('div', { class: 'muted' }, `Shared by ${a.owner}`) : null)));
  }
  return done;
}

// --- grid of photos ---

function liveItem(it, album) {
  return { name: it.n.replace(/\.[^.]+$/, '') + ' (Live)', mime: 'video/quicktime', size: 0, src: fileURL(it.l, album), download: fileURL(it.l, album, true) };
}

function viewerItems(items, album, extra) {
  return items.map((it) => {
    const actions = [];
    if (it.l) actions.push({ label: 'Play Live', run: () => { openViewer([liveItem(it, album)]); return false; } });
    if (!album || it.d) {
      actions.push({ label: 'Show in Files', run: () => { location.href = FILES + '?' + q({ dir: '/' + (it.d || '') }); return true; } });
    }
    if (extra) actions.push(...extra(it));
    return {
      name: it.n,
      mime: it.m,
      size: it.s,
      src: fileURL(it.id, album),
      download: fileURL(it.id, album, true),
      image: it.v ? '' : `${BASE}api/preview?${q({ id: it.id, album, x: 2048, y: 2048, a: 1 })}`,
      actions,
    };
  });
}

// PhotoGrid renders items grouped by month, a few hundred at a time, with
// a selection mode.
class PhotoGrid {
  constructor(container, items, { album, onOpen, onSelect } = {}) {
    this.items = items;
    this.album = album;
    this.onOpen = onOpen;
    this.onSelect = onSelect;
    this.selecting = false;
    this.selected = new Set();
    this.box = el('div');
    container.append(this.box);
    this.rendered = 0;
    this.lastMonth = null;
    this.grid = null;
    this.tiles = [];
    this.sentinel = el('div', { class: 'ph-more' });
    this.box.append(this.sentinel);
    this.io = new IntersectionObserver((es) => { if (es.some((e) => e.isIntersecting)) this.more(); }, { rootMargin: '1200px' });
    this.io.observe(this.sentinel);
    this.more();
  }

  more() {
    const end = Math.min(this.items.length, this.rendered + 400);
    for (let i = this.rendered; i < end; i++) {
      const it = this.items[i];
      const month = monthFmt.format(new Date(it.t * 1000));
      if (month !== this.lastMonth) {
        this.lastMonth = month;
        this.grid = el('div', { class: 'ph-grid' });
        this.sentinel.before(el('section', { class: 'ph-month' }, el('h2', {}, month), this.grid));
      }
      const tile = el('button', { class: 'ph-tile', type: 'button', 'data-i': i, title: `${it.n}\n${dayFmt.format(new Date(it.t * 1000))}${it.by ? `\nAdded by ${it.by}` : ''}` },
        el('img', { src: thumb(it, this.album), alt: it.n, loading: 'lazy', decoding: 'async' }),
        el('span', { class: 'check' }),
        it.v ? el('span', { class: 'badge' }, '▶') : it.l ? el('span', { class: 'badge' }, 'LIVE') : null,
        it.by ? el('span', { class: 'who' }, it.by) : null);
      tile.addEventListener('click', (e) => this.click(i, e));
      this.tiles[i] = tile;
      this.grid.append(tile);
    }
    this.rendered = end;
    if (end >= this.items.length) this.io.disconnect();
  }

  click(i, e) {
    if (!this.selecting && !e.shiftKey && !e.ctrlKey && !e.metaKey) {
      this.onOpen?.(i);
      return;
    }
    if (!this.selecting) this.setSelecting(true);
    if (e.shiftKey && this.anchor != null) {
      const [a, b] = [Math.min(this.anchor, i), Math.max(this.anchor, i)];
      for (let k = a; k <= b; k++) this.toggle(k, true);
    } else {
      this.toggle(i);
      this.anchor = i;
    }
    this.onSelect?.(this.selected);
  }

  toggle(i, on) {
    const id = this.items[i].id;
    const want = on ?? !this.selected.has(id);
    if (want) this.selected.add(id);
    else this.selected.delete(id);
    this.tiles[i]?.classList.toggle('on', want);
  }

  setSelecting(on) {
    this.selecting = on;
    this.box.classList.toggle('selecting', on);
    if (!on) {
      this.selected.clear();
      for (const t of this.tiles) t?.classList.remove('on');
    }
    this.onSelect?.(this.selected);
  }

  destroy() {
    this.io.disconnect();
  }
}

// --- views ---

let cleanup = null;

function tabs(active) {
  const t = el('nav', { class: 'ph-tabs', 'aria-label': 'Photos' },
    el('a', { href: '#/', class: active === 'library' ? 'on' : null }, 'Library'),
    el('a', { href: '#/albums', class: active === 'albums' ? 'on' : null }, 'Albums'),
    TILES ? el('a', { href: '#/map', class: active === 'map' ? 'on' : null }, 'Places') : null);
  return t;
}

// selectionBar switches the top bar between the normal tools and the
// selection tools of grid.
function selectionBar(bar, normal, grid, actions) {
  const count = el('span', { class: 'count' });
  const sel = el('div', { class: 'ph-bar ph-sel', hidden: true },
    el('button', { class: 'ph-btn', type: 'button', onclick: () => grid.setSelecting(false) }, 'Cancel'),
    count, el('span', { class: 'sp' }),
    actions.map((a) => {
      const b = el('button', { class: `ph-btn ${a.cls || ''}`, type: 'button', onclick: async () => {
        const ids = [...grid.selected];
        if (ids.length && (await a.run(ids)) !== false) grid.setSelecting(false);
      } }, a.label);
      a.btn = b;
      return b;
    }));
  bar.after(sel);
  grid.onSelect = (set) => {
    sel.hidden = !grid.selecting;
    bar.hidden = grid.selecting;
    count.textContent = set.size ? `${set.size} selected` : 'Select items';
    for (const a of actions) a.btn.disabled = !set.size;
  };
  normal.addEventListener('click', () => grid.setSelecting(true));
}

async function showLibrary(addTo) {
  root.replaceChildren(el('p', { class: 'ph-loading' }, 'Loading photos…'));
  const { items } = await api('library');
  const selectBtn = el('button', { class: 'ph-btn', type: 'button' }, 'Select');
  const bar = el('div', { class: 'ph-bar' }, tabs('library'), el('span', { class: 'sp' }), el('span', { class: 'count' }, `${items.length} items`), selectBtn);
  root.replaceChildren(bar);
  if (!items.length) {
    root.append(el('p', { class: 'ph-empty' }, 'No photos or videos yet. Upload pictures in Files or with the mobile app and they show up here.'));
    return;
  }
  const grid = new PhotoGrid(root, items, {
    onOpen: (i) => openViewer(viewerItems(items, 0, (it) => [{ label: 'Add to album…', run: () => { pickAlbum([it.id]); return false; } }]), i),
  });
  const actions = addTo
    ? [{ label: `Add to “${addTo.name}”`, cls: 'primary', run: async (ids) => {
      try {
        await api('album', { action: 'add', id: addTo.id, files: ids });
        location.hash = `#/album/${addTo.id}`;
      } catch (e) { fail(e); return false; }
    } }]
    : [{ label: 'Add to album…', cls: 'primary', run: async (ids) => (await pickAlbum(ids)) != null }];
  selectionBar(bar, selectBtn, grid, actions);
  if (addTo) grid.setSelecting(true);
  cleanup = () => grid.destroy();
}

function albumCard(a) {
  return el('a', { class: 'ph-album', href: `#/album/${a.id}` },
    el('div', { class: 'cover' }, a.cover ? el('img', { src: thumb({ id: a.cover }, a.id, 400), alt: '', loading: 'lazy' }) : 'Empty'),
    el('b', {}, a.name),
    el('span', {}, [`${a.count} ${a.count === 1 ? 'item' : 'items'}`, a.owner ? `shared by ${a.owner}` : a.shared ? 'shared' : '', a.link ? 'public link' : ''].filter(Boolean).join(' · ')));
}

async function showAlbums() {
  root.replaceChildren(el('p', { class: 'ph-loading' }, 'Loading albums…'));
  const albums = await api('albums');
  const bar = el('div', { class: 'ph-bar' }, tabs('albums'), el('span', { class: 'sp' }),
    el('button', { class: 'ph-btn primary', type: 'button', onclick: async () => {
      const name = await askName('New album', '', 'Create');
      if (!name) return;
      try {
        const r = await api('album', { action: 'create', name });
        location.hash = `#/album/${r.id}`;
      } catch (e) { fail(e); }
    } }, 'New album'));
  root.replaceChildren(bar);
  if (!albums.own.length && !albums.shared.length) {
    root.append(el('p', { class: 'ph-empty' }, 'No albums yet. Create one, or select pictures in the library and add them to an album.'));
    return;
  }
  if (albums.own.length) root.append(el('div', { class: 'ph-albums' }, albums.own.map(albumCard)));
  if (albums.shared.length) {
    root.append(el('h2', { class: 'ph-section' }, 'Shared with you'), el('div', { class: 'ph-albums' }, albums.shared.map(albumCard)));
  }
}

async function shareDialog(a) {
  let users;
  try {
    users = await api('users');
  } catch (e) {
    fail(e);
    return false;
  }
  const members = new Set(a.members.map((m) => m.name));
  const list = el('div', { class: 'list' }, users.length ? users.map((u) => el('label', {},
    el('input', { type: 'checkbox', value: u.name, checked: members.has(u.name) }), `${u.display} (${u.name})`))
    : el('p', { class: 'muted' }, 'There are no other accounts on this server.'));
  const link = el('input', { type: 'checkbox', checked: !!a.linkURL });
  const body = el('div', {}, el('p', { class: 'muted' }, 'People you share with see the album and can add their own pictures and videos.'), list,
    el('label', { style: 'display:flex;gap:8px;align-items:center;margin-top:12px' }, link, 'Public link (anyone with the link can view and download)'));
  if (a.linkURL) {
    const abs = new URL(a.linkURL, location.href).href;
    const inp = el('input', { type: 'text', readonly: true, value: abs, 'aria-label': 'Public link' });
    body.append(el('div', { class: 'link' }, inp, el('button', { class: 'ph-btn', type: 'button', onclick: async () => {
      try { await navigator.clipboard.writeText(abs); toast('Link copied.'); } catch { inp.select(); }
    } }, 'Copy')));
  }
  if ((await dialog(`Share “${a.name}”`, body, [{ label: 'Cancel' }, { label: 'Save', cls: 'primary', value: 'ok' }])) !== 'ok') return false;
  const picked = [...list.querySelectorAll('input:checked')].map((i) => i.value);
  try {
    await api('album', { action: 'share', id: a.id, users: picked, link: link.checked });
    return true;
  } catch (e) {
    fail(e);
    return false;
  }
}

async function showAlbum(id) {
  root.replaceChildren(el('p', { class: 'ph-loading' }, 'Loading album…'));
  let a;
  try {
    a = await api(`album?album=${id}`);
  } catch (e) {
    root.replaceChildren(el('div', { class: 'ph-bar' }, tabs('albums')), el('p', { class: 'ph-empty' }, e.message));
    return;
  }
  const reload = () => showAlbum(id);
  const selectBtn = el('button', { class: 'ph-btn', type: 'button', disabled: !a.items.length }, 'Select');
  const bar = el('div', { class: 'ph-bar' }, tabs('albums'), el('span', { class: 'sp' }), selectBtn);
  const people = a.members.map((m) => m.display);
  const sub = [`${a.items.length} ${a.items.length === 1 ? 'item' : 'items'}`,
    a.isOwner ? (people.length ? `shared with ${people.join(', ')}` : '') : `shared by ${a.owner.display}`,
    a.linkURL ? 'public link on' : ''].filter(Boolean).join(' · ');
  const btns = [el('button', { class: 'ph-btn primary', type: 'button', onclick: () => { addTarget = { id: a.id, name: a.name }; location.hash = '#/'; } }, 'Add photos')];
  if (a.isOwner) {
    btns.push(
      el('button', { class: 'ph-btn', type: 'button', onclick: async () => { if (await shareDialog(a)) reload(); } }, 'Share'),
      el('button', { class: 'ph-btn', type: 'button', onclick: async () => {
        const name = await askName('Rename album', a.name);
        if (!name || name === a.name) return;
        try { await api('album', { action: 'rename', id: a.id, name }); reload(); } catch (e) { fail(e); }
      } }, 'Rename'),
      el('button', { class: 'ph-btn danger', type: 'button', onclick: async () => {
        if (!(await confirmDlg('Delete album', `Delete “${a.name}”? The pictures stay in Files.`, 'Delete'))) return;
        try { await api('album', { action: 'delete', id: a.id }); location.hash = '#/albums'; } catch (e) { fail(e); }
      } }, 'Delete'));
  } else {
    btns.push(el('button', { class: 'ph-btn danger', type: 'button', onclick: async () => {
      if (!(await confirmDlg('Leave album', `Leave “${a.name}”? Pictures you added are no longer shown in it.`, 'Leave'))) return;
      try { await api('album', { action: 'leave', id: a.id }); location.hash = '#/albums'; } catch (e) { fail(e); }
    } }, 'Leave'));
  }
  root.replaceChildren(bar, el('div', { class: 'ph-head' }, el('h1', {}, a.name), el('p', {}, sub), el('div', { class: 'row' }, btns)));
  if (!a.items.length) {
    root.append(el('p', { class: 'ph-empty' }, 'This album is empty. Use “Add photos” to pick pictures from your library.'));
    return;
  }
  const removable = (it) => a.isOwner || it.mine;
  const grid = new PhotoGrid(root, a.items, {
    album: a.id,
    onOpen: (i) => openViewer(viewerItems(a.items, a.id, (it) => (removable(it) ? [{ label: 'Remove from album', danger: true, run: async () => {
      try { await api('album', { action: 'remove', id: a.id, files: [it.id] }); reload(); return true; } catch (e) { fail(e); return false; }
    } }] : [])), i),
  });
  selectionBar(bar, selectBtn, grid, [{ label: 'Remove from album', cls: 'danger', run: async (ids) => {
    const own = ids.filter((fid) => removable(a.items.find((x) => x.id === fid)));
    if (!own.length) { toast('You can only remove pictures you added.'); return false; }
    try { await api('album', { action: 'remove', id: a.id, files: own }); reload(); } catch (e) { fail(e); return false; }
  } }]);
  cleanup = () => grid.destroy();
}

// --- map ---

const TILE = 256;
const project = (lat, lon, z) => {
  const s = TILE * 2 ** z;
  const sin = Math.min(Math.max(Math.sin((lat * Math.PI) / 180), -0.9999), 0.9999);
  return [((lon + 180) / 360) * s, (0.5 - Math.log((1 + sin) / (1 - sin)) / (4 * Math.PI)) * s];
};

class TileMap {
  constructor(box, points, onPick) {
    this.box = box;
    this.points = points;
    this.onPick = onPick;
    this.tiles = el('div', { class: 'tiles' });
    this.marks = el('div', { class: 'marks' });
    const zoomBtn = (label, d) => el('button', { type: 'button', 'aria-label': label, onclick: (e) => { e.stopPropagation(); this.zoomAt(this.z + d); } }, d > 0 ? '+' : '−');
    box.append(this.tiles, this.marks, el('div', { class: 'zoom' }, zoomBtn('Zoom in', 1), zoomBtn('Zoom out', -1)), el('div', { class: 'attr' }, /openstreetmap/i.test(ATTRIBUTION || '') ? el('a', { href: 'https://www.openstreetmap.org/copyright', target: '_blank', rel: 'noopener' }, ATTRIBUTION) : (ATTRIBUTION || '')));
    this.fit();
    this.bind();
    this.ro = new ResizeObserver(() => this.render());
    this.ro.observe(box);
  }

  fit() {
    const w = this.box.clientWidth || 800;
    const h = this.box.clientHeight || 500;
    let lat0 = 90, lat1 = -90, lon0 = 180, lon1 = -180;
    for (const p of this.points) {
      lat0 = Math.min(lat0, p.la); lat1 = Math.max(lat1, p.la);
      lon0 = Math.min(lon0, p.lo); lon1 = Math.max(lon1, p.lo);
    }
    let z = 16;
    for (; z > 1; z--) {
      const [x0, y1] = project(lat0, lon0, z);
      const [x1, y0] = project(lat1, lon1, z);
      if (x1 - x0 < w - 120 && y1 - y0 < h - 120) break;
    }
    this.z = z;
    const [cx0, cy1] = project(lat0, lon0, z);
    const [cx1, cy0] = project(lat1, lon1, z);
    this.cx = (cx0 + cx1) / 2;
    this.cy = (cy0 + cy1) / 2;
  }

  zoomAt(z, px, py) {
    z = Math.max(1, Math.min(19, z));
    if (z === this.z) return;
    const w = this.box.clientWidth, h = this.box.clientHeight;
    px ??= w / 2; py ??= h / 2;
    // keep the world point under (px, py) in place
    const wx = this.cx - w / 2 + px, wy = this.cy - h / 2 + py;
    const f = 2 ** (z - this.z);
    this.cx = wx * f - px + w / 2;
    this.cy = wy * f - py + h / 2;
    this.z = z;
    this.render();
  }

  bind() {
    const ptrs = new Map();
    let pinch = 0;
    this.box.addEventListener('pointerdown', (e) => {
      if (e.target.closest('button')) return;
      this.box.setPointerCapture(e.pointerId);
      ptrs.set(e.pointerId, [e.clientX, e.clientY]);
      this.box.classList.add('drag');
      if (ptrs.size === 2) pinch = dist();
    });
    const dist = () => {
      const [a, b] = [...ptrs.values()];
      return Math.hypot(a[0] - b[0], a[1] - b[1]);
    };
    this.box.addEventListener('pointermove', (e) => {
      const last = ptrs.get(e.pointerId);
      if (!last) return;
      if (ptrs.size === 1) {
        this.cx -= e.clientX - last[0];
        this.cy -= e.clientY - last[1];
        this.render();
      }
      ptrs.set(e.pointerId, [e.clientX, e.clientY]);
      if (ptrs.size === 2 && pinch) {
        const d = dist();
        if (d / pinch > 1.6) { this.zoomAt(this.z + 1); pinch = d; }
        else if (d / pinch < 0.6) { this.zoomAt(this.z - 1); pinch = d; }
      }
    });
    const up = (e) => {
      ptrs.delete(e.pointerId);
      if (ptrs.size < 2) pinch = 0;
      if (!ptrs.size) this.box.classList.remove('drag');
    };
    this.box.addEventListener('pointerup', up);
    this.box.addEventListener('pointercancel', up);
    let wheelAt = 0;
    this.box.addEventListener('wheel', (e) => {
      e.preventDefault();
      const now = Date.now();
      if (now - wheelAt < 250 || Math.abs(e.deltaY) < 4) return;
      wheelAt = now;
      const r = this.box.getBoundingClientRect();
      this.zoomAt(this.z + (e.deltaY < 0 ? 1 : -1), e.clientX - r.left, e.clientY - r.top);
    }, { passive: false });
    this.box.addEventListener('dblclick', (e) => {
      if (e.target.closest('button')) return;
      const r = this.box.getBoundingClientRect();
      this.zoomAt(this.z + 1, e.clientX - r.left, e.clientY - r.top);
    });
  }

  tileURL(x, y, z) {
    const subs = 'abc';
    return TILES.replace('{s}', subs[(x + y) % 3]).replace('{z}', z).replace('{x}', x).replace('{y}', y).replace('{r}', '');
  }

  render() {
    const w = this.box.clientWidth, h = this.box.clientHeight;
    const n = 2 ** this.z;
    this.cy = Math.max(0, Math.min(TILE * n, this.cy));
    const left = this.cx - w / 2, top = this.cy - h / 2;
    const frag = document.createDocumentFragment();
    for (let ty = Math.floor(top / TILE); ty <= Math.floor((top + h) / TILE); ty++) {
      if (ty < 0 || ty >= n) continue;
      for (let tx = Math.floor(left / TILE); tx <= Math.floor((left + w) / TILE); tx++) {
        const img = el('img', { src: this.tileURL(((tx % n) + n) % n, ty, this.z), alt: '', draggable: 'false' });
        img.style.left = `${Math.round(tx * TILE - left)}px`;
        img.style.top = `${Math.round(ty * TILE - top)}px`;
        frag.append(img);
      }
    }
    this.tiles.replaceChildren(frag);
    // cluster markers on a 70px grid
    const cells = new Map();
    const world = TILE * n;
    for (const p of this.points) {
      let [x, y] = project(p.la, p.lo, this.z);
      x -= left; y -= top;
      x -= world * Math.round((x - w / 2) / world); // the copy of the world nearest to the middle
      if (x < -60 || y < -60 || x > w + 60 || y > h + 60) continue;
      const key = `${Math.floor(x / 70)},${Math.floor(y / 70)}`;
      let c = cells.get(key);
      if (!c) cells.set(key, (c = { x: 0, y: 0, items: [] }));
      c.x += x; c.y += y; c.items.push(p);
    }
    const marks = document.createDocumentFragment();
    for (const c of cells.values()) {
      const first = c.items[0];
      const b = el('button', { class: 'ph-mark', type: 'button', 'aria-label': `${c.items.length} ${c.items.length === 1 ? 'item' : 'items'}` },
        el('img', { src: thumb(first, 0, 128), alt: '', draggable: 'false' }), c.items.length > 1 ? el('span', {}, c.items.length) : null);
      b.style.left = `${c.x / c.items.length}px`;
      b.style.top = `${c.y / c.items.length}px`;
      b.addEventListener('click', () => this.pick(c));
      marks.append(b);
    }
    this.marks.replaceChildren(marks);
  }

  pick(c) {
    const lats = c.items.map((p) => p.la), lons = c.items.map((p) => p.lo);
    const spread = Math.max(Math.max(...lats) - Math.min(...lats), Math.max(...lons) - Math.min(...lons));
    if (c.items.length > 1 && spread > 0.0005 && this.z < 18) {
      this.zoomAt(this.z + 2, c.x / c.items.length, c.y / c.items.length);
      return;
    }
    this.onPick(c.items);
  }

  destroy() {
    this.ro.disconnect();
  }
}

async function showMap() {
  root.replaceChildren(el('p', { class: 'ph-loading' }, 'Loading places…'));
  const { items } = await api('library');
  const pts = items.filter((it) => it.la != null && it.lo != null);
  root.replaceChildren(el('div', { class: 'ph-bar' }, tabs('map'), el('span', { class: 'sp' }), el('span', { class: 'count' }, `${pts.length} with a location`)));
  if (!pts.length) {
    root.append(el('p', { class: 'ph-empty' }, 'None of your pictures has a location yet. Phones add one when location access is allowed for the camera.'));
    return;
  }
  const box = el('div', { class: 'ph-map' });
  root.append(box);
  const map = new TileMap(box, pts, (list) => {
    list.sort((a, b) => b.t - a.t);
    openViewer(viewerItems(list, 0), 0);
  });
  map.render();
  cleanup = () => map.destroy();
}

// --- router ---

let addTarget = null;

async function route() {
  // The viewer closes itself on "cancel" (Escape); leaving the view closes it too.
  document.querySelector('dialog.vw')?.dispatchEvent(new Event('cancel'));
  cleanup?.();
  cleanup = null;
  const h = location.hash.replace(/^#\/?/, '');
  const target = addTarget;
  addTarget = null;
  try {
    if (h === 'albums') await showAlbums();
    else if (h.startsWith('album/')) await showAlbum(Number(h.slice(6)));
    else if (h === 'map' && TILES) await showMap();
    else await showLibrary(target);
  } catch (e) {
    root.replaceChildren(el('p', { class: 'ph-empty' }, e.message || String(e)));
  }
  window.scrollTo(0, 0);
}

window.addEventListener('hashchange', route);
route();
