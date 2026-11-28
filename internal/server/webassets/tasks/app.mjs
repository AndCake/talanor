// Kanban board UI. Data handling and sync live in store.mjs, board rules in
// board.mjs; this file renders and handles input.

import { Store } from './store.mjs';
import { render as renderMarkdown } from './md.mjs';
import { layout, moveCard, moveColumn, setDoneColumn, appendSort, statusFor, isClosed, dueState, newUID } from './board.mjs';

const store = new Store();
const $ = (id) => document.getElementById(id);
const boardEl = $('board');
const narrow = matchMedia('(max-width: 700px)');

let current = null; // board id
let lay = null; // layout of the current board
let drag = null;
let dirty = false; // render skipped during a drag
let composer = null; // {col, text} of the open "add card" box
let editing = null; // uri of the card in the editor
let suppressClick = false;
let installEvent = null;

// --- helpers ---

function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'dataset') Object.assign(el.dataset, v);
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat()) if (kid != null && kid !== false) el.append(kid instanceof Node ? kid : String(kid));
  return el;
}

function icon(d, size) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  if (size) svg.style.width = svg.style.height = `${size}px`;
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  p.setAttribute('d', d);
  svg.append(p);
  return svg;
}
const ICON = {
  clip: 'M20 11.5l-8.2 8.2a5 5 0 0 1-7.1-7.1l8.6-8.6a3.4 3.4 0 0 1 4.8 4.8l-8.6 8.6a1.7 1.7 0 0 1-2.4-2.4l7.9-7.9',
  file: 'M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1zM14 3v5h5',
  link: 'M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1',
  more: 'M5 12h.01M12 12h.01M19 12h.01',
  comment: 'M21 12a8 8 0 0 1-11.6 7.1L4 20l1.1-4.4A8 8 0 1 1 21 12z',
  close: 'M6 6l12 12M18 6L6 18',
  check: 'M5 12l5 5L20 7',
  text: 'M4 7h16M4 12h16M4 17h10',
  list: 'M9 6h11M9 12h11M9 18h11M4 6h.01M4 12h.01M4 18h.01',
  clock: 'M12 7v5l3 2M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z',
  chevron: 'M6 9l6 6 6-6',
  flag: 'M5 21V4M5 4h12l-2.5 4.5L17 13H5',
  trash: 'M4 7h16M10 11v6M14 11v6M6 7l1 13h10l1-13M9 7V4h6v3',
};

function toast(msg, ms = 3500) {
  const t = $('toast');
  t.textContent = msg;
  t.hidden = false;
  clearTimeout(toast.timer);
  toast.timer = setTimeout(() => (t.hidden = true), ms);
}

function saved(key, value) {
  try {
    if (value === undefined) return localStorage.getItem(key);
    localStorage.setItem(key, value);
  } catch (e) {
    return null;
  }
  return null;
}

const loginURL = () => `${new URL('../../login', document.baseURI).pathname}?redirect_url=${encodeURIComponent(location.pathname)}`;

function textColor(hex) {
  const m = /^#?([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})/i.exec(hex || '');
  if (!m) return '#fff';
  const [r, g, b] = m.slice(1).map((x) => parseInt(x, 16) / 255);
  return 0.2126 * r + 0.7152 * g + 0.0722 * b > 0.6 ? '#1B2A4A' : '#fff';
}

function fmtDue(due) {
  const d = new Date(due.length > 10 ? due : `${due}T00:00`);
  if (Number.isNaN(d.getTime())) return due;
  const now = new Date();
  const sameDay = (a, b) => a.toDateString() === b.toDateString();
  const tomorrow = new Date(now);
  tomorrow.setDate(now.getDate() + 1);
  let s = sameDay(d, now) ? 'Today' : sameDay(d, tomorrow) ? 'Tomorrow'
    : d.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: d.getFullYear() === now.getFullYear() ? undefined : 'numeric' });
  if (due.length > 10) s += ` ${d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })}`;
  return s;
}

const board = () => store.board(current);
const readOnly = () => !!board()?.readOnly;
const findItem = (uri) => store.items(current).find((i) => i.uri === uri);

async function change(type, item, fields, extra = {}) {
  await store.change(current, { type, uri: item.uri, uid: item.uid, kind: item.kind, fields, ...extra });
}

async function applyChanges(list) {
  for (const { item, fields } of list) await change('update', item, fields);
}

// --- rendering ---

function render() {
  if (drag && drag.active) {
    dirty = true;
    return;
  }
  dirty = false;
  if (!store.board(current)) current = store.boards[0]?.id || null;
  const b = board();
  const root = document.documentElement;
  // A list still in the old default blue never had a colour chosen: it
  // takes the theme's accent like a new one.
  const color = b?.color && b.color.toLowerCase() !== '#0082c9' ? b.color : '#f5a623';
  root.style.setProperty('--c', color);
  root.style.setProperty('--on-c', textColor(color));
  $('board-title').textContent = b ? b.name + (b.readOnly ? ' (read only)' : '') : 'Tasks';
  document.title = b ? `${b.name} – Tasks` : 'Tasks';

  // Keep scroll positions and the open composer across re-renders.
  const scrollX = boardEl.scrollLeft;
  const scrollY = new Map([...boardEl.querySelectorAll('.col')].map((c) => [c.dataset.uid, c.querySelector('.cards')?.scrollTop || 0]));
  const focused = document.activeElement?.closest?.('.new-card') ? true : false;

  boardEl.replaceChildren();
  $('tabs').replaceChildren();
  if (!b) {
    lay = null;
    renderEmpty();
    renderMenu();
    return;
  }
  lay = layout(store.items(current));
  if (!lay.columns.length) {
    boardEl.append(h('div', { class: 'empty' },
      h('h2', null, 'No columns yet'),
      h('p', null, lay.loose.length
        ? `This task list has ${lay.loose.length} task${lay.loose.length === 1 ? '' : 's'}. Add columns to use it as a board; open tasks go into the first column, completed ones into Done.`
        : 'Add columns to start using this list as a board.'),
      !b.readOnly && h('button', { class: 'btn', onclick: setupColumns }, 'Add To do, In progress and Done')));
    renderMenu();
    return;
  }
  for (const col of lay.columns) boardEl.append(renderColumn(col));
  if (!b.readOnly) boardEl.append(h('button', { class: 'add-col', onclick: addColumn }, '+ Add column'));
  renderTabs();

  boardEl.scrollLeft = scrollX;
  for (const c of boardEl.querySelectorAll('.col')) {
    const list = c.querySelector('.cards');
    if (list) list.scrollTop = scrollY.get(c.dataset.uid) || 0;
  }
  if (composer && focused) boardEl.querySelector('.new-card textarea')?.focus();
  renderMenu();
  if (editing) {
    renderDetails();
    renderChecklist();
    renderAttachments();
  }
}

function renderEmpty() {
  const s = store.status;
  if (s === 'login') {
    boardEl.append(h('div', { class: 'empty' }, h('h2', null, 'Please log in'),
      h('p', null, 'Log in to load your boards. They stay available offline afterwards.'),
      h('a', { class: 'btn', href: loginURL() }, 'Log in')));
  } else if (!store.user && (s === 'syncing' || s === 'idle')) {
    boardEl.append(h('div', { class: 'empty' }, h('p', null, 'Loading…')));
  } else if (!store.user && s === 'offline') {
    boardEl.append(h('div', { class: 'empty' }, h('h2', null, 'Offline'), h('p', null, 'Your boards load once you are online.')));
  } else {
    boardEl.append(h('div', { class: 'empty' }, h('h2', null, 'No boards yet'),
      h('p', null, 'Boards are task lists: their cards show up in the task app on your phone, too.'),
      h('button', { class: 'btn', onclick: newBoard }, 'Create a board')));
  }
}

function renderColumn(col) {
  const ro = readOnly();
  const sec = h('section', { class: 'col', dataset: { uid: col.uid }, 'aria-label': col.title },
    h('div', { class: 'col-head' },
      h('h2', null, col.title, h('span', { class: 'count' }, col.cards.length),
        col.done && h('span', { class: 'done-mark', title: 'Done column: completed tasks are shown here' }, '✓')),
      !ro && h('button', { class: 'icon-btn', 'aria-label': `Column ${col.title} options`, onclick: (e) => columnMenu(e, col) }, icon(ICON.more))),
    h('div', { class: 'cards' }, col.cards.map(renderCard)));
  if (!ro) {
    if (composer && composer.col === col.uid) sec.append(renderComposer(col));
    else sec.append(h('button', { class: 'add-card', onclick: () => openComposer(col.uid) }, '+ Add card'));
  }
  return sec;
}

function renderCard(card) {
  const checks = lay.checklists.get(card.uid) || [];
  const closed = isClosed(card);
  const ds = closed ? '' : dueState(card.due);
  const cls = ['card', card.priority ? `p${card.priority <= 4 ? 1 : card.priority === 5 ? 5 : 9}` : '', closed ? 'closed' : '', card.status === 'CANCELLED' ? 'cancelled' : ''];
  const atts = card.attachments || [];
  const cover = atts.find((a) => a.id && isImage(a));
  const ncom = board()?.comments?.[card.uid] || 0;
  return h('article', { class: cls.join(' '), tabindex: 0, dataset: { uri: card.uri }, 'aria-label': card.title },
    cover && h('img', { class: 'cover', alt: '', loading: 'lazy', src: attURL(cover, '?preview=600'), onerror: (e) => e.target.remove() }),
    h('div', { class: 't' }, card.title),
    h('div', { class: 'meta' },
      card.due && h('span', { class: `due ${ds}` }, icon(ICON.clock, 13), ' ', fmtDue(card.due)),
      checks.length > 0 && h('span', null, icon(ICON.check, 13), ` ${checks.filter(isClosed).length}/${checks.length}`),
      card.description && h('span', { title: 'Has a description' }, icon(ICON.text, 13)),
      atts.length > 0 && h('span', { title: `${atts.length} attachment${atts.length === 1 ? '' : 's'}` }, icon(ICON.clip, 13), ` ${atts.length}`),
      ncom > 0 && h('span', { title: `${ncom} comment${ncom === 1 ? '' : 's'}` }, icon(ICON.comment, 13), ` ${ncom}`),
      (card.tags || []).map((t) => tagChip(t)),
      card.status === 'CANCELLED' && h('span', { class: 'chip' }, 'cancelled')),
    card.pending && h('span', { class: 'pending', title: 'Not synced yet' }));
}

function renderTabs() {
  const tabs = $('tabs');
  lay.columns.forEach((col, i) => {
    tabs.append(h('button', {
      dataset: { i },
      onclick: () => boardEl.querySelectorAll('.col')[i]?.scrollIntoView({ behavior: 'smooth', inline: 'start', block: 'nearest' }),
    }, col.title, h('span', { class: 'n' }, col.cards.length)));
  });
  updateTabs();
}

function updateTabs() {
  const cols = boardEl.querySelectorAll('.col');
  if (!cols.length) return;
  const w = cols[0].getBoundingClientRect().width + 10;
  const i = Math.round(boardEl.scrollLeft / w);
  $('tabs').querySelectorAll('button').forEach((b, j) => b.classList.toggle('on', j === i));
}

function renderMenu() {
  const list = $('board-list');
  list.replaceChildren(...store.boards.map((b) => h('li', null,
    h('button', { class: b.id === current ? 'on' : '', onclick: () => selectBoard(b.id) },
      h('span', { class: 'swatch', dataset: { color: b.color } }),
      h('span', null, b.name, b.owner && h('div', { class: 'sub' }, `shared by ${b.owner}${b.readOnly ? ' · read only' : ''}`))))));
  list.querySelectorAll('.swatch').forEach((s) => s.style.setProperty('background', s.dataset.color));
  const b = board();
  $('board-actions').hidden = !b;
  if (b) {
    $('share-board').hidden = !!b.owner;
    $('share-board').href = `../calendar/#cal-${encodeURIComponent(b.id)}`;
    $('board-color').value = b.color;
    $('delete-board').textContent = b.owner ? 'Remove from my boards' : 'Delete board';
  }
  $('account').textContent = store.user ? `Logged in as ${store.user.displayName || store.user.user}` : '';
  renderNav();
  $('install-btn').hidden = !installEvent;
  const ios = /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
  $('install-ios').hidden = !(ios && !navigator.standalone);
}

function renderNav() {
  const navName = store.user ? store.user.displayName || store.user.user : '';
  $('nav-user').textContent = navName;
  $('nav-av').textContent = navName ? navName.trim().charAt(0).toUpperCase() : '';
  $('logout-csrf').value = store.csrf || '';
}

function renderSync() {
  renderNav();
  const n = store.pending();
  const el = $('sync-btn');
  const s = store.status;
  el.className = `sync ${s}`;
  const text = {
    idle: n ? `${n} to sync` : 'Synced',
    syncing: 'Syncing…',
    offline: n ? `Offline · ${n} waiting` : 'Offline',
    login: 'Log in',
    error: 'Sync problem',
  }[s] || '';
  $('sync-text').textContent = text;
  el.title = store.lastError || (s === 'offline' ? 'Changes are kept on this device and sent when you are back online.' : '');
}

// --- composer (quick add) ---

function renderComposer(col) {
  const ta = h('textarea', { rows: 2, placeholder: 'Card title', enterkeyhint: 'done', 'aria-label': 'New card title' });
  ta.value = composer.text;
  ta.addEventListener('input', () => (composer.text = ta.value));
  ta.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      submitComposer(col.uid);
    } else if (e.key === 'Escape') {
      composer = null;
      render();
    }
  });
  return h('div', { class: 'new-card' }, ta,
    h('div', { class: 'row' },
      h('button', { class: 'btn', onclick: () => submitComposer(col.uid) }, 'Add'),
      h('button', { class: 'btn light', onclick: () => { composer = null; render(); } }, 'Cancel')));
}

function openComposer(colUID) {
  composer = { col: colUID, text: '' };
  render();
  const ta = boardEl.querySelector('.new-card textarea');
  ta?.focus();
  ta?.scrollIntoView({ block: 'nearest' });
}

async function submitComposer(colUID) {
  const titles = composer.text.split('\n').map((s) => s.trim()).filter(Boolean);
  composer.text = '';
  const col = lay.columns.find((c) => c.uid === colUID);
  if (!col) return;
  let sort = appendSort(col.cards);
  for (const title of titles) {
    const uid = newUID();
    const fields = { title, parent: col.uid, sort };
    if (col.done) fields.status = 'COMPLETED';
    await store.change(current, { type: 'create', uri: `${uid}.ics`, uid, kind: 'card', fields });
    sort += 1024;
  }
  const list = boardEl.querySelector(`.col[data-uid="${CSS.escape(colUID)}"] .cards`);
  if (list) list.scrollTop = list.scrollHeight;
}

// --- columns ---

async function setupColumns() {
  const cols = [['To do', false], ['In progress', false], ['Done', true]];
  for (let i = 0; i < cols.length; i++) {
    const uid = newUID();
    const fields = { title: cols[i][0], sort: (i + 1) * 1024 };
    if (cols[i][1]) fields.done = true;
    await store.change(current, { type: 'create', uri: `${uid}.ics`, uid, kind: 'column', fields });
  }
}

async function addColumn() {
  const title = prompt('Name of the new column');
  if (!title || !title.trim()) return;
  const uid = newUID();
  await store.change(current, { type: 'create', uri: `${uid}.ics`, uid, kind: 'column', fields: { title: title.trim(), sort: appendSort(lay.columns) } });
  requestAnimationFrame(() => boardEl.scrollTo({ left: boardEl.scrollWidth, behavior: 'smooth' }));
}

// popover shows content next to anchor (inside the open dialog, if any,
// so it isn't covered by it).
function popover(anchor, content, { align = 'right' } = {}) {
  closePopup();
  const pop = h('div', { class: 'popup' }, content);
  (anchor.closest('dialog') || document.body).append(pop);
  const r = anchor.getBoundingClientRect();
  const w = pop.offsetWidth;
  const ph = pop.offsetHeight;
  const left = align === 'left' ? r.left : r.right - w;
  pop.style.left = `${Math.max(8, Math.min(left, innerWidth - w - 8))}px`;
  const below = r.bottom + 4;
  pop.style.top = `${Math.max(8, below + ph > innerHeight - 8 && r.top - ph - 4 > 8 ? r.top - ph - 4 : Math.min(below, innerHeight - ph - 8))}px`;
  pop.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      closePopup();
      anchor.focus();
    } else if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && pop.getAttribute('role') === 'menu') {
      e.preventDefault();
      const items = [...pop.querySelectorAll('button')];
      const i = items.indexOf(document.activeElement);
      items[(i + (e.key === 'ArrowDown' ? 1 : items.length - 1)) % items.length]?.focus();
    }
  });
  setTimeout(() => document.addEventListener('pointerdown', closePopupOutside, true));
  return pop;
}

function popup(anchor, items, opts) {
  const pop = popover(anchor, items.filter(Boolean).map(([label, fn, cls]) =>
    h('button', { type: 'button', class: `menu-item ${cls || ''}`, role: 'menuitem', onclick: () => { closePopup(); fn(); } }, label)), opts);
  pop.setAttribute('role', 'menu');
  (pop.querySelector('.menu-item.on') || pop.querySelector('button'))?.focus();
  return pop;
}

function closePopupOutside(e) {
  if (!e.target.closest('.popup')) closePopup();
}

function closePopup() {
  document.querySelector('.popup')?.remove();
  document.removeEventListener('pointerdown', closePopupOutside, true);
}

function columnMenu(e, col) {
  const i = lay.columns.findIndex((c) => c.uid === col.uid);
  popup(e.currentTarget, [
    ['Rename', async () => {
      const title = prompt('Column name', col.title);
      if (title && title.trim() && title.trim() !== col.title) await change('update', col, { title: title.trim() });
    }],
    col.done
      ? ['Stop using as done column', () => applyChanges(setDoneColumn(lay, null))]
      : ['Use as done column', async () => {
        const open = col.cards.filter((c) => !isClosed(c)).length;
        if (open && !confirm(`Completed tasks will be shown in “${col.title}”. Its ${open} open card(s) will be marked as completed.`)) return;
        await applyChanges(setDoneColumn(lay, col.uid));
      }],
    i > 0 && ['Move left', () => applyChanges(moveColumn(lay, col.uid, i - 1))],
    i < lay.columns.length - 1 && ['Move right', () => applyChanges(moveColumn(lay, col.uid, i + 1))],
    ['Delete column', async () => {
      if (col.cards.length) {
        toast('Move or delete the cards of this column first.');
        return;
      }
      if (confirm(`Delete the column “${col.title}”?`)) await change('delete', col, {});
    }, 'danger'],
  ]);
}

// --- boards ---

function selectBoard(id) {
  current = id;
  composer = null;
  saved('tasks.board', id);
  $('menu').close();
  boardEl.scrollLeft = 0;
  render();
}

async function online(fn) {
  try {
    await fn();
  } catch (e) {
    toast(e.status === 0 ? 'This needs a connection to the server.' : e.message);
  }
}

function newBoard() {
  const name = prompt('Name of the new board');
  if (!name || !name.trim()) return;
  online(async () => {
    const b = await store.createBoard(name.trim());
    selectBoard(b.id);
  });
}

// --- card details: every field edits in place and is saved as soon as it changes ---

const PRIO = [[1, 'High', 'p1'], [5, 'Medium', 'p5'], [9, 'Low', 'p9'], [0, 'None', '']];
const prioOf = (card) => (card.priority ? (card.priority <= 4 ? 1 : card.priority === 5 ? 5 : 9) : 0);
const colOf = (card) => lay?.columns.find((c) => c.cards.some((x) => x.uri === card.uri));
const ymd = (d) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
let descEdit = null; // {uri, value} while the description editor is open
let tagEdit = null; // {uri, value} while the tag input is open
let rerendering = false;

function tagHue(t) {
  let x = 7;
  for (const ch of t.toLowerCase()) x = (x * 31 + ch.codePointAt(0)) >>> 0;
  return x % 360;
}

function tagChip(t, ...kids) {
  const el = h('span', { class: 'chip tag' }, h('span', null, t), ...kids);
  el.style.setProperty('--h', String(tagHue(t)));
  return el;
}

function fmtDueLong(due) {
  const d = new Date(due.length > 10 ? due : `${due}T00:00`);
  if (Number.isNaN(d.getTime())) return due;
  const now = new Date();
  const tomorrow = new Date(now);
  tomorrow.setDate(now.getDate() + 1);
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  const same = (a, b) => a.toDateString() === b.toDateString();
  let s = same(d, now) ? 'Today' : same(d, tomorrow) ? 'Tomorrow' : same(d, yesterday) ? 'Yesterday'
    : d.toLocaleDateString(undefined, { weekday: 'short', day: 'numeric', month: 'short', year: d.getFullYear() === now.getFullYear() ? undefined : 'numeric' });
  if (due.length > 10) s += `, ${d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })}`;
  return s;
}

function flashSaved() {
  const el = $('ed-saved');
  el.textContent = navigator.onLine ? 'Saved' : 'Saved on this device';
  el.classList.add('on');
  clearTimeout(flashSaved.timer);
  flashSaved.timer = setTimeout(() => el.classList.remove('on'), 1600);
}

async function saveFields(card, fields) {
  if (readOnly() || !Object.keys(fields).length) return;
  await change('update', card, fields);
  flashSaved();
}

// moveTo moves the card to the end of another column (completing or
// reopening it when the done column is involved).
async function moveTo(card, target) {
  const from = colOf(card);
  const to = lay.columns.find((c) => c.uid === target);
  if (!from || !to || from === to || readOnly()) return;
  const fields = {};
  for (const m of moveCard(lay, card, target, to.cards.length)) {
    if (m.item.uri === card.uri) Object.assign(fields, m.fields);
    else await change('update', m.item, m.fields);
  }
  await saveFields(card, fields);
}

function toggleDone() {
  const card = findItem(editing);
  if (!card) return;
  const target = isClosed(card) ? lay.columns.find((c) => !c.done) : lay.columns.find((c) => c.done);
  if (target) moveTo(card, target.uid);
}

function openEditor(uri) {
  const card = findItem(uri);
  if (!card) return;
  editing = uri;
  descEdit = null;
  tagEdit = null;
  $('ed-title').value = card.title;
  $('ed-check-new').value = '';
  $('ed-saved').classList.remove('on');
  showCheckAdd(false);
  renderDetails();
  renderChecklist();
  renderAttachments();
  loadComments(card);
  $('editor').showModal();
  $('editor').scrollTop = 0;
  autoGrow($('ed-title'));
  // Focus the sheet itself, not its first button, so Tab starts at the top.
  if (!readOnly() && !card.title) $('ed-title').focus();
  else $('editor').focus();
}

function autoGrow(ta) {
  ta.style.height = 'auto';
  ta.style.height = `${ta.scrollHeight}px`;
}

function renderDetails() {
  if (!editing) return;
  const card = findItem(editing);
  if (!card || !lay) {
    editing = null;
    if ($('editor').open) {
      $('editor').close('deleted');
      toast('This card was deleted.');
    }
    return;
  }
  const ro = readOnly();
  const b = board();
  $('ed-board').textContent = b.name + (ro ? ' · read only' : '');
  $('ed-swatch').style.setProperty('background', b.color || '#f5a623');

  const title = $('ed-title');
  title.readOnly = ro;
  if (document.activeElement !== title && title.value !== card.title) {
    title.value = card.title;
    autoGrow(title);
  }
  const closed = isClosed(card);
  const doneCol = lay.columns.find((c) => c.done);
  const done = $('ed-done');
  done.hidden = !doneCol;
  done.disabled = ro;
  done.classList.toggle('on', closed);
  done.setAttribute('aria-pressed', String(closed));
  done.setAttribute('aria-label', closed ? 'Completed' : 'Mark as done');
  done.title = closed ? (ro ? 'Completed' : 'Completed – click to reopen') : doneCol ? `Mark as done (moves the card to ${doneCol.title})` : '';
  $('editor').classList.toggle('closed', closed);
  $('editor').classList.toggle('ro', ro);

  renderProps(card, ro);
  renderDesc(card, ro);

  const info = [];
  if (card.created) info.push(`Created ${new Date(card.created * 1000).toLocaleString()}`);
  if (card.completed) info.push(`completed ${new Date(card.completed * 1000).toLocaleString()}`);
  if (card.pending) info.push('not synced yet');
  $('ed-info').textContent = info.join(' · ');
}

// valueButton is a field value that turns into an editor when clicked.
function valueButton(ro, label, kids, onclick, cls = '') {
  if (ro) return h('span', { class: `val ro ${cls}` }, kids);
  const caret = icon(ICON.chevron, 14);
  caret.classList.add('caret');
  return h('button', { type: 'button', class: `val ${cls}`, 'aria-label': label, 'aria-haspopup': 'true', onclick }, kids, caret);
}

function renderProps(card, ro) {
  const col = colOf(card);
  const prio = PRIO.find((p) => p[0] === prioOf(card));
  const ds = isClosed(card) ? '' : dueState(card.due);
  const row = (label, value) => [h('dt', null, label), h('dd', null, value)];

  const status = valueButton(ro, `Column: ${col?.title || 'none'}. Change`,
    h('span', { class: `status${col?.done ? ' done' : ''}` }, col?.done && icon(ICON.check, 13), col?.title || '—'),
    (e) => statusMenu(e.currentTarget, card));
  const priority = valueButton(ro, `Priority: ${prio[1]}. Change`,
    prio[0] ? [h('span', { class: `flag ${prio[2]}` }, icon(ICON.flag, 16)), prio[1]] : h('span', { class: 'muted' }, ro ? 'None' : 'Set priority'),
    (e) => priorityMenu(e.currentTarget, card));
  const due = valueButton(ro, card.due ? `Due ${fmtDueLong(card.due)}. Change` : 'Add a due date',
    card.due
      ? [h('span', { class: `due ${ds}` }, icon(ICON.clock, 16), fmtDueLong(card.due)),
        ds && h('span', { class: `badge ${ds}` }, ds === 'overdue' ? 'Overdue' : 'Due today')]
      : h('span', { class: 'muted' }, ro ? 'None' : 'Add a due date'),
    (e) => dueEditor(e.currentTarget, card), 'due-val');

  rerendering = true;
  $('ed-props').replaceChildren(
    ...row('Column', status),
    ...row('Priority', priority),
    ...row('Due', due),
    ...row('Tags', tagsField(card, ro)));
  rerendering = false;
  $('ed-props').querySelector('.tag-input')?.focus();
}

function tagsField(card, ro) {
  const tags = card.tags || [];
  const wrap = h('div', { class: 'tags' });
  for (const t of tags) {
    wrap.append(tagChip(t, !ro && h('button', {
      type: 'button', class: 'x', 'aria-label': `Remove tag ${t}`, title: 'Remove',
      onclick: () => saveFields(card, { tags: tags.filter((x) => x !== t) }),
    }, icon(ICON.close, 12))));
  }
  if (ro) {
    if (!tags.length) wrap.append(h('span', { class: 'muted val ro' }, 'None'));
    return wrap;
  }
  if (tagEdit?.uri !== card.uri) {
    wrap.append(h('button', {
      type: 'button', class: `val add-tag${tags.length ? ' compact' : ''}`, 'aria-label': 'Add a tag', title: 'Add a tag',
      onclick: () => {
        tagEdit = { uri: card.uri, value: '' };
        renderProps(card, ro);
      },
    }, tags.length ? '+' : h('span', { class: 'muted' }, '+ Add tags')));
    return wrap;
  }
  const known = lay.tags.filter((t) => !tags.includes(t));
  const input = h('input', { type: 'text', class: 'tag-input', list: 'ed-tag-list', placeholder: 'New tag', 'aria-label': 'New tag', autocomplete: 'off', enterkeyhint: 'done', maxlength: 60 });
  input.value = tagEdit.value;
  const add = () => {
    const t = input.value.replace(/,/g, ' ').replace(/\s+/g, ' ').trim();
    tagEdit.value = input.value = '';
    if (!t) return false;
    const cur = findItem(card.uri)?.tags || [];
    if (!cur.some((x) => x.toLowerCase() === t.toLowerCase())) saveFields(card, { tags: [...cur, t] });
    return true;
  };
  const close = () => {
    tagEdit = null;
    renderProps(findItem(card.uri) || card, readOnly());
  };
  input.addEventListener('input', () => {
    tagEdit.value = input.value;
    // Picking a suggestion from the list adds it right away.
    if (known.includes(input.value)) add();
  });
  input.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ',') {
      e.preventDefault();
      if (!add() && e.key === 'Enter') close();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      close();
    } else if (e.key === 'Backspace' && !input.value && tags.length) {
      e.preventDefault();
      saveFields(card, { tags: tags.slice(0, -1) });
    }
  });
  input.addEventListener('blur', () => {
    if (rerendering || !tagEdit) return;
    add();
    close();
  });
  wrap.append(input, h('datalist', { id: 'ed-tag-list' }, known.map((t) => h('option', { value: t }))));
  return wrap;
}

function statusMenu(anchor, card) {
  const col = colOf(card);
  popup(anchor, lay.columns.map((c) => [
    [icon(c === col ? ICON.check : '', 16), h('span', { class: 'grow' }, c.title), c.done && h('span', { class: 'done-mark', title: 'Done column: moving the card here completes it' }, '✓')],
    () => moveTo(findItem(card.uri) || card, c.uid), c === col ? 'on' : '']), { align: 'left' });
}

function priorityMenu(anchor, card) {
  const cur = prioOf(card);
  popup(anchor, PRIO.map(([value, label, cls]) => [
    [h('span', { class: `flag ${cls}` }, icon(value ? ICON.flag : '', 16)), h('span', { class: 'grow' }, label), value === cur && icon(ICON.check, 16)],
    () => value !== cur && saveFields(findItem(card.uri) || card, { priority: value }), value === cur ? 'on' : '']), { align: 'left' });
}

function dueEditor(anchor, card) {
  const date = h('input', { type: 'date', 'aria-label': 'Due date' });
  const time = h('input', { type: 'time', 'aria-label': 'Time (optional)' });
  date.value = card.due ? card.due.slice(0, 10) : '';
  time.value = card.due && card.due.length > 10 ? card.due.slice(11, 16) : '';
  const set = (due) => {
    closePopup();
    anchor.focus();
    const cur = findItem(card.uri) || card;
    if (due !== (cur.due || '')) saveFields(cur, { due });
  };
  const save = () => set(date.value ? (time.value ? `${date.value}T${time.value}` : date.value) : '');
  const inDays = (n) => {
    const d = new Date();
    d.setDate(d.getDate() + n);
    return ymd(d);
  };
  const monday = ((8 - new Date().getDay()) % 7) || 7;
  const quick = [['Today', 0], ['Tomorrow', 1], ['Next week', monday]].map(([label, n]) => h('button', {
    type: 'button', class: 'pick',
    onclick: () => set(time.value ? `${inDays(n)}T${time.value}` : inDays(n)),
  }, label));
  for (const el of [date, time]) {
    el.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        save();
      }
    });
  }
  const pop = popover(anchor, h('div', { class: 'due-pop' },
    h('div', { class: 'quick' }, quick),
    h('div', { class: 'fields' }, h('label', null, 'Date', date), h('label', null, 'Time', time)),
    h('div', { class: 'row' },
      card.due && h('button', { type: 'button', class: 'btn danger', onclick: () => set('') }, 'Remove'),
      h('span', { class: 'grow' }),
      h('button', { type: 'button', class: 'btn light', onclick: () => { closePopup(); anchor.focus(); } }, 'Cancel'),
      h('button', { type: 'button', class: 'btn', onclick: save }, 'Save'))), { align: 'left' });
  pop.setAttribute('role', 'dialog');
  pop.setAttribute('aria-label', 'Due date');
  (card.due ? date : quick[0]).focus();
}

function moreMenu(anchor) {
  const card = findItem(editing);
  if (!card) return;
  popup(anchor, [
    [[icon(ICON.link, 16), 'Copy link'], () => copyLink(card)],
    !readOnly() && [[icon(ICON.trash, 16), 'Delete card'], deleteCard, 'danger'],
  ]);
}

async function copyLink(card) {
  const url = new URL(`${location.pathname}?card=${encodeURIComponent(card.uid)}`, location.origin).href;
  try {
    await navigator.clipboard.writeText(url);
    toast('Link copied');
  } catch (e) {
    prompt('Link to this card', url);
  }
}

function renderDesc(card, ro) {
  const box = $('ed-desc');
  const text = (card.description || '').trim();
  $('ed-desc-sec').hidden = ro && !text;
  if (descEdit?.uri === card.uri && !ro) {
    if (box.querySelector('.com-box')) return; // keep the open editor as it is
    const ed = commentBox({
      value: descEdit.value,
      placeholder: 'Add a description…',
      saveLabel: 'Save',
      mentions: false,
      allowEmpty: true,
      hint: 'Markdown · Ctrl+Enter to save · Esc to cancel',
      onDraft: (v) => descEdit && (descEdit.value = v),
      onCancel: () => {
        descEdit = null;
        renderDesc(findItem(card.uri) || card, readOnly());
      },
      onSave: async (v) => {
        descEdit = null;
        const cur = findItem(card.uri) || card;
        if (v !== (cur.description || '').trim()) await saveFields(cur, { description: v });
        renderDesc(findItem(card.uri) || cur, readOnly());
        return true;
      },
    });
    ed.classList.add('desc-box');
    box.replaceChildren(ed);
    queueMicrotask(() => ed.focusInput());
    return;
  }
  const view = h('div', { class: `md desc-view${text ? '' : ' empty'}${ro ? ' ro' : ''}` });
  if (text) view.innerHTML = renderMarkdown(text, mdCtx());
  else view.textContent = 'Add a more detailed description…';
  if (!ro) {
    const edit = () => {
      descEdit = { uri: card.uri, value: findItem(card.uri)?.description || '' };
      renderDesc(card, false);
    };
    view.tabIndex = 0;
    view.title = 'Click to edit';
    view.setAttribute('aria-label', text ? 'Description, press Enter to edit' : 'Add a description');
    view.addEventListener('click', (e) => {
      if (e.target.closest('a') || String(getSelection()).length) return;
      edit();
    });
    view.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && e.target === view) {
        e.preventDefault();
        edit();
      }
    });
  }
  box.replaceChildren(view);
}

function commitTitle() {
  const card = findItem(editing);
  if (!card || readOnly()) return;
  const el = $('ed-title');
  const title = el.value.replace(/\s+/g, ' ').trim();
  if (!title) {
    el.value = card.title;
    autoGrow(el);
  } else if (title !== card.title) {
    el.value = title;
    saveFields(card, { title });
  }
}

// --- checklist ---

function renderChecklist() {
  const card = findItem(editing);
  if (!card || !lay) return;
  const items = lay.checklists.get(card.uid) || [];
  const ro = readOnly();
  const done = items.filter(isClosed).length;
  $('ed-check-sec').hidden = ro && !items.length;
  $('ed-check-count').textContent = items.length ? `${done}/${items.length}` : '';
  const prog = $('ed-check-progress');
  prog.hidden = !items.length;
  prog.classList.toggle('full', items.length > 0 && done === items.length);
  prog.firstElementChild.style.width = `${items.length ? Math.round((done / items.length) * 100) : 0}%`;
  $('ed-check-open').hidden = ro || !$('ed-check-row').hidden;
  if (ro) $('ed-check-row').hidden = true;
  // Don't take the item being renamed away from under the cursor.
  if (document.activeElement?.matches?.('#ed-checklist input[type=text]')) return;
  $('ed-checklist').replaceChildren(...items.map((it) => {
    const cb = h('input', { type: 'checkbox', checked: isClosed(it), disabled: ro, 'aria-label': it.title });
    cb.addEventListener('change', () => change('update', it, { status: cb.checked ? 'COMPLETED' : 'NEEDS-ACTION' }));
    const text = h(ro ? 'span' : 'button', { type: ro ? null : 'button', class: 'ci-text', title: ro ? null : 'Click to rename' }, it.title);
    const li = h('li', { class: isClosed(it) ? 'done' : '' }, cb, text,
      !ro && h('button', { type: 'button', class: 'icon-btn ci-del', 'aria-label': `Remove ${it.title}`, title: 'Remove', onclick: () => change('delete', it, {}) }, icon(ICON.close)));
    if (!ro) text.addEventListener('click', () => renameCheck(text, it));
    return li;
  }));
}

function renameCheck(el, it) {
  const input = h('input', { type: 'text', class: 'ci-input', 'aria-label': 'Checklist item', enterkeyhint: 'done' });
  input.value = it.title;
  el.replaceWith(input);
  input.focus();
  input.select();
  let finished = false;
  const finish = (save) => {
    if (finished) return;
    finished = true;
    const t = input.value.replace(/\s+/g, ' ').trim();
    input.blur();
    renderChecklist();
    if (save && t && t !== it.title) change('update', it, { title: t }).then(flashSaved);
  };
  input.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      finish(true);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      finish(false);
    }
  });
  input.addEventListener('blur', () => finish(true));
}

function showCheckAdd(on) {
  $('ed-check-row').hidden = !on;
  $('ed-check-open').hidden = on || readOnly();
  if (on) $('ed-check-new').focus();
  else $('ed-check-new').value = '';
}

async function addChecklistItem() {
  const input = $('ed-check-new');
  const title = input.value.trim();
  const card = findItem(editing);
  if (!title || !card) return;
  input.value = '';
  const uid = newUID();
  await store.change(current, { type: 'create', uri: `${uid}.ics`, uid, kind: 'card', fields: { title, parent: card.uid, sort: appendSort(lay.checklists.get(card.uid) || []) } });
  input.focus();
}

// saveEditor keeps what is still being typed when the card is closed.
async function saveEditor() {
  const card = findItem(editing);
  const desc = descEdit;
  editing = null;
  descEdit = null;
  tagEdit = null;
  closePopup();
  if (!card || readOnly()) return;
  const fields = {};
  const title = $('ed-title').value.replace(/\s+/g, ' ').trim();
  if (title && title !== card.title) fields.title = title;
  if (desc && desc.uri === card.uri && desc.value.trim() !== (card.description || '').trim()) fields.description = desc.value.trim();
  const tag = $('ed-props').querySelector('.tag-input')?.value.replace(/,/g, ' ').replace(/\s+/g, ' ').trim();
  if (tag && !(card.tags || []).includes(tag)) fields.tags = [...(card.tags || []), tag];
  if (Object.keys(fields).length) await change('update', card, fields);
}

async function deleteCard() {
  const card = findItem(editing);
  if (!card || !confirm(`Delete “${card.title}”?`)) return;
  editing = null;
  $('editor').close('deleted');
  for (const it of lay.checklists.get(card.uid) || []) await change('delete', it, {});
  await change('delete', card, {});
  toast('Card deleted');
}

// --- attachments ---

const uploads = new Map(); // card uri → [{id, name, size, progress, error}]
let uploadSeq = 0;

const isImage = (a) => /^image\/(?!svg)/.test(a.type || '') || /\.(jpe?g|png|gif|webp|heic|heif|avif|bmp)$/i.test(a.name);
const attURL = (a, q = '') => store.attachmentURL(current, a.id, q);

function fmtSize(n) {
  if (!n) return '';
  const u = ['B', 'KB', 'MB', 'GB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n < 10 && i ? n.toFixed(1) : Math.round(n)} ${u[i]}`;
}

const extOf = (name) => (/\.([a-z0-9]{1,5})$/i.exec(name)?.[1] || '').toUpperCase();

async function attachFiles(uri, files) {
  files = [...files].filter((f) => f.size >= 0);
  if (!files.length || readOnly()) return false;
  const card = findItem(uri);
  if (!card) return false;
  if (!navigator.onLine) {
    toast('Attaching files needs a connection to the server.');
    return false;
  }
  const list = uploads.get(uri) || [];
  uploads.set(uri, list);
  const jobs = files.map((f) => ({ id: ++uploadSeq, name: f.name || 'pasted image.png', size: f.size, progress: 0, file: f }));
  list.push(...jobs);
  renderAttachments();
  if (card.pending) await store.sync(); // the card must exist on the server
  for (const job of jobs) {
    try {
      await store.uploadAttachment(current, uri, job.file, (p) => {
        job.progress = p;
        const bar = document.querySelector(`[data-job="${job.id}"] .bar i`);
        if (bar) bar.style.width = `${Math.round(p * 100)}%`;
      });
      list.splice(list.indexOf(job), 1);
    } catch (e) {
      job.error = e.status === 0 ? 'No connection' : e.message || 'Upload failed';
    }
    renderAttachments();
  }
  if (!list.length) uploads.delete(uri);
  const failed = jobs.filter((j) => j.error);
  if (failed.length) toast(failed.length === 1 ? `${failed[0].name}: ${failed[0].error}` : 'Some files could not be attached.', 6000);
  return !failed.length;
}

function renderAttachments() {
  if (!editing) return;
  const card = findItem(editing);
  if (!card) return;
  const ro = readOnly();
  const atts = card.attachments || [];
  const jobs = uploads.get(editing) || [];
  $('ed-att').hidden = ro && !atts.length;
  $('ed-att-add-row').hidden = ro;
  $('ed-att-count').textContent = atts.length ? String(atts.length) : '';
  const viewable = atts.filter((a) => a.id);
  $('ed-attachments').replaceChildren(
    ...atts.map((a) => {
      const open = () => (a.id ? openAttachment(card, viewable.indexOf(a)) : window.open(a.url, '_blank', 'noopener'));
      const thumb = h('button', { type: 'button', class: 'att-thumb', 'aria-label': `Open ${a.name}`, onclick: open });
      if (a.id && isImage(a)) {
        thumb.append(h('img', { alt: '', loading: 'lazy', src: attURL(a, '?preview=240&crop=1'), onerror: (e) => e.target.replaceWith(icon(ICON.file)) }));
      } else {
        thumb.append(icon(a.id ? ICON.file : ICON.link), extOf(a.name));
      }
      return h('li', { class: 'att' }, thumb,
        h('div', { class: 'att-body' },
          h('button', { type: 'button', class: 'att-name', title: a.name, onclick: open }, a.name),
          h('div', { class: 'att-meta' },
            a.size ? h('span', null, fmtSize(a.size)) : !a.id && h('span', null, 'Link'),
            a.id && h('a', { href: attURL(a, '?download=1'), download: '' }, 'Download'),
            !ro && h('button', { type: 'button', class: 'danger', onclick: () => removeAttachment(card, a) }, 'Delete'))));
    }),
    ...jobs.map((j) => h('li', { class: `att uploading${j.error ? ' failed' : ''}`, dataset: { job: j.id } },
      h('div', { class: 'att-thumb' }, icon(ICON.file), extOf(j.name)),
      h('div', { class: 'att-body' },
        h('span', { class: 'att-name' }, j.name),
        j.error
          ? h('div', { class: 'att-meta' }, h('span', null, j.error), h('button', {
            type: 'button',
            onclick: () => {
              const list = uploads.get(editing) || [];
              list.splice(list.indexOf(j), 1);
              renderAttachments();
            },
          }, 'Dismiss'))
          : h('div', { class: 'bar' }, h('i'))))),
  );
  // Progress widths are set via CSSOM (style attributes are blocked by the CSP).
  for (const j of jobs) {
    const bar = document.querySelector(`[data-job="${j.id}"] .bar i`);
    if (bar) bar.style.width = `${Math.round(j.progress * 100)}%`;
  }
}

async function removeAttachment(card, a) {
  if (!confirm(`Delete the attachment “${a.name}”?${a.id ? ' The file is deleted, too.' : ''}`)) return false;
  try {
    await store.deleteAttachment(current, card.uri, a);
    return true;
  } catch (e) {
    toast(e.status === 0 ? 'This needs a connection to the server.' : e.message);
    return false;
  }
}

async function openAttachment(card, index) {
  let mod;
  try {
    mod = await import('../files/js/viewer.mjs');
  } catch (e) {
    toast('The preview needs a connection to the server.');
    return;
  }
  const ro = readOnly();
  const items = (card.attachments || []).filter((a) => a.id).map((a) => ({
    name: a.name,
    mime: a.type,
    size: a.size,
    src: attURL(a),
    download: attURL(a, '?download=1'),
    image: isImage(a) ? attURL(a, '?preview=2048') : '',
    actions: ro ? [] : [{ label: 'Delete', danger: true, run: () => removeAttachment(card, a) }],
  }));
  mod.openViewer(items, index);
}

// --- comments (newest first, Markdown, online only) ---

let comments = null; // {uri, uid, list, members} of the open card
const drafts = new Map(); // card uid → unsent comment text
const avatarURL = (user) => new URL(`../../avatar/${encodeURIComponent(user)}/64`, document.baseURI).pathname;
const mdCtx = () => ({
  users: new Map((comments?.members || []).map((m) => [m.user.toLowerCase(), m])),
  me: store.user?.user || '',
});

function fmtAgo(sec) {
  const d = new Date(sec * 1000);
  const diff = (Date.now() - d.getTime()) / 1000;
  const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' });
  if (diff < 45) return 'just now';
  if (diff < 3600) return rtf.format(-Math.round(diff / 60), 'minute');
  if (diff < 86400) return rtf.format(-Math.round(diff / 3600), 'hour');
  if (diff < 7 * 86400) return rtf.format(-Math.round(diff / 86400), 'day');
  const now = new Date();
  return d.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: d.getFullYear() === now.getFullYear() ? undefined : 'numeric' })
    + ` ${d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })}`;
}

// mdEdit applies a toolbar action to the textarea's selection.
function mdEdit(ta, action) {
  const { selectionStart: a, selectionEnd: b, value: v } = ta;
  const sel = v.slice(a, b);
  const wrap = (l, r, ph) => {
    const text = sel || ph;
    ta.setRangeText(l + text + r, a, b, 'end');
    if (!sel) ta.setSelectionRange(a + l.length, a + l.length + text.length);
  };
  const lines = (prefix) => {
    const start = v.lastIndexOf('\n', a - 1) + 1;
    const block = v.slice(start, b);
    const out = block.split('\n').map((l, i) => (typeof prefix === 'function' ? prefix(i) : prefix) + l).join('\n');
    ta.setRangeText(out, start, b, 'end');
  };
  switch (action) {
    case 'bold': wrap('**', '**', 'bold text'); break;
    case 'italic': wrap('*', '*', 'italic text'); break;
    case 'strike': wrap('~~', '~~', 'text'); break;
    case 'code':
      if (sel.includes('\n')) wrap('```\n', '\n```', '');
      else wrap('`', '`', 'code');
      break;
    case 'link': {
      const text = sel || 'link text';
      ta.setRangeText(`[${text}](https://)`, a, b, 'end');
      const u = a + text.length + 3;
      ta.setSelectionRange(u, u + 8);
      break;
    }
    case 'list': lines('- '); break;
    case 'olist': lines((i) => `${i + 1}. `); break;
    case 'quote': lines('> '); break;
    case 'heading': lines('## '); break;
  }
  ta.focus();
  ta.dispatchEvent(new Event('input'));
}

const MD_TOOLS = [
  ['bold', 'Bold (Ctrl+B)', () => h('b', null, 'B')],
  ['italic', 'Italic (Ctrl+I)', () => h('i', null, 'I')],
  ['strike', 'Strikethrough', () => h('s', null, 'S')],
  ['heading', 'Heading', () => h('b', null, 'H')],
  ['code', 'Code', () => '</>'],
  ['link', 'Link (Ctrl+K)', () => icon(ICON.link, 16)],
  ['list', 'Bulleted list', () => icon(ICON.list, 16)],
  ['olist', 'Numbered list', () => '1.'],
  ['quote', 'Quote', () => '“'],
];

// commentBox is the Markdown editor for a new or an existing comment.
function commentBox({ value = '', placeholder = 'Write a comment…', saveLabel = 'Save', compact = false, mentions = true, allowEmpty = false,
  hint = 'Markdown · @ to mention · Ctrl+Enter to save', onSave, onCancel, onDraft }) {
  const ta = h('textarea', { class: 'com-input', rows: compact ? 1 : 3, placeholder, 'aria-label': placeholder, maxlength: 10000 });
  ta.value = value;
  const preview = h('div', { class: 'md com-preview', hidden: true });
  const suggest = h('ul', { class: 'mention-list', role: 'listbox', hidden: true });
  const save = h('button', { type: 'button', class: 'btn' }, saveLabel);
  const previewBtn = h('button', { type: 'button', class: 'md-tab', 'aria-pressed': 'false' }, 'Preview');
  const tools = h('div', { class: 'md-tools', role: 'toolbar', 'aria-label': 'Formatting' },
    MD_TOOLS.map(([action, title, label]) => h('button', {
      type: 'button', title, 'aria-label': title,
      onmousedown: (e) => e.preventDefault(), // keep the selection
      onclick: () => {
        if (!preview.hidden) togglePreview();
        mdEdit(ta, action);
      },
    }, label())),
    h('span', { class: 'grow' }), previewBtn);
  const actions = h('div', { class: 'com-actions' }, save,
    onCancel && h('button', { type: 'button', class: 'btn light', onclick: () => onCancel() }, 'Cancel'),
    h('span', { class: 'muted small hint' }, hint));
  const box = h('div', { class: `com-box${compact && !value ? ' collapsed' : ''}` }, tools, ta, preview, suggest, actions);

  function togglePreview() {
    const on = preview.hidden;
    preview.hidden = !on;
    ta.hidden = on;
    previewBtn.setAttribute('aria-pressed', String(on));
    previewBtn.classList.toggle('on', on);
    if (on) preview.innerHTML = ta.value.trim() ? renderMarkdown(ta.value, mdCtx()) : '<p class="muted">Nothing to preview</p>';
    else ta.focus();
  }
  previewBtn.addEventListener('click', togglePreview);

  const update = () => {
    save.disabled = !allowEmpty && !ta.value.trim();
    autoGrow(ta);
  };
  async function submit() {
    const body = ta.value.trim();
    if ((!body && !allowEmpty) || save.disabled) return;
    save.disabled = true;
    const ok = await onSave(body);
    if (ok && !onCancel) {
      ta.value = '';
      if (!preview.hidden) togglePreview();
      if (compact) box.classList.add('collapsed');
      onDraft?.('');
    }
    update();
  }
  save.addEventListener('click', submit);

  // @mentions of board members
  let matches = [];
  let active = 0;
  const mentionAt = () => {
    const before = ta.value.slice(0, ta.selectionStart);
    const m = /(^|[^\w@])@([\w.-]{0,64})$/.exec(before);
    return m ? { query: m[2].toLowerCase(), start: before.length - m[2].length - 1 } : null;
  };
  const closeSuggest = () => {
    suggest.hidden = true;
    matches = [];
  };
  const pick = (m) => {
    const at = mentionAt();
    if (!at) return closeSuggest();
    ta.setRangeText(`@${m.user} `, at.start, ta.selectionStart, 'end');
    closeSuggest();
    ta.focus();
    update();
  };
  const showSuggest = () => {
    const at = mentions ? mentionAt() : null;
    const me = store.user?.user;
    matches = at ? (comments?.members || []).filter((m) => m.user !== me
      && (m.user.toLowerCase().startsWith(at.query) || m.name.toLowerCase().split(/\s+/).some((w) => w.startsWith(at.query)))).slice(0, 6) : [];
    active = Math.min(active, Math.max(matches.length - 1, 0));
    suggest.hidden = !matches.length;
    suggest.replaceChildren(...matches.map((m, i) => h('li', {
      role: 'option', class: i === active ? 'on' : '', 'aria-selected': String(i === active),
      onmousedown: (e) => {
        e.preventDefault();
        pick(m);
      },
    }, h('img', { class: 'avatar', alt: '', src: avatarURL(m.user) }), h('span', null, m.name), h('span', { class: 'muted' }, `@${m.user}`))));
  };

  ta.addEventListener('focus', () => box.classList.remove('collapsed'));
  ta.addEventListener('input', () => {
    update();
    onDraft?.(ta.value);
    showSuggest();
  });
  ta.addEventListener('blur', () => setTimeout(closeSuggest, 100));
  ta.addEventListener('keydown', (e) => {
    if (matches.length && !suggest.hidden) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        active = (active + (e.key === 'ArrowDown' ? 1 : matches.length - 1)) % matches.length;
        showSuggest();
        return;
      }
      if (e.key === 'Enter' || e.key === 'Tab') {
        e.preventDefault();
        pick(matches[active]);
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        closeSuggest();
        return;
      }
    }
    const mod = e.ctrlKey || e.metaKey;
    if (mod && e.key === 'Enter') {
      e.preventDefault();
      submit();
    } else if (mod && !e.shiftKey && !e.altKey && ['b', 'i', 'k'].includes(e.key.toLowerCase())) {
      e.preventDefault();
      mdEdit(ta, { b: 'bold', i: 'italic', k: 'link' }[e.key.toLowerCase()]);
    } else if (e.key === 'Escape' && (onCancel || ta.value)) {
      // Leave the comment instead of closing the card.
      e.preventDefault();
      e.stopPropagation();
      if (onCancel) onCancel();
      else ta.blur();
    }
  });
  box.focusInput = () => {
    ta.focus();
    ta.setSelectionRange(ta.value.length, ta.value.length);
    update();
  };
  queueMicrotask(update);
  return box;
}

function renderComments() {
  if (!editing || !comments || comments.uri !== editing) return;
  const list = comments.list || [];
  $('ed-com-count').textContent = list.length ? String(list.length) : '';
  const ctx = mdCtx();
  $('ed-comments').replaceChildren(...list.map((c) => {
    const li = h('li', { class: 'com', dataset: { id: c.id } },
      h('img', { class: 'avatar', alt: '', src: avatarURL(c.author) }));
    const body = h('div', { class: 'com-main' });
    const head = h('div', { class: 'com-head' },
      h('b', { title: `@${c.author}` }, c.authorName || c.author),
      h('time', { datetime: new Date(c.created * 1000).toISOString(), title: new Date(c.created * 1000).toLocaleString() }, fmtAgo(c.created)),
      c.edited > 0 && h('span', { class: 'muted', title: `Edited ${new Date(c.edited * 1000).toLocaleString()}` }, '(edited)'));
    if (c.editing) {
      const box = commentBox({
        value: c.draft ?? c.body,
        saveLabel: 'Save',
        onDraft: (v) => (c.draft = v),
        onCancel: () => {
          c.editing = false;
          delete c.draft;
          renderComments();
        },
        onSave: async (text) => {
          try {
            const res = await store.editComment(current, c.id, text);
            Object.assign(c, res, { editing: false });
            delete c.draft;
            renderComments();
            return true;
          } catch (e) {
            toast(e.status === 0 ? 'Saving the comment needs a connection to the server.' : e.message);
            return false;
          }
        },
      });
      body.append(head, box);
      li.append(body);
      queueMicrotask(() => box.focusInput());
      return li;
    }
    const text = h('div', { class: 'md com-text' });
    text.innerHTML = renderMarkdown(c.body, ctx);
    body.append(head, text, (c.mine || c.canDelete) && h('div', { class: 'com-meta' },
      c.mine && h('button', {
        type: 'button',
        onclick: () => {
          c.editing = true;
          renderComments();
        },
      }, 'Edit'),
      c.canDelete && h('button', { type: 'button', class: 'danger', onclick: () => removeComment(c) }, 'Delete')));
    li.append(body);
    return li;
  }));
}

async function removeComment(c) {
  if (!confirm(c.mine ? 'Delete your comment?' : `Delete the comment by ${c.authorName || c.author}?`)) return;
  try {
    await store.deleteComment(current, comments.uid, c.id);
    comments.list = comments.list.filter((x) => x.id !== c.id);
    renderComments();
  } catch (e) {
    toast(e.status === 0 ? 'Deleting the comment needs a connection to the server.' : e.message);
  }
}

function commentStatus(msg) {
  $('ed-com-status').textContent = msg || '';
  $('ed-com-status').hidden = !msg;
}

async function loadComments(card) {
  comments = { uri: card.uri, uid: card.uid, list: [], members: comments?.uid === card.uid ? comments.members : [] };
  const state = comments;
  const uid = card.uid;
  $('ed-com-count').textContent = '';
  $('ed-comments').replaceChildren();
  $('ed-com-new').replaceChildren(h('div', { class: 'com-new' },
    h('img', { class: 'avatar', alt: '', src: store.user ? avatarURL(store.user.user) : '' }),
    commentBox({
      value: drafts.get(uid) || '',
      compact: true,
      onDraft: (v) => (v ? drafts.set(uid, v) : drafts.delete(uid)),
      onSave: async (text) => {
        try {
          if (findItem(card.uri)?.pending) await store.sync(); // the card must exist on the server
          const c = await store.addComment(current, uid, text);
          drafts.delete(uid);
          if (comments === state) {
            state.list = [c, ...state.list.filter((x) => x.id !== c.id)];
            commentStatus('');
            renderComments();
          }
          return true;
        } catch (e) {
          toast(e.status === 0 ? 'Posting a comment needs a connection to the server.' : e.message);
          return false;
        }
      },
    })));
  if (card.pending) {
    commentStatus('');
    return;
  }
  commentStatus('Loading comments…');
  try {
    const res = await store.comments(current, uid);
    if (comments !== state) return; // another card was opened meanwhile
    state.list = res.comments || [];
    state.members = res.members || [];
    commentStatus('');
    renderComments();
  } catch (e) {
    if (comments !== state) return;
    commentStatus(e.status === 0 ? 'Comments need a connection to the server.' : e.status === 404 ? '' : `Comments could not be loaded: ${e.message}`);
  }
}

const hasFiles = (e) => [...(e.dataTransfer?.types || [])].includes('Files');

// --- drag and drop (mouse, touch with long press, pen) ---

function onPointerDown(e) {
  const el = e.target.closest('.card');
  if (!el || readOnly() || e.button > 0 || drag) return;
  drag = { el, uri: el.dataset.uri, x: e.clientX, y: e.clientY, id: e.pointerId, touch: e.pointerType !== 'mouse', active: false };
  if (drag.touch) drag.timer = setTimeout(() => startDrag(), 300);
  addEventListener('pointermove', onPointerMove);
  addEventListener('pointerup', onPointerUp);
  addEventListener('pointercancel', onPointerCancel);
}

function onPointerMove(e) {
  if (!drag || e.pointerId !== drag.id) return;
  drag.cx = e.clientX;
  drag.cy = e.clientY;
  if (!drag.active) {
    const dist = Math.hypot(e.clientX - drag.x, e.clientY - drag.y);
    if (drag.touch && dist > 8) endDrag(false); // the finger scrolls
    else if (!drag.touch && dist > 5) startDrag();
    return;
  }
  e.preventDefault();
  moveGhost();
  updateTarget();
}

function startDrag() {
  if (!drag || drag.active) return;
  closePopup();
  composer = null;
  drag.active = true;
  drag.cx ??= drag.x;
  drag.cy ??= drag.y;
  const r = drag.el.getBoundingClientRect();
  drag.dx = drag.x - r.left;
  drag.dy = drag.y - r.top;
  const ghost = drag.el.cloneNode(true);
  ghost.classList.add('ghost');
  ghost.style.width = `${r.width}px`;
  document.body.append(ghost);
  drag.ghost = ghost;
  drag.el.classList.add('placeholder');
  document.body.classList.add('dragging');
  navigator.vibrate?.(12);
  moveGhost();
  autoScroll();
}

function moveGhost() {
  drag.ghost.style.left = `${drag.cx - drag.dx}px`;
  drag.ghost.style.top = `${drag.cy - drag.dy}px`;
}

function updateTarget() {
  let col;
  if (narrow.matches) {
    // The column on screen, not the neighbour peeking in at the edge.
    const cols = [...boardEl.querySelectorAll('.col')];
    const w = cols[0].getBoundingClientRect().width + 10;
    col = cols[Math.max(0, Math.min(cols.length - 1, Math.round(boardEl.scrollLeft / w)))];
  } else {
    col = document.elementFromPoint(drag.cx, drag.cy)?.closest('.col');
  }
  boardEl.querySelectorAll('.col.drop').forEach((c) => c !== col && c.classList.remove('drop'));
  if (!col) return;
  col.classList.add('drop');
  const list = col.querySelector('.cards');
  const cards = [...list.querySelectorAll('.card')].filter((c) => c !== drag.el);
  const before = cards.find((c) => {
    const r = c.getBoundingClientRect();
    return drag.cy < r.top + r.height / 2;
  });
  if (before) {
    if (drag.el.nextElementSibling !== before) list.insertBefore(drag.el, before);
  } else if (list.lastElementChild !== drag.el) {
    list.append(drag.el);
  }
}

function autoScroll() {
  if (!drag || !drag.active) return;
  const r = boardEl.getBoundingClientRect();
  const edge = Math.min(60, r.width / 8);
  let moved = false;
  if (narrow.matches) {
    // One column per screen: hovering at an edge pages to the next column.
    const dir = drag.cx < r.left + edge ? -1 : drag.cx > r.right - edge ? 1 : 0;
    const now = performance.now();
    if (!dir) {
      drag.edgeSince = 0;
    } else if (!drag.edgeSince) {
      drag.edgeSince = now;
    } else if (now - drag.edgeSince > 450 && now - (drag.flipped || 0) > 900) {
      const cols = [...boardEl.querySelectorAll('.col')];
      const w = cols[0].getBoundingClientRect().width + 10;
      const i = Math.max(0, Math.min(cols.length - 1, Math.round(boardEl.scrollLeft / w) + dir));
      boardEl.scrollTo({ left: cols[i].offsetLeft - parseFloat(getComputedStyle(boardEl).paddingLeft), behavior: 'smooth' });
      drag.flipped = now;
      setTimeout(() => drag && drag.active && updateTarget(), 400);
    }
  } else if (drag.cx < r.left + edge) {
    boardEl.scrollLeft -= Math.ceil((r.left + edge - drag.cx) / 4);
    moved = true;
  } else if (drag.cx > r.right - edge) {
    boardEl.scrollLeft += Math.ceil((drag.cx - (r.right - edge)) / 4);
    moved = true;
  }
  const list = boardEl.querySelector('.col.drop .cards');
  if (list) {
    const lr = list.getBoundingClientRect();
    if (drag.cy < lr.top + 40) {
      list.scrollTop -= 8;
      moved = true;
    } else if (drag.cy > lr.bottom - 40) {
      list.scrollTop += 8;
      moved = true;
    }
  }
  if (moved) updateTarget();
  requestAnimationFrame(autoScroll);
}

function onPointerUp(e) {
  if (!drag || e.pointerId !== drag.id) return;
  endDrag(drag.active);
}

function onPointerCancel(e) {
  if (!drag || e.pointerId !== drag.id) return;
  endDrag(false);
}

function endDrag(drop) {
  const d = drag;
  clearTimeout(d.timer);
  removeEventListener('pointermove', onPointerMove);
  removeEventListener('pointerup', onPointerUp);
  removeEventListener('pointercancel', onPointerCancel);
  if (!d.active) {
    drag = null;
    return;
  }
  suppressClick = true;
  setTimeout(() => (suppressClick = false), 50);
  d.ghost.remove();
  document.body.classList.remove('dragging');
  boardEl.querySelectorAll('.col.drop').forEach((c) => c.classList.remove('drop'));
  let changes = [];
  const col = d.el.closest('.col');
  if (drop && col) {
    const index = [...col.querySelectorAll('.cards .card')].indexOf(d.el);
    const card = lay.columns.flatMap((c) => c.cards).find((c) => c.uri === d.uri);
    if (card) changes = moveCard(lay, card, col.dataset.uid, index);
  }
  d.el.classList.remove('placeholder');
  drag = null;
  render();
  if (changes.length) applyChanges(changes);
}

// --- start ---

function wire() {
  boardEl.addEventListener('pointerdown', onPointerDown);
  boardEl.addEventListener('click', (e) => {
    const card = e.target.closest('.card');
    if (card && !suppressClick) openEditor(card.dataset.uri);
  });
  boardEl.addEventListener('keydown', (e) => {
    const card = e.target.closest?.('.card');
    if (card && (e.key === 'Enter' || e.key === ' ')) {
      e.preventDefault();
      openEditor(card.dataset.uri);
    }
  });
  boardEl.addEventListener('contextmenu', (e) => {
    if (e.target.closest('.card') && (drag || e.pointerType === 'touch')) e.preventDefault();
  });
  // Stop the page from scrolling while a card is dragged with a finger.
  document.addEventListener('touchmove', (e) => {
    if (drag && drag.active) e.preventDefault();
  }, { passive: false });
  addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && drag && drag.active) endDrag(false);
  });
  boardEl.addEventListener('scroll', () => requestAnimationFrame(updateTabs), { passive: true });

  $('menu-btn').addEventListener('click', () => {
    renderMenu();
    $('menu').showModal();
  });
  for (const d of document.querySelectorAll('dialog')) {
    d.addEventListener('click', (e) => {
      if (e.target === d) d.close(); // backdrop
    });
    d.querySelectorAll('[data-close]').forEach((b) => b.addEventListener('click', () => d.close()));
  }
  $('new-board').addEventListener('click', newBoard);
  $('rename-board').addEventListener('click', () => {
    const b = board();
    const name = prompt('Board name', b.name);
    if (name && name.trim() && name.trim() !== b.name) online(() => store.updateBoard(b.id, { name: name.trim() }));
  });
  $('board-color').addEventListener('change', (e) => online(() => store.updateBoard(current, { color: e.target.value })));
  $('delete-board').addEventListener('click', () => {
    const b = board();
    const q = b.owner ? `Remove “${b.name}” from your boards? ${b.owner} keeps it.` : `Delete the board “${b.name}” with all its cards? This also removes the task list from your devices.`;
    if (confirm(q)) online(async () => {
      await store.deleteBoard(b.id);
      $('menu').close();
    });
  });
  $('install-btn').addEventListener('click', async () => {
    if (!installEvent) return;
    installEvent.prompt();
    await installEvent.userChoice;
    installEvent = null;
    renderMenu();
  });
  addEventListener('beforeinstallprompt', (e) => {
    e.preventDefault();
    installEvent = e;
    renderMenu();
  });

  $('editor').addEventListener('close', () => {
    if ($('editor').returnValue !== 'deleted') saveEditor();
    $('editor').returnValue = '';
  });
  $('ed-title').addEventListener('input', (e) => autoGrow(e.target));
  $('ed-title').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      e.target.blur();
    } else if (e.key === 'Escape') {
      // Undo the typing instead of closing the card.
      const card = findItem(editing);
      if (card && e.target.value !== card.title) {
        e.preventDefault();
        e.stopPropagation();
        e.target.value = card.title;
        autoGrow(e.target);
        e.target.blur();
      }
    }
  });
  $('ed-title').addEventListener('blur', commitTitle);
  $('ed-done').addEventListener('click', toggleDone);
  $('ed-more').addEventListener('click', (e) => moreMenu(e.currentTarget));
  $('editor').addEventListener('scroll', () => {
    const pop = $('editor').querySelector('.popup');
    if (pop && !pop.contains(document.activeElement)) closePopup();
  }, { passive: true });
  $('ed-check-open').addEventListener('click', () => showCheckAdd(true));
  $('ed-check-cancel').addEventListener('click', () => showCheckAdd(false));
  $('ed-att-add').addEventListener('click', () => $('ed-att-file').click());
  $('ed-att-file').addEventListener('change', (e) => {
    attachFiles(editing, e.target.files);
    e.target.value = '';
  });
  // Files dropped on the open card, or on a card of the board.
  const editor = $('editor');
  editor.addEventListener('dragover', (e) => {
    if (!hasFiles(e) || readOnly()) return;
    e.preventDefault();
    editor.classList.add('file-over');
  });
  editor.addEventListener('dragleave', (e) => {
    if (e.target === editor) editor.classList.remove('file-over');
  });
  editor.addEventListener('drop', (e) => {
    editor.classList.remove('file-over');
    if (!hasFiles(e) || readOnly()) return;
    e.preventDefault();
    attachFiles(editing, e.dataTransfer.files);
  });
  editor.addEventListener('paste', (e) => {
    const files = [...(e.clipboardData?.files || [])];
    if (!files.length || readOnly()) return;
    e.preventDefault();
    attachFiles(editing, files);
  });
  let overCard = null;
  const setOver = (c) => {
    if (overCard === c) return;
    overCard?.classList.remove('file-over');
    overCard = c;
    c?.classList.add('file-over');
  };
  let hintTimer = 0;
  addEventListener('dragover', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault(); // never navigate to a dropped file
    if (editor.open) return;
    const c = readOnly() ? null : e.target.closest?.('.card');
    setOver(c);
    e.dataTransfer.dropEffect = c ? 'copy' : 'none';
    const hint = $('drop-hint');
    hint.textContent = readOnly() ? 'This board is read-only.' : 'Drop on a card to attach the files';
    hint.hidden = !!c;
    clearTimeout(hintTimer);
    hintTimer = setTimeout(() => {
      hint.hidden = true;
      setOver(null);
    }, 150);
  });
  addEventListener('drop', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    $('drop-hint').hidden = true;
    const c = editor.open || readOnly() ? null : e.target.closest?.('.card');
    setOver(null);
    if (c) {
      const uri = c.dataset.uri;
      attachFiles(uri, e.dataTransfer.files).then((ok) => ok && toast('Attached to the card'));
    }
  });
  $('ed-check-add').addEventListener('click', addChecklistItem);
  $('ed-check-new').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      addChecklistItem();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      showCheckAdd(false);
    }
  });

  $('sync-btn').addEventListener('click', () => {
    if (store.status === 'login') location.href = loginURL();
    else store.sync();
  });

  store.addEventListener('change', (e) => {
    if (!e.detail || e.detail.board === current) render();
    renderSync();
  });
  store.addEventListener('boards', render);
  store.addEventListener('user', render);
  store.addEventListener('status', () => {
    renderSync();
    if (!board()) render();
  });
  store.addEventListener('problem', (e) => toast(e.detail.message, 6000));

  addEventListener('online', () => store.sync());
  addEventListener('offline', () => store.setStatus('offline'));
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') store.sync();
  });
  setInterval(() => {
    if (document.visibilityState === 'visible' && navigator.onLine) store.sync();
  }, 30000);
}

async function registerWorker() {
  if (!('serviceWorker' in navigator)) return;
  const hadController = !!navigator.serviceWorker.controller;
  navigator.serviceWorker.addEventListener('controllerchange', () => {
    // A new version was installed: reload unless the user is busy.
    if (!hadController) return;
    const reload = () => {
      if (drag || $('editor').open || $('menu').open || composer) setTimeout(reload, 2000);
      else location.reload();
    };
    reload();
  });
  try {
    await navigator.serviceWorker.register('sw.js');
  } catch (e) {
    console.warn('service worker:', e);
  }
}

async function main() {
  wire();
  registerWorker();
  try {
    await store.open();
  } catch (e) {
    toast('This browser does not allow offline storage here; the board needs a connection.', 8000);
    throw e;
  }
  current = saved('tasks.board');
  render();
  renderSync();
  await store.sync();
  render();
  openLinkedCard();
}

// openLinkedCard opens the card given as ?card=<uid> (links in
// notifications), on whichever board has it.
function openLinkedCard() {
  const params = new URLSearchParams(location.search);
  const uid = params.get('card');
  if (!uid) return;
  params.delete('card');
  history.replaceState(null, '', location.pathname + (params.size ? `?${params}` : '') + location.hash);
  for (const b of store.boards) {
    const card = store.items(b.id).find((i) => i.uid === uid && i.kind === 'card');
    if (card) {
      if (current !== b.id) selectBoard(b.id);
      openEditor(card.uri);
      return;
    }
  }
  toast('That card no longer exists.');
}

main();
