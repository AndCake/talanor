// Mail: mailboxes, message list, threaded reader and compose window.
// Data comes from api/ (JSON); one Server-Sent Events stream per tab
// keeps lists and counts current.

const $ = (id) => document.getElementById(id);

// h('div.cls', {attrs}, children...) builds elements; text is always text.
function h(tag, attrs, ...kids) {
  const [name, ...cls] = tag.split('.');
  const el = document.createElement(name || 'div');
  if (cls.length) el.className = cls.join(' ');
  if (attrs && (typeof attrs !== 'object' || attrs instanceof Node || Array.isArray(attrs))) {
    kids.unshift(attrs);
    attrs = null;
  }
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'html') el.innerHTML = v; // only for constant icon markup
    else el.setAttribute(k, v === true ? '' : v);
  }
  const add = (k) => {
    if (k === null || k === undefined || k === false) return;
    if (Array.isArray(k)) k.forEach(add);
    else el.append(k instanceof Node ? k : String(k));
  };
  kids.forEach(add);
  return el;
}

const ICONS = {
  inbox: '<path d="M3.5 13.5 6 5.5h12l2.5 8v5a1.5 1.5 0 0 1-1.5 1.5H5a1.5 1.5 0 0 1-1.5-1.5z"/><path d="M3.5 13.5h5l1.2 2.5h4.6l1.2-2.5h5"/>',
  drafts: '<path d="M14 3.5H7A1.5 1.5 0 0 0 5.5 5v14A1.5 1.5 0 0 0 7 20.5h10a1.5 1.5 0 0 0 1.5-1.5V8z"/><path d="M14 3.5V8h4.5M9 13h6M9 16.5h4"/>',
  sent: '<path d="m21 3.5-8.5 17-2.5-7.5-7.5-2.5z"/><path d="m10 13 11-9.5"/>',
  archive: '<rect x="3.5" y="4.5" width="17" height="4" rx="1"/><path d="M5 8.5v10A1.5 1.5 0 0 0 6.5 20h11a1.5 1.5 0 0 0 1.5-1.5v-10M10 12.5h4"/>',
  junk: '<circle cx="12" cy="12" r="8.5"/><path d="m6 6 12 12"/>',
  trash: '<path d="M4.5 7h15M9.5 7V4.5h5V7M6.5 7l1 12.5A1.5 1.5 0 0 0 9 21h6a1.5 1.5 0 0 0 1.5-1.5l1-12.5M10 11v6M14 11v6"/>',
  folder: '<path d="M3.5 7A1.5 1.5 0 0 1 5 5.5h4.5l2 2.5H19A1.5 1.5 0 0 1 20.5 9.5v8A1.5 1.5 0 0 1 19 19H5a1.5 1.5 0 0 1-1.5-1.5z"/>',
  star: '<path d="m12 3.8 2.5 5.2 5.7.7-4.2 3.9 1.1 5.6L12 16.4l-5.1 2.8L8 13.6 3.8 9.7l5.7-.7z"/>',
  clip: '<path d="m20 11.5-8 8a5 5 0 0 1-7-7l8.5-8.5a3.3 3.3 0 0 1 4.7 4.7L9.7 17.2a1.7 1.7 0 0 1-2.4-2.4L15 7"/>',
  reply: '<path d="M9.5 6 4 11.5 9.5 17M4 11.5h10a6 6 0 0 1 6 6v1"/>',
  replyAll: '<path d="M8 6 2.5 11.5 8 17M12.5 6 7 11.5l5.5 5.5M7 11.5h7.5a6 6 0 0 1 6 6v1"/>',
  forward: '<path d="m14.5 6 5.5 5.5-5.5 5.5M20 11.5H10a6 6 0 0 0-6 6v1"/>',
  back: '<path d="M19 12H5M11 6l-6 6 6 6"/>',
  unread: '<rect x="3" y="5.5" width="18" height="13" rx="2"/><path d="m3.8 7 8.2 6 8.2-6"/>',
  read: '<path d="M3 10.5 12 4l9 6.5V19a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 19z"/><path d="m3.5 11 8.5 6 8.5-6"/>',
  more: '<circle cx="12" cy="5.5" r="1.2"/><circle cx="12" cy="12" r="1.2"/><circle cx="12" cy="18.5" r="1.2"/>',
  move: '<path d="M3.5 7A1.5 1.5 0 0 1 5 5.5h4.5l2 2.5H19A1.5 1.5 0 0 1 20.5 9.5v8A1.5 1.5 0 0 1 19 19H5a1.5 1.5 0 0 1-1.5-1.5z"/><path d="m12 11 2.5 2.5L12 16M8 13.5h6.5"/>',
  notSpam: '<circle cx="12" cy="12" r="8.5"/><path d="m8.5 12.2 2.4 2.4 4.6-4.6"/>',
  close: '<path d="M6 6l12 12M18 6 6 18"/>',
  min: '<path d="M6 12h12"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  download: '<path d="M12 4v11M7 10.5l5 5 5-5M5 19.5h14"/>',
  save: '<path d="M3.5 7A1.5 1.5 0 0 1 5 5.5h4.5l2 2.5H19A1.5 1.5 0 0 1 20.5 9.5v8A1.5 1.5 0 0 1 19 19H5a1.5 1.5 0 0 1-1.5-1.5z"/><path d="M12 10.5v6M9.5 14l2.5 2.5 2.5-2.5"/>',
  calendar: '<rect x="3.5" y="5" width="17" height="15.5" rx="2"/><path d="M3.5 9.5h17M8 3v4M16 3v4"/>',
  file: '<path d="M14 3.5H7A1.5 1.5 0 0 0 5.5 5v14A1.5 1.5 0 0 0 7 20.5h10a1.5 1.5 0 0 0 1.5-1.5V8z"/><path d="M14 3.5V8h4.5"/>',
  copy: '<rect x="8.5" y="8.5" width="11" height="11" rx="1.5"/><path d="M15.5 8.5V6A1.5 1.5 0 0 0 14 4.5H6A1.5 1.5 0 0 0 4.5 6v8A1.5 1.5 0 0 0 6 15.5h2.5"/>',
};
const icon = (name) => {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 24 24');
  s.setAttribute('aria-hidden', 'true');
  s.innerHTML = ICONS[name];
  return s;
};
const iconBtn = (name, title, onclick, cls = '') =>
  h('button.icon-btn' + (cls ? '.' + cls : ''), { title, 'aria-label': title, type: 'button', onclick }, icon(name));

const S = {
  me: null, csrf: '', addresses: [], boxes: [], domain: '', canSend: false, maxSize: 0,
  box: 0, query: '', messages: [], next: '', loading: false,
  selected: new Set(), open: 0, view: null,
  boxById: new Map(), junkScore: 4,
};

// --- API ---

class APIError extends Error {
  constructor(msg, status) { super(msg); this.status = status; }
}

async function api(path, body, raw) {
  const opt = { credentials: 'same-origin', headers: {} };
  if (body !== undefined) {
    opt.method = 'POST';
    opt.headers.requesttoken = S.csrf;
    if (raw) opt.body = body;
    else {
      opt.headers['Content-Type'] = 'application/json';
      opt.body = JSON.stringify(body);
    }
  }
  let res;
  try {
    res = await fetch('api/' + path, opt);
  } catch {
    throw new APIError('No connection to the server.', 0);
  }
  if (res.status === 401) {
    location.href = '../../login?redirect_url=' + encodeURIComponent(location.pathname + location.hash);
    throw new APIError('Please log in again.', 401);
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new APIError(data.error || 'Something went wrong.', res.status);
  return data;
}

// --- helpers ---

let toastTimer;
function toast(msg, action, fn) {
  const t = $('toast');
  t.replaceChildren(h('span', msg));
  if (action) t.append(h('button', { type: 'button', onclick: () => { t.hidden = true; fn(); } }, action));
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.hidden = true; }, action ? 7000 : 4000);
}
const fail = (e) => toast(e.message || String(e));

function fmtDate(sec) {
  const d = new Date(sec * 1000), now = new Date();
  if (d.toDateString() === now.toDateString()) return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  if (d.getFullYear() === now.getFullYear()) return d.toLocaleDateString([], { day: 'numeric', month: 'short' });
  return d.toLocaleDateString([], { day: 'numeric', month: 'short', year: 'numeric' });
}
const fmtFull = (sec) => new Date(sec * 1000).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
function fmtSize(n) {
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return Math.round(n / 1024) + ' KB';
  return (n / 1024 / 1024).toFixed(1) + ' MB';
}
const addrText = (a) => a.name ? `${a.name} <${a.email}>` : a.email;
const addrShort = (a) => a.name || a.email;
const mine = (email) => S.addresses.includes((email || '').toLowerCase());

function avatar(a) {
  const s = (a.name || a.email || '?').trim();
  let hash = 0;
  for (const c of (a.email || s).toLowerCase()) hash = (hash * 31 + c.charCodeAt(0)) | 0;
  const el = h('span.av', s.slice(0, 1).toUpperCase());
  el.style.background = `hsl(${Math.abs(hash) % 360} 45% 48%)`;
  return el;
}

// Plain text with links; quoted blocks (lines starting with ">") folded.
const URL_RE = /\b(https?:\/\/[^\s<>"']+[^\s<>"'.,;:!?)\]])|\b(mailto:[^\s<>"']+)/g;
function linkify(text) {
  const out = [];
  let last = 0;
  for (const m of text.matchAll(URL_RE)) {
    out.push(text.slice(last, m.index));
    out.push(h('a', { href: m[0], target: '_blank', rel: 'noopener noreferrer' }, m[0]));
    last = m.index + m[0].length;
  }
  out.push(text.slice(last));
  return out;
}
function renderText(text) {
  const box = h('div.text');
  const lines = text.replace(/\s+$/, '').split('\n');
  let quoted = [];
  const flush = () => {
    if (!quoted.length) return;
    const q = h('div.quote', linkify(quoted.join('\n')));
    if (quoted.length > 3) {
      q.hidden = true;
      const btn = h('button.quote-toggle', { type: 'button', title: 'Show quoted text', onclick: () => { q.hidden = !q.hidden; } }, '•••');
      box.append(btn);
    }
    box.append(q);
    quoted = [];
  };
  let plain = [];
  const flushPlain = () => { if (plain.length) { box.append(...linkify(plain.join('\n') + '\n')); plain = []; } };
  for (const line of lines) {
    if (/^\s*>/.test(line)) {
      flushPlain();
      quoted.push(line.replace(/^\s*> ?/, ''));
    } else {
      flush();
      plain.push(line);
    }
  }
  flush();
  flushPlain();
  return box;
}

// --- mailboxes ---

function boxIcon(b) { return icon(b.special || 'folder'); }
function boxLabel(b) {
  return { inbox: 'Inbox', drafts: 'Drafts', sent: 'Sent', archive: 'Archive', junk: 'Junk', trash: 'Trash' }[b.special] || b.name;
}
const special = (sp) => S.boxes.find((b) => b.special === sp);

function renderBoxes() {
  const nav = $('boxes');
  nav.replaceChildren();
  const link = (b) => {
    const n = b.special === 'drafts' ? b.total : (b.special === 'sent' || b.special === 'trash' ? 0 : b.unread);
    return h('a' + (b.id === S.box && !S.query ? '.on' : ''), { href: '#box/' + b.id, title: boxLabel(b) },
      boxIcon(b), h('span', boxLabel(b)), n ? h('span.n', n) : null);
  };
  S.boxes.filter((b) => b.special).forEach((b) => nav.append(link(b)));
  nav.append(h('div.sec', h('span', 'Folders'), iconBtn('plus', 'New folder', newFolder)));
  S.boxes.filter((b) => !b.special).forEach((b) => nav.append(link(b)));
  const inbox = special('inbox');
  document.title = (inbox && inbox.unread ? `(${inbox.unread}) ` : '') + 'Mail – ' + S.server;
}

async function loadBoxes() {
  S.boxes = await api('mailboxes');
  S.boxById = new Map(S.boxes.map((b) => [b.id, b]));
  renderBoxes();
}

async function newFolder() {
  const name = await prompt('New folder', 'Name');
  if (!name) return;
  try {
    const r = await api('mailboxes/create', { name });
    await loadBoxes();
    location.hash = '#box/' + r.id;
  } catch (e) { fail(e); }
}

// --- the list ---

function currentBox() { return S.boxById.get(S.box); }

async function loadList(more) {
  if (S.loading) return;
  S.loading = true;
  try {
    const before = more ? '&before=' + encodeURIComponent(S.next) : '';
    const r = S.query
      ? await api('search?q=' + encodeURIComponent(S.query) + before)
      : await api('list?mailbox=' + S.box + before);
    S.messages = more ? S.messages.concat(r.messages) : r.messages;
    S.next = r.next;
    if (!more) S.selected.clear();
    renderList();
  } catch (e) {
    fail(e);
  } finally {
    S.loading = false;
  }
}

function rowFor(m) {
  const box = S.boxById.get(m.mailbox);
  const outgoing = box && (box.special === 'sent' || box.special === 'drafts');
  const who = outgoing ? 'To: ' + (m.to.map(addrShort).join(', ') || '(no recipient)') : addrShort(m.from) || '(unknown sender)';
  const cb = h('input', { type: 'checkbox', 'aria-label': 'Select', onclick: (ev) => {
    ev.stopPropagation();
    if (cb.checked) S.selected.add(m.id); else S.selected.delete(m.id);
    renderToolbar();
  } });
  cb.checked = S.selected.has(m.id);
  const row = h('div.row' + (m.seen ? '' : '.unread') + (m.id === S.open ? '.on' : ''), {
    role: 'button', tabindex: '0', 'data-id': m.id,
    onclick: () => openMessage(m.id),
    onkeydown: (ev) => { if (ev.key === 'Enter') openMessage(m.id); },
  },
  cb,
  h('span.who', who),
  h('span.when', { title: fmtFull(m.date) }, fmtDate(m.date)),
  h('span.line',
    m.draft ? h('span.badge.draft', 'Draft') : null,
    S.query && box ? h('span.badge', boxLabel(box)) : null,
    m.flagged ? h('span.star', icon('star')) : null,
    m.invite ? h('span', { title: inviteLabel(m.invite) }, icon('calendar')) : null,
    m.hasAttachments ? icon('clip') : null,
    h('span.subj', m.subject || '(no subject)'),
    m.snippet ? h('span', '– ' + m.snippet) : null));
  return row;
}

function renderList() {
  const list = $('list');
  list.replaceChildren();
  if (!S.messages.length) {
    list.append(h('div.none', S.query ? 'No messages match your search.' : 'No messages here.'));
  }
  for (const m of S.messages) list.append(rowFor(m));
  if (S.next) list.append(h('button.btn.more', { type: 'button', onclick: () => loadList(true) }, 'Load more'));
  const b = currentBox();
  $('list-title').textContent = S.query ? `Search: ${S.query}` : (b ? boxLabel(b) : '');
  renderToolbar();
}

function renderToolbar() {
  const sel = [...S.selected];
  const all = $('select-all');
  all.checked = sel.length > 0 && sel.length === S.messages.length;
  all.indeterminate = sel.length > 0 && !all.checked;
  const tb = $('tb-actions');
  tb.hidden = !sel.length;
  $('list-title').hidden = sel.length > 0;
  if (!sel.length) return;
  const b = currentBox();
  const inJunk = b && b.special === 'junk' && !S.query;
  tb.replaceChildren(
    iconBtn('archive', 'Archive', () => moveTo(sel, special('archive').id)),
    iconBtn('trash', 'Delete', () => del(sel)),
    inJunk ? iconBtn('notSpam', 'Not spam', () => spam(sel, false)) : iconBtn('junk', 'Spam', () => spam(sel, true)),
    iconBtn('read', 'Mark as read', () => flags(sel, { seen: true })),
    iconBtn('unread', 'Mark as unread', () => flags(sel, { seen: false })),
    iconBtn('move', 'Move to…', () => pickBox().then((id) => id && moveTo(sel, id))),
  );
}

// --- actions ---

async function flags(ids, f) {
  try {
    await api('flags', { ids, ...f });
    for (const m of S.messages) if (ids.includes(m.id)) Object.assign(m, f);
    renderList();
    loadBoxes();
  } catch (e) { fail(e); }
}

function dropFromList(ids) {
  S.messages = S.messages.filter((m) => !ids.includes(m.id));
  ids.forEach((id) => S.selected.delete(id));
  if (ids.includes(S.open)) closeReader();
  renderList();
}

async function moveTo(ids, box, undo = true) {
  const before = S.messages.filter((m) => ids.includes(m.id)).map((m) => [m.id, m.mailbox]);
  try {
    await api('move', { ids, mailbox: box });
    dropFromList(ids);
    loadBoxes();
    const b = S.boxById.get(box);
    if (undo) {
      toast(`${ids.length === 1 ? 'Message' : ids.length + ' messages'} moved to ${b ? boxLabel(b) : 'folder'}.`, 'Undo', async () => {
        const byBox = new Map();
        for (const [id, mb] of before) byBox.set(mb, [...(byBox.get(mb) || []), id]);
        for (const [mb, list] of byBox) await api('move', { ids: list, mailbox: mb }).catch(fail);
        loadList();
        loadBoxes();
      });
    }
  } catch (e) { fail(e); }
}

async function del(ids) {
  const b = currentBox();
  const forGood = b && (b.special === 'trash' || b.special === 'junk') && !S.query;
  if (forGood && !(await confirmDlg(`Delete ${ids.length === 1 ? 'this message' : ids.length + ' messages'} for good?`, 'Delete'))) return;
  if (!forGood) return moveTo(ids, special('trash').id);
  try {
    await api('delete', { ids });
    dropFromList(ids);
    loadBoxes();
  } catch (e) { fail(e); }
}

// senderOf finds the sender of a message in the list or the reader.
function senderOf(id) {
  const m = S.messages.find((x) => x.id === id) || (S.view && S.view.thread.find((x) => x.id === id));
  return m && m.from && m.from.email ? m.from.email.toLowerCase() : '';
}

async function spam(ids, isSpam) {
  try {
    const senders = [...new Set(ids.map(senderOf).filter(Boolean))];
    await api('spam', { ids, spam: isSpam });
    dropFromList(ids);
    loadBoxes();
    if (!isSpam && senders.length === 1 && !mine(senders[0])) {
      toast('Moved to Inbox. The junk filter learns from this.', 'Always allow ' + senders[0], () => senderRule(senders[0], 'allow'));
    } else {
      toast(isSpam ? 'Moved to Junk. The junk filter learns from this.' : 'Moved to Inbox. The junk filter learns from this.');
    }
  } catch (e) { fail(e); }
}

// senderRule allows or blocks an address or domain ('' removes the rule).
async function senderRule(pattern, action, quiet) {
  try {
    const r = await api('junk', { pattern, action });
    if (!quiet) toast(action === 'allow' ? `Mail from ${pattern} will not go to Junk.` : action === 'block' ? `Mail from ${pattern} goes to Junk.` : `Removed ${pattern}.`);
    return r;
  } catch (e) { fail(e); return null; }
}

async function blockSender(t) {
  const addr = (t.from.email || '').toLowerCase();
  const dom = addr.split('@')[1] || '';
  const choice = await dialog('Block sender',
    h('div', h('p', 'Future mail from this sender goes straight to Junk. ', t.id && !inSpecial(t, 'junk') ? 'This message moves to Junk too.' : ''),
      h('ul.files',
        h('li', h('button', { type: 'button', onclick: () => $('dialog')._done(addr) }, icon('junk'), 'Block ', h('b', addr))),
        dom ? h('li', h('button', { type: 'button', onclick: () => $('dialog')._done(dom) }, icon('junk'), 'Block everyone at ', h('b', dom))) : null)),
    [['Cancel', null]]);
  if (!choice) return;
  if (!(await senderRule(choice, 'block', true))) return;
  if (!inSpecial(t, 'junk')) {
    await api('spam', { ids: [t.id], spam: true }).catch(fail);
    dropFromList([t.id]);
    loadBoxes();
    if (S.open === t.id) closeReader();
  }
  toast(`Blocked ${choice}. Its mail goes to Junk from now on.`);
}

function inSpecial(t, sp) {
  const b = S.boxById.get(t.mailbox);
  return !!b && b.special === sp;
}

const fmtPoints = (p) => (p > 0 ? '+' : p < 0 ? '−' : '±') + Math.abs(Math.round(p * 10) / 10);

// whyPanel lists the findings of the spam check of a message.
function whyPanel(t, noScore) {
  const w = t.why;
  const box = h('div.why');
  if (w) {
    if (!noScore) box.append(h('p', h('b', 'Spam score ' + (Math.round(w.score * 10) / 10)), ` — mail goes to Junk at ${w.threshold} or more.`));
    if (w.reasons && w.reasons.length) {
      box.append(h('ul', w.reasons.map((r) => h('li', h('span.pts' + (r.points > 0 ? '.up' : r.points < 0 ? '.down' : ''), fmtPoints(r.points)), h('span', r.text)))));
    } else box.append(h('p.muted', 'Nothing suspicious was found.'));
  }
  if (t.auth) box.append(h('p.muted', 'Sender checks: ', h('code', t.auth)));
  return box;
}

// --- the reader ---

function closeReader() {
  S.open = 0;
  S.view = null;
  $('reader-body').hidden = true;
  $('reader-empty').hidden = false;
  $('app').dataset.view = 'list';
  document.querySelectorAll('.row.on').forEach((r) => r.classList.remove('on'));
}

async function openMessage(id) {
  const m = S.messages.find((x) => x.id === id);
  if (m && m.draft) {
    try {
      const r = await api('message?id=' + id);
      openCompose(draftToCompose(r.thread.find((t) => t.id === id) || r.thread[r.thread.length - 1]));
    } catch (e) { fail(e); }
    return;
  }
  const want = '#box/' + (S.query ? 'search/' + encodeURIComponent(S.query) : S.box) + '/' + id;
  if (location.hash !== want) history.replaceState(null, '', want);
  S.open = id;
  document.querySelectorAll('.row').forEach((r) => r.classList.toggle('on', Number(r.dataset.id) === id));
  $('app').dataset.view = 'read';
  let r;
  try {
    r = await api('message?id=' + id);
  } catch (e) {
    fail(e);
    return;
  }
  if (S.open !== id) return;
  S.view = r;
  renderReader();
  // Opening marks the thread as read.
  const unread = r.thread.filter((t) => !t.seen).map((t) => t.id);
  if (unread.length) {
    api('flags', { ids: unread, seen: true }).then(() => {
      for (const x of S.messages) if (unread.includes(x.id)) x.seen = true;
      renderList();
      loadBoxes();
    }).catch(() => {});
  }
}

function renderReader() {
  const r = S.view;
  const body = $('reader-body');
  const msg = r.message;
  const box = S.boxById.get(msg.mailbox);
  const inJunk = box && box.special === 'junk';
  const inTrash = box && box.special === 'trash';
  const last = r.thread[r.thread.length - 1];
  body.replaceChildren(
    h('div.rhead',
      iconBtn('back', 'Back to the list', () => { closeReader(); history.replaceState(null, '', '#box/' + (S.query ? 'search/' + encodeURIComponent(S.query) : S.box)); }),
      iconBtn('archive', 'Archive', () => moveTo([msg.id], special('archive').id)),
      iconBtn('trash', inTrash ? 'Delete for good' : 'Delete', () => del([msg.id])),
      inJunk ? iconBtn('notSpam', 'Not spam', () => spam([msg.id], false)) : iconBtn('junk', 'Spam', () => spam([msg.id], true)),
      iconBtn('unread', 'Mark as unread', () => { flags([msg.id], { seen: false }); closeReader(); }),
      iconBtn('move', 'Move to…', () => pickBox().then((id) => id && moveTo([msg.id], id))),
      h('span.sp'),
      iconBtn('star', msg.flagged ? 'Remove star' : 'Star', () => { msg.flagged = !msg.flagged; flags([msg.id], { flagged: msg.flagged }); renderReader(); }, msg.flagged ? 'on' : ''),
    ),
    h('h1.subject', msg.subject || '(no subject)'),
    ...r.thread.map((t, i) => renderMsg(t, i === r.thread.length - 1 || !t.seen || t.id === msg.id)),
    h('div.msg-actions',
      h('button.btn', { type: 'button', onclick: () => openCompose(replyTo(last, false)) }, icon('reply'), 'Reply'),
      (last.to.length + (last.cc || []).length > 1) ? h('button.btn', { type: 'button', onclick: () => openCompose(replyTo(last, true)) }, icon('replyAll'), 'Reply all') : null,
      h('button.btn', { type: 'button', onclick: () => openCompose(forward(last)) }, icon('forward'), 'Forward'),
    ),
  );
  $('reader-empty').hidden = true;
  body.hidden = false;
  $('reader').scrollTop = 0;
}

function renderMsg(t, expanded) {
  const card = h('article.msg' + (expanded ? '' : '.collapsed'));
  const recipients = [
    t.to.length ? 'to ' + t.to.map(addrShort).join(', ') : '',
    t.cc && t.cc.length ? 'cc ' + t.cc.map(addrShort).join(', ') : '',
    t.bcc && t.bcc.length ? 'bcc ' + t.bcc.map(addrShort).join(', ') : '',
  ].filter(Boolean).join(' · ');
  const head = h('div.msg-head', { onclick: () => { card.classList.toggle('collapsed'); fill(); } },
    avatar(t.from),
    h('div.msg-meta',
      h('div.from', t.from.name || t.from.email, t.from.name ? h('span.addr', ' <' + t.from.email + '>') : null),
      expanded ? h('div.to', recipients) : h('div.snip', t.snippet)),
    h('span.msg-date', { title: fmtFull(t.date) }, fmtDate(t.date)));
  const bodyEl = h('div.msg-body');
  card.append(head, bodyEl);
  let filled = false;
  const fill = () => {
    if (filled || card.classList.contains('collapsed')) return;
    filled = true;
    const auth = t.auth || '';
    if (t.invite) bodyEl.append(inviteCard(t));
    const fromOther = t.from && t.from.email && !mine(t.from.email);
    if (inSpecial(t, 'junk') && t.why) {
      const addr = (t.from.email || '').toLowerCase();
      bodyEl.append(h('div.notice.junk',
        h('details', h('summary', h('b', 'Why is this in Junk?'), ` Spam score ${Math.round(t.why.score * 10) / 10} (Junk from ${t.why.threshold})`), whyPanel(t, true)),
        h('span.acts',
          h('button.btn', { type: 'button', onclick: () => spam([t.id], false) }, 'Not spam'),
          addr ? h('button.btn', { type: 'button', onclick: async () => { if (await senderRule(addr, 'allow')) spam([t.id], false); } }, 'Always allow sender') : null)));
    } else if (t.spam >= ((t.why && t.why.threshold) || S.junkScore) || /spf=fail|dmarc=fail/.test(auth)) {
      bodyEl.append(h('div.notice.warn', 'Be careful with this message: the sender could not be verified (' + auth + ').'));
    }
    if (t.hasHtml) {
      const frame = h('iframe', {
        sandbox: 'allow-same-origin allow-popups allow-popups-to-escape-sandbox',
        referrerpolicy: 'no-referrer', title: 'Message', loading: 'lazy',
        src: 'api/html?id=' + t.id,
      });
      const fit = () => {
        try {
          const d = frame.contentDocument;
          if (d && d.documentElement) frame.style.height = d.documentElement.scrollHeight + 'px';
        } catch { /* not ours */ }
      };
      frame.addEventListener('load', () => {
        fit();
        try {
          const d = frame.contentDocument;
          new ResizeObserver(fit).observe(d.documentElement);
          d.querySelectorAll('img').forEach((img) => img.addEventListener('load', fit));
        } catch { /* ignore */ }
      });
      if (t.images || t.remoteImages) {
        const n = h('div.notice', 'Pictures are hidden to protect your privacy and your device.',
          h('button.btn', { type: 'button', onclick: () => { frame.src = 'api/html?images=1&id=' + t.id; n.remove(); } }, 'Show pictures'));
        bodyEl.append(n);
      }
      bodyEl.append(frame);
    } else {
      bodyEl.append(renderText(t.text || ''));
    }
    const atts = (t.attachments || []).filter((a) => !a.inline || !t.hasHtml);
    if (atts.length) {
      bodyEl.append(h('div.atts', atts.map((a) => h('div.att',
        h('a', { href: `api/part?id=${t.id}&part=${encodeURIComponent(a.part)}`, title: 'Download ' + a.name, download: a.name },
          icon('file'), h('span.nm', a.name), h('span.sz', fmtSize(a.size))),
        iconBtn('save', 'Save to Files', () => saveToFiles(t.id, a)))),
        atts.length > 1 ? h('button.link', { type: 'button', onclick: () => saveAllToFiles(t.id, atts) }, 'Save all to Files') : null));
    }
    bodyEl.append(h('div.atts',
      h('button.link', { type: 'button', onclick: () => openCompose(replyTo(t, false)) }, 'Reply'),
      h('button.link', { type: 'button', onclick: () => openCompose(forward(t)) }, 'Forward'),
      h('a.link', { href: 'api/raw?id=' + t.id, target: '_blank', rel: 'noopener' }, 'Show original'),
      t.listUnsubscribe ? h('a.link', { href: t.listUnsubscribe, target: '_blank', rel: 'noopener noreferrer' }, 'Unsubscribe') : null,
      fromOther && t.why ? h('button.link', { type: 'button', onclick: () => blockSender(t) }, 'Block sender') : null,
      auth || t.why ? h('button.link.auth', { type: 'button', title: 'Sender checks and spam score', 'aria-expanded': 'false', onclick: (ev) => {
        const open = bodyEl.querySelector(':scope > .why');
        if (open) { open.remove(); ev.currentTarget.setAttribute('aria-expanded', 'false'); return; }
        bodyEl.append(whyPanel(t));
        ev.currentTarget.setAttribute('aria-expanded', 'true');
      } }, t.why ? 'Spam check: ' + (Math.round(t.why.score * 10) / 10) : auth) : null));
  };
  fill();
  return card;
}

async function saveAllToFiles(id, atts) {
  const dir = await pickFolder();
  if (!dir) return;
  let ok = 0, url = '';
  for (const a of atts) {
    try {
      const r = await api('savefile', { id, part: a.part, dir });
      ok++;
      url = r.url;
    } catch (e) { fail(e); }
  }
  if (ok) toast(`${ok} file${ok === 1 ? '' : 's'} saved to ${dir}.`, 'Open', () => { location.href = url; });
}

async function saveToFiles(id, a) {
  const dir = await pickFolder();
  if (!dir) return;
  try {
    const r = await api('savefile', { id, part: a.part, dir });
    toast('Saved as ' + r.path + '.', 'Open', () => { location.href = r.url; });
  } catch (e) { fail(e); }
}

// --- composing ---

function quote(t) {
  const who = t.from.name ? `${t.from.name} <${t.from.email}>` : t.from.email;
  return `\n\nOn ${fmtFull(t.date)}, ${who} wrote:\n` + (t.text || '').replace(/\s+$/, '').split('\n').map((l) => '> ' + l).join('\n');
}

function fromFor(t) {
  for (const a of [...t.to, ...(t.cc || [])]) if (mine(a.email)) return a.email.toLowerCase();
  return S.addresses[0];
}

function refsFor(t) {
  return [t.references || '', t.messageId || ''].join(' ').trim();
}

function replyTo(t, all) {
  const outgoing = mine(t.from.email);
  const to = outgoing ? t.to : (t.replyTo && t.replyTo.length ? t.replyTo : [t.from]);
  const cc = [];
  if (all) {
    const seen = new Set(to.map((a) => a.email.toLowerCase()));
    for (const a of [...(outgoing ? [] : t.to), ...(t.cc || [])]) {
      const k = a.email.toLowerCase();
      if (!seen.has(k) && !mine(k)) { seen.add(k); cc.push(a); }
    }
  }
  return {
    from: fromFor(t), to: to.map(addrText).join(', '), cc: cc.map(addrText).join(', '),
    subject: /^re:/i.test(t.subject) ? t.subject : 'Re: ' + t.subject,
    text: quote(t), inReplyTo: t.messageId || '', references: refsFor(t), focus: 'text',
  };
}

function forward(t) {
  const head = ['---------- Forwarded message ----------', 'From: ' + addrText(t.from), 'Date: ' + fmtFull(t.date),
    'Subject: ' + t.subject, 'To: ' + t.to.map(addrText).join(', ')];
  if (t.cc && t.cc.length) head.push('Cc: ' + t.cc.map(addrText).join(', '));
  return {
    from: fromFor(t), subject: /^fwd?:/i.test(t.subject) ? t.subject : 'Fwd: ' + t.subject,
    text: '\n\n' + head.join('\n') + '\n\n' + (t.text || ''),
    attachments: (t.attachments || []).filter((a) => !a.inline).map((a) => ({ message: t.id, part: a.part, name: a.name, size: a.size })),
    focus: 'to',
  };
}

function draftToCompose(t) {
  return {
    draft: t.id, from: mine(t.from.email) ? t.from.email.toLowerCase() : S.addresses[0],
    to: t.to.map(addrText).join(', '), cc: (t.cc || []).map(addrText).join(', '), bcc: (t.bcc || []).map(addrText).join(', '),
    subject: t.subject, text: t.text || '', inReplyTo: t.inReplyTo || '', references: t.references || '',
    attachments: (t.attachments || []).map((a) => ({ message: t.id, part: a.part, name: a.name, size: a.size })),
  };
}

let C = null; // the open compose window

function openCompose(init = {}) {
  if (C && C.dirty && !confirm('Discard the message you are writing?')) return;
  if (C) C.close(false);
  const st = {
    draft: init.draft || 0, inReplyTo: init.inReplyTo || '', references: init.references || '',
    attachments: [...(init.attachments || [])], dirty: false, saving: null, timer: 0, sending: false,
  };
  const el = $('compose');
  const fromSel = h('select', { 'aria-label': 'From' }, S.addresses.map((a) => h('option', { value: a }, `${S.me.name} <${a}>`)));
  fromSel.value = init.from && S.addresses.includes(init.from) ? init.from : S.addresses[0];
  const to = h('input', { type: 'text', 'aria-label': 'To', autocomplete: 'off', value: init.to || '' });
  const cc = h('input', { type: 'text', 'aria-label': 'Cc', autocomplete: 'off', value: init.cc || '' });
  const bcc = h('input', { type: 'text', 'aria-label': 'Bcc', autocomplete: 'off', value: init.bcc || '' });
  const subject = h('input', { type: 'text', 'aria-label': 'Subject', value: init.subject || '' });
  const text = h('textarea.c-text', { 'aria-label': 'Message' });
  text.value = init.text || '';
  const ccRow = h('div.c-field', h('label', 'Cc'), cc);
  const bccRow = h('div.c-field', h('label', 'Bcc'), bcc);
  ccRow.hidden = !init.cc;
  bccRow.hidden = !init.bcc;
  const title = h('b', init.subject || 'New message');
  const status = h('span.status');
  const attsEl = h('div.c-atts');
  const fileIn = h('input', { type: 'file', multiple: true, hidden: true });
  const sendBtn = h('button.btn.primary', { type: 'button', onclick: () => send() }, 'Send');

  const renderAtts = () => {
    attsEl.replaceChildren(...st.attachments.map((a, i) => h('div.att',
      icon('file'), h('span.nm', a.name), h('span.sz', a.size !== undefined ? fmtSize(a.size) : ''),
      a.uploading ? h('span.sz', '…') : iconBtn('close', 'Remove', () => { st.attachments.splice(i, 1); renderAtts(); changed(); }))));
  };
  const payload = () => ({
    draft: st.draft, from: fromSel.value, to: to.value, cc: cc.value, bcc: bcc.value, subject: subject.value, text: text.value,
    inReplyTo: st.inReplyTo, references: st.references,
    attachments: st.attachments.filter((a) => !a.uploading).map(({ upload, file, message, part }) => ({ upload, file, message, part })),
  });
  const saveDraft = async () => {
    clearTimeout(st.timer);
    if (!st.dirty || st.sending) return;
    if (st.saving) await st.saving;
    st.dirty = false;
    status.textContent = 'Saving…';
    st.saving = api('draft', payload()).then((r) => {
      st.draft = r.id;
      // Attachments now live in the draft.
      status.textContent = 'Draft saved';
      return api('message?id=' + r.id).then((v) => {
        const t = v.thread.find((x) => x.id === r.id);
        if (t && !st.attachments.some((a) => a.uploading)) {
          st.attachments = (t.attachments || []).map((a) => ({ message: t.id, part: a.part, name: a.name, size: a.size }));
          renderAtts();
        }
      });
    }).catch((e) => { st.dirty = true; status.textContent = e.message; }).finally(() => { st.saving = null; });
    return st.saving;
  };
  const changed = () => {
    st.dirty = true;
    status.textContent = '';
    title.textContent = subject.value || 'New message';
    clearTimeout(st.timer);
    st.timer = setTimeout(saveDraft, 4000);
  };
  const send = async () => {
    if (st.sending) return;
    if (st.attachments.some((a) => a.uploading)) { toast('Wait until the attachments are uploaded.'); return; }
    if (!to.value.trim() && !cc.value.trim() && !bcc.value.trim()) { toast('Add a recipient.'); to.focus(); return; }
    if (!subject.value.trim() && !(await confirmDlg('Send without a subject?', 'Send'))) return;
    if (st.saving) await st.saving;
    clearTimeout(st.timer);
    st.sending = true;
    sendBtn.disabled = true;
    status.textContent = 'Sending…';
    try {
      await api('send', payload());
      st.dirty = false;
      close(false);
      toast('Message sent.');
      loadBoxes();
      if (S.view) openMessage(S.open);
      checkOutbox();
    } catch (e) {
      status.textContent = '';
      fail(e);
    } finally {
      st.sending = false;
      sendBtn.disabled = false;
    }
  };
  const close = async (save = true) => {
    if (save && st.dirty) await saveDraft();
    clearTimeout(st.timer);
    el.hidden = true;
    el.replaceChildren();
    C = null;
    loadBoxes();
    const b = currentBox();
    if (b && b.special === 'drafts') loadList();
  };
  const discard = async () => {
    clearTimeout(st.timer);
    st.dirty = false;
    if (st.saving) await st.saving;
    if (st.draft) await api('delete', { ids: [st.draft] }).catch(() => {});
    close(false);
    toast('Draft discarded.');
  };
  const upload = async (files) => {
    for (const f of files) {
      if (f.size > S.maxSize) { toast(`${f.name} is too big to send by mail.`); continue; }
      const a = { name: f.name, size: f.size, uploading: true };
      st.attachments.push(a);
      renderAtts();
      try {
        const r = await api('upload?name=' + encodeURIComponent(f.name), f, true);
        a.upload = r.upload;
        delete a.uploading;
      } catch (e) {
        st.attachments.splice(st.attachments.indexOf(a), 1);
        fail(e);
      }
      renderAtts();
      changed();
    }
  };

  for (const inp of [to, cc, bcc]) suggest(inp, changed);
  for (const inp of [subject, text, fromSel]) inp.addEventListener('input', changed);
  fileIn.addEventListener('change', () => { upload([...fileIn.files]); fileIn.value = ''; });
  text.addEventListener('keydown', (ev) => { if (ev.key === 'Enter' && (ev.ctrlKey || ev.metaKey)) send(); });
  el.addEventListener('dragover', (ev) => { ev.preventDefault(); });
  el.addEventListener('drop', (ev) => { ev.preventDefault(); upload([...ev.dataTransfer.files]); });

  el.replaceChildren(
    h('div.c-top', { onclick: (ev) => { if (ev.target.closest('button')) return; el.classList.toggle('min'); } },
      title,
      iconBtn('min', 'Minimise', () => el.classList.toggle('min')),
      iconBtn('close', 'Save and close', () => close(true))),
    h('div.c-body',
      S.addresses.length > 1 ? h('div.c-field', h('label', 'From'), fromSel) : null,
      h('div.c-field', h('label', 'To'), to,
        h('button.link', { type: 'button', onclick: (ev) => { ccRow.hidden = false; ev.target.remove(); cc.focus(); } }, 'Cc'),
        h('button.link', { type: 'button', onclick: (ev) => { bccRow.hidden = false; ev.target.remove(); bcc.focus(); } }, 'Bcc')),
      ccRow, bccRow,
      h('div.c-field', h('label', 'Subject'), subject),
      text, attsEl,
      h('div.c-foot', sendBtn,
        iconBtn('clip', 'Attach files', () => fileIn.click()),
        iconBtn('folder', 'Attach from Files', async () => {
          const files = await pickFiles();
          if (!files || !files.length) return;
          for (const f of files) {
            if (!st.attachments.some((a) => a.file === f.path)) st.attachments.push({ file: f.path, name: f.name, size: f.size });
          }
          renderAtts();
          changed();
        }),
        fileIn, status,
        iconBtn('trash', 'Discard', discard))),
  );
  el.classList.remove('min');
  el.hidden = false;
  renderAtts();
  C = { close, get dirty() { return st.dirty; } };
  if (!S.canSend) status.textContent = 'Only addresses @' + S.domain + ' can be reached (no outgoing server).';
  const focus = init.focus === 'text' ? text : (init.focus === 'to' || !to.value ? to : text);
  focus.focus();
  if (focus === text) text.setSelectionRange(0, 0);
}

// Address suggestions below an input (previous correspondents).
function suggest(input, changed) {
  let box = null, items = [], idx = -1, timer = 0;
  const close = () => { if (box) box.remove(); box = null; idx = -1; };
  const current = () => {
    const v = input.value, start = v.lastIndexOf(',', input.selectionStart - 1) + 1;
    return { start, word: v.slice(start, input.selectionStart).trim() };
  };
  const pick = (a) => {
    const v = input.value, { start } = current();
    let end = v.indexOf(',', input.selectionStart);
    if (end < 0) end = v.length;
    input.value = (v.slice(0, start) + (start ? ' ' : '') + addrText(a) + ', ' + v.slice(end + 1).trimStart()).trimStart();
    close();
    input.focus();
    changed();
  };
  const show = () => {
    close();
    if (!items.length) return;
    box = h('div.suggest', items.map((a, i) => h('button' + (i === idx ? '.on' : ''), { type: 'button', onmousedown: (ev) => { ev.preventDefault(); pick(a); } },
      a.name || a.email, a.name ? h('small', ' ' + a.email) : null)));
    const r = input.getBoundingClientRect();
    box.style.left = r.left + 'px';
    box.style.top = r.bottom + 2 + 'px';
    document.body.append(box);
  };
  input.addEventListener('input', () => {
    changed();
    clearTimeout(timer);
    const { word } = current();
    if (word.length < 2) { items = []; close(); return; }
    timer = setTimeout(async () => {
      items = await api('suggest?q=' + encodeURIComponent(word)).catch(() => []);
      idx = -1;
      show();
    }, 150);
  });
  input.addEventListener('keydown', (ev) => {
    if (!box) return;
    if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
      ev.preventDefault();
      idx = (idx + (ev.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
      show();
    } else if ((ev.key === 'Enter' || ev.key === 'Tab') && idx >= 0) {
      ev.preventDefault();
      pick(items[idx]);
    } else if (ev.key === 'Escape') close();
  });
  input.addEventListener('blur', () => setTimeout(close, 100));
}

// --- dialogs ---

function dialog(title, body, buttons) {
  return new Promise((resolve) => {
    const d = $('dialog');
    const done = (v) => { d.close(); resolve(v); };
    d.replaceChildren(
      h('div.dlg-head', h('h2', title), iconBtn('close', 'Close', () => done(null))),
      h('div.dlg-body', body),
      buttons ? h('div.dlg-foot', buttons.map(([label, value, cls]) =>
        h('button.btn' + (cls ? '.' + cls : ''), { type: 'button', onclick: () => done(typeof value === 'function' ? value() : value) }, label))) : null);
    d.onclose = () => resolve(null);
    d.showModal();
    d._done = done;
  });
}
const confirmDlg = (msg, ok) => dialog('Please confirm', h('p', msg), [['Cancel', false], [ok, true, 'primary']]);

function prompt(title, label) {
  const inp = h('input', { type: 'text', 'aria-label': label, placeholder: label });
  const p = dialog(title, inp, [['Cancel', null], ['OK', () => inp.value.trim(), 'primary']]);
  inp.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') $('dialog')._done(inp.value.trim()); });
  inp.focus();
  return p;
}

function pickBox() {
  const list = h('ul.files', S.boxes.filter((b) => b.special !== 'drafts' && b.special !== 'sent').map((b) =>
    h('li', h('button', { type: 'button', onclick: () => $('dialog')._done(b.id) }, boxIcon(b), boxLabel(b)))));
  return dialog('Move to', list);
}

// Browse Files: pick a folder (dirs only) or a file.
function browseFiles(title, wantDir) {
  return new Promise((resolve) => {
    let path = '/';
    const picked = new Map(); // path -> entry (several files can be picked, also from different folders)
    const body = h('div');
    const count = h('span.muted');
    const showCount = () => { count.textContent = picked.size ? `${picked.size} selected` : ''; };
    const load = async () => {
      let r;
      try { r = await api('browse?path=' + encodeURIComponent(path)); } catch (e) { fail(e); return; }
      const parts = path.split('/').filter(Boolean);
      body.replaceChildren(
        h('div.crumbs', h('button.link', { type: 'button', onclick: () => { path = '/'; load(); } }, 'Files'),
          parts.map((p, i) => [' / ', h('button.link', { type: 'button', onclick: () => { path = '/' + parts.slice(0, i + 1).join('/'); load(); } }, p)])),
        h('ul.files', r.entries.filter((e) => e.dir || !wantDir).map((e) => {
          if (e.dir) {
            return h('li', h('button', { type: 'button', onclick: () => { path = e.path; load(); } }, icon('folder'), e.name));
          }
          const cb = h('input', { type: 'checkbox', tabindex: '-1', 'aria-hidden': 'true' });
          cb.checked = picked.has(e.path);
          return h('li', h('button', { type: 'button', 'aria-pressed': String(cb.checked), onclick: (ev) => {
            if (picked.has(e.path)) picked.delete(e.path); else picked.set(e.path, e);
            cb.checked = picked.has(e.path);
            ev.currentTarget.setAttribute('aria-pressed', String(cb.checked));
            showCount();
          } }, cb, icon('file'), e.name, h('small.sz', ' ' + fmtSize(e.size))));
        })), count);
      showCount();
    };
    load();
    dialog(title, body, wantDir ? [['Cancel', null], ['Save here', () => path, 'primary']]
      : [['Cancel', null], ['Attach', () => [...picked.values()], 'primary']]).then(resolve);
  });
}
const pickFolder = () => browseFiles('Save to Files', true);
const pickFiles = () => browseFiles('Attach from Files', false);

// --- invitations ---

function inviteLabel(method) {
  return { REQUEST: 'Invitation', REPLY: 'Answer to an invitation', CANCEL: 'Cancelled event' }[method] || 'Calendar';
}

const ANSWERS = { ACCEPTED: 'accepted', DECLINED: 'declined', TENTATIVE: 'maybe', 'NEEDS-ACTION': 'not answered yet', DELEGATED: 'delegated' };
const MARKS = { ACCEPTED: '✓', DECLINED: '✗', TENTATIVE: '~' };

function inviteWhen(inv) {
  if (!inv.start) return '';
  const s = new Date(inv.start * 1000), e = new Date(inv.end * 1000);
  if (inv.allDay) {
    const o = { timeZone: 'UTC', weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' };
    const last = new Date(e.getTime() - 86400000);
    return s.toLocaleDateString([], o) + (last > s ? ' – ' + last.toLocaleDateString([], o) : '') + ' (all day)';
  }
  const day = { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' }, tm = { hour: '2-digit', minute: '2-digit' };
  const same = s.toDateString() === e.toDateString();
  return s.toLocaleDateString([], day) + ', ' + s.toLocaleTimeString([], tm) + ' – ' +
    (same ? '' : e.toLocaleDateString([], day) + ', ') + e.toLocaleTimeString([], tm);
}

function inviteCard(t) {
  const card = h('div.invite', h('div.inv-loading', 'Loading the invitation…'));
  api('invite?id=' + t.id).then((inv) => renderInvite(card, t, inv)).catch((e) => {
    card.replaceChildren(h('div.notice', e.message));
  });
  return card;
}

function renderInvite(card, t, inv) {
  const who = (a) => a.name || a.email;
  const rows = [];
  const title = h('div.inv-title', icon('calendar'), h('b', inv.summary || '(no title)'),
    inv.recurring ? h('span.badge', 'repeats') : null, inv.occurrence ? h('span.badge', 'one occurrence') : null);
  rows.push(title);
  const when = inviteWhen(inv);
  if (when) rows.push(h('div.inv-line', h('span.k', 'When'), when));
  if (inv.location) rows.push(h('div.inv-line', h('span.k', 'Where'), inv.location));
  if (inv.organizer && inv.organizer.email) rows.push(h('div.inv-line', h('span.k', 'Organizer'), who(inv.organizer)));
  const guests = (inv.attendees || []).filter((a) => !inv.organizer || a.email !== inv.organizer.email);
  if (guests.length) {
    rows.push(h('div.inv-line', h('span.k', 'Guests'), h('span.inv-guests', guests.map((a) =>
      h('span.g.g-' + a.status, { title: ANSWERS[a.status] || a.status }, h('span.gi', MARKS[a.status] || '?'), who(a) + (mine(a.email) ? ' (you)' : ''))))));
  }
  if (inv.conflicts && inv.conflicts.length && inv.state !== 'cancelled') {
    rows.push(h('div.inv-line.warn', h('span.k', 'Overlaps'), inv.conflicts.join(', ')));
  }
  const notes = [];
  if (!inv.trusted) {
    notes.push(inv.method === 'REPLY'
      ? 'This answer does not come from the guest\'s own address, so it was not recorded.'
      : 'This message does not come from the organizer\'s address, so your calendar was not changed automatically.');
  }
  if (inv.state === 'outdated') notes.push('There is a newer version of this invitation in your calendar.');
  if (inv.state === 'cancelled' || inv.method === 'CANCEL') notes.push('This event was cancelled.');
  if (inv.method === 'REPLY' && inv.replier) notes.push(`${who(inv.replier)} ${ANSWERS[inv.replier.status] === 'maybe' ? 'answered maybe' : 'has ' + (ANSWERS[inv.replier.status] || 'answered')}.`);
  if (inv.state === 'missing' && inv.method !== 'REQUEST') notes.push('The event is not in your calendar.');
  for (const n of notes) rows.push(h('div.inv-note', n));
  const actions = h('div.inv-actions');
  if ((inv.method === 'REQUEST' || inv.method === 'ADD') && inv.state !== 'cancelled' && inv.state !== 'outdated' && inv.myAddress) {
    actions.append(h('span.muted', 'Going?'));
    for (const [st, label] of [['ACCEPTED', 'Yes'], ['TENTATIVE', 'Maybe'], ['DECLINED', 'No']]) {
      actions.append(h('button.btn' + (inv.myStatus === st ? '.primary' : ''), { type: 'button', 'aria-pressed': String(inv.myStatus === st), onclick: async (ev) => {
        ev.currentTarget.disabled = true;
        try {
          const r = await api('rsvp', { id: t.id, status: st });
          renderInvite(card, t, r);
          toast(st === 'ACCEPTED' ? 'Accepted. The organizer is told.' : st === 'DECLINED' ? 'Declined. The organizer is told.' : 'Answered maybe. The organizer is told.');
        } catch (e) { fail(e); ev.currentTarget.disabled = false; }
      } }, label));
    }
  } else if (inv.method === 'REQUEST' && !inv.myAddress && inv.state !== 'cancelled') {
    actions.append(h('span.muted', 'You are not on the guest list (maybe it was forwarded to you).'));
  }
  if (inv.eventUrl) actions.append(h('a.btn', { href: inv.eventUrl }, icon('calendar'), 'Open in Calendar'));
  if (actions.childNodes.length) rows.push(actions);
  card.className = 'invite' + (inv.state === 'cancelled' || inv.method === 'CANCEL' ? ' cancelled' : '');
  card.replaceChildren(...rows);
}

async function showSetup() {
  const body = h('div', h('p', 'Checking DNS…'));
  dialog('Mail setup for ' + S.domain, body, [['Close', null]]);
  try {
    const checks = await api('check');
    body.replaceChildren(
      h('p', 'These DNS records make mail for ', h('b', S.domain), ' reach this server and keep your mail out of spam folders.'),
      h('ul.checks', checks.map((c) => h('li',
        h('span.st.' + c.status, c.status), ' ', h('b', c.name),
        c.found ? h('div.hint', 'Found: ' + c.found) : null,
        c.record && c.status !== 'ok' ? h('code', c.record) : null,
        c.hint ? h('div.hint', c.hint) : null))));
  } catch (e) { body.replaceChildren(h('p', e.message)); }
}

// --- mail programs (IMAP) ---

async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    toast('Copied');
  } catch {
    toast('Select the text and copy it');
  }
}

// kv is one setting to type into a mail program, with a copy button.
const kv = (label, value, hint) => h('div.kv',
  h('span.k', label),
  h('span.v', h('code', String(value)), iconBtn('copy', 'Copy ' + label.toLowerCase(), () => copyText(String(value)))),
  hint ? h('span.hint', hint) : null);

function showIMAP() {
  const i = S.imap;
  const result = h('div');
  const nameIn = h('input', { type: 'text', maxlength: 100, placeholder: 'e.g. Thunderbird on my laptop', 'aria-label': 'Device name' });
  const pwIn = h('input', { type: 'password', autocomplete: 'current-password', placeholder: 'Your current password', 'aria-label': 'Current password' });
  const create = async () => {
    try {
      const r = await api('apppassword', { name: nameIn.value.trim() || 'Mail program', password: pwIn.value });
      pwIn.value = '';
      result.replaceChildren(h('div.apppw',
        h('p', h('b', 'Your app password'), ' — enter it as the password in the mail app. It is shown only now:'),
        kv('App password', r.password)));
      form.hidden = true;
    } catch (e) { fail(e); }
  };
  pwIn.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') create(); });
  const form = h('div.apppw-form', nameIn, pwIn, h('button.btn.primary', { type: 'button', onclick: create }, 'Create app password'));
  const body = h('div.imap',
    h('p', i.smtp ? 'Read and send your mail with Thunderbird, Apple Mail, Outlook or your phone\'s mail app. Add a new mail account, choose '
      : 'Read and organise your mail in Thunderbird, Apple Mail, Outlook or your phone\'s mail app. Add a new mail account, choose ',
      h('b', 'manual setup'), ' and ', h('b', 'IMAP'), ', and enter:'),
    h('h3', 'Incoming mail (IMAP)'),
    kv('Server', i.host),
    kv('Port', i.port),
    kv('Security', i.security, 'Also called "SSL" or "TLS". Do not choose "none".'),
    kv('User name', i.username, `${i.email} works too.`),
    kv('Email address', i.email),
    h('h3', 'Password'),
    i.twoFactor
      ? h('p', 'Two-factor authentication is on for your account, so mail apps need an ', h('b', 'app password'), ' instead of your normal password. Create one here (one per device):')
      : h('p', 'Your normal password works. Safer: give each device its own ', h('b', 'app password'),
        ' — if you lose the device, you log out just that one without changing your password.'),
    form, result,
    h('p.hint', 'You can see and revoke app passwords under ', h('a', { href: i.devices }, 'your account → Devices'), '.'),
    ...(i.smtp ? [
      h('h3', 'Outgoing mail (SMTP)'),
      kv('Server', i.smtp.host),
      kv('Port', i.smtp.port),
      kv('Security', i.smtp.security),
      kv('User name', i.username),
      h('p.hint', 'Password: the same as for incoming mail. Turn on "authentication" (normal password) if the app asks.'),
      i.smtp.remote ? null : h('p.hint', 'This server can only send to addresses @' + S.domain + ' for now.'),
    ] : [
      h('h3', 'Sending mail'),
      h('p', 'Sending from other mail apps is not set up on this server. Write new mail here in the web app; everything you send shows up in the Sent folder on all your devices.'),
    ]));
  dialog('Use your mail in other apps', body, [['Done', null]]);
  nameIn.focus();
}

// --- junk filter settings ---

async function showJunk() {
  let info;
  try { info = await api('junk'); } catch (e) { fail(e); return; }
  const body = h('div.junkdlg');
  const input = h('input', { type: 'text', placeholder: 'name@example.com or example.com', 'aria-label': 'Address or domain', autocapitalize: 'none' });
  const apply = async (pattern, action) => {
    try {
      info = await api('junk', { pattern, action });
      input.value = '';
      render();
    } catch (e) { fail(e); }
  };
  const list = (action, title, empty) => {
    const rules = info.rules.filter((r) => r.action === action);
    return [h('h3', title), rules.length
      ? h('ul.rules', rules.map((r) => h('li', h('span', r.pattern.includes('@') ? r.pattern : 'everyone at ' + r.pattern),
        iconBtn('close', 'Remove ' + r.pattern, () => apply(r.pattern, '')))))
      : h('p.hint', empty)];
  };
  const render = () => {
    const learned = info.spam + info.ham;
    body.replaceChildren(...[
      h('p', 'Incoming mail gets a spam score from sender checks (SPF, DKIM, DMARC), block lists and your own lists below. From ',
        h('b', String(info.threshold)), ' points it goes to Junk. Open a message and choose "Spam check" to see its points.'),
      h('h3', 'Learning'),
      h('p', 'Moving mail into Junk (here or in a mail app) teaches the filter what you consider spam; moving it out teaches it what good mail looks like. ',
        learned ? `It learned from ${info.spam} spam and ${info.ham} good messages` : 'It has not learned anything yet',
        info.active ? ' and is in use.' : `; it starts working after ${info.needed} of each.`),
      learned ? h('button.btn', { type: 'button', onclick: async () => {
        if (await confirmDlg('Forget everything the junk filter learned from your moves?', 'Reset')) {
          try { info = await api('junk', { reset: true }); render(); } catch (e) { fail(e); }
        }
      } }, 'Reset what it learned') : null,
      h('p.hint', 'Mail from people in your contacts and people you wrote to is not treated as spam, as long as the sender can be confirmed.'),
      info.greylist ? h('p.hint', 'Mail from servers this server has not seen before can arrive a few minutes late (greylisting): most spam senders never try a second time.') : null,
      ...list('block', 'Blocked senders', 'None. Use "Block sender" below a message, or add one here.'),
      ...list('allow', 'Allowed senders', 'None. Use "Not spam" → "Always allow" in Junk, or add one here.'),
      h('div.addrule', input,
        h('button.btn', { type: 'button', onclick: () => input.value.trim() && apply(input.value.trim(), 'block') }, 'Block'),
        h('button.btn', { type: 'button', onclick: () => input.value.trim() && apply(input.value.trim(), 'allow') }, 'Allow')),
    ].filter(Boolean));
  };
  render();
  dialog('Junk filter', body, [['Done', null]]);
}

async function checkOutbox() {
  const list = await api('outbox').catch(() => []);
  const btn = $('outbox-btn');
  btn.hidden = !list.length;
  btn.textContent = list.length === 1 ? '1 message waiting to be sent' : `${list.length} messages waiting to be sent`;
  btn.onclick = () => dialog('Waiting to be sent', h('ul.checks', list.map((o) => h('li',
    h('b', o.subject || '(no subject)'), h('div.hint', 'To ' + o.to.join(', ')),
    o.error ? h('div.hint', `Last attempt: ${o.error}`) : h('div.hint', 'Sending…'),
    h('div.hint', 'Next try: ' + fmtFull(o.nextTry))))), [['Close', null]]);
}

// --- routing, live updates, keys ---

function route() {
  const parts = location.hash.replace(/^#/, '').split('/');
  $('app').classList.remove('menu');
  if (parts[0] === 'compose') { // "Mail" on the dashboard
    history.replaceState(null, '', location.pathname);
    route();
    openCompose();
    return;
  }
  if (parts[0] === 'box' && parts[1] === 'search') {
    S.query = decodeURIComponent(parts[2] || '');
    $('search').value = S.query;
    renderBoxes();
    loadList().then(() => { if (parts[3]) openMessage(Number(parts[3])); else closeReader(); });
    return;
  }
  let id = parts[0] === 'box' ? Number(parts[1]) : 0;
  if (!S.boxById.has(id)) id = special('inbox').id;
  const changedBox = id !== S.box || S.query;
  S.box = id;
  S.query = '';
  $('search').value = '';
  renderBoxes();
  const open = Number(parts[2] || 0);
  const after = () => { if (open) openMessage(open); else closeReader(); };
  if (changedBox || !S.messages.length) loadList().then(after); else after();
}

let refreshTimer = 0;
function refreshSoon() {
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(() => {
    loadBoxes();
    if (!S.selected.size) loadList();
  }, 300);
}

function connect() {
  const es = new EventSource('api/events');
  es.addEventListener('added', (ev) => {
    const m = JSON.parse(ev.data);
    const b = S.boxById.get(m.mailbox);
    if (b && b.special === 'inbox' && !m.seen && document.hidden && window.Notification?.permission === 'granted') {
      new Notification(addrShort(m.from), { body: m.subject, tag: 'mail-' + m.id });
    }
    refreshSoon();
  });
  for (const name of ['changed', 'moved', 'removed', 'mailboxes']) es.addEventListener(name, refreshSoon);
  es.addEventListener('outbox', checkOutbox);
  es.addEventListener('hello', () => { if (S.ready) refreshSoon(); });
  es.onerror = () => {
    if (es.readyState === EventSource.CLOSED) setTimeout(connect, 5000);
  };
}

function keys(ev) {
  if (ev.target.closest('input, textarea, select, [contenteditable], dialog') || ev.ctrlKey || ev.metaKey || ev.altKey) return;
  const idx = S.messages.findIndex((m) => m.id === S.open);
  const go = (i) => { const m = S.messages[i]; if (m) openMessage(m.id); };
  const last = S.view && S.view.thread[S.view.thread.length - 1];
  switch (ev.key) {
    case 'c': openCompose(); break;
    case '/': $('search').focus(); break;
    case 'j': go(idx + 1); break;
    case 'k': go(Math.max(idx - 1, 0)); break;
    case 'r': if (last) openCompose(replyTo(last, false)); break;
    case 'a': if (last) openCompose(replyTo(last, true)); break;
    case 'f': if (last) openCompose(forward(last)); break;
    case 'e': if (S.open) moveTo([S.open], special('archive').id); break;
    case '#': case 'Delete': if (S.open) del([S.open]); break;
    case 'Escape': if (S.open) closeReader(); break;
    default: return;
  }
  ev.preventDefault();
}

async function start() {
  let b;
  try {
    b = await api('bootstrap');
  } catch (e) {
    document.body.replaceChildren(h('p.none', e.message));
    return;
  }
  Object.assign(S, { me: b.me, csrf: b.csrf, addresses: b.addresses, domain: b.domain, canSend: b.canSend, maxSize: b.maxSize, server: b.server, imap: b.imap, junkScore: b.junkScore || 4 });
  S.boxes = b.mailboxes;
  S.boxById = new Map(S.boxes.map((x) => [x.id, x]));
  $('appnav').innerHTML = b.nav; // trusted: the server's app bar links
  $('nav-user').textContent = b.me.name;
  $('nav-av').textContent = (b.me.name || '?').trim().charAt(0).toUpperCase();
  $('logout-csrf').value = b.csrf;
  if (!S.addresses.length) {
    $('compose-btn').disabled = true;
    toast('Your account has no mail address on this server.');
  }
  $('compose-btn').addEventListener('click', () => { $('app').classList.remove('menu'); openCompose(); });
  $('setup-btn').addEventListener('click', showSetup);
  $('junk-btn').addEventListener('click', () => { $('app').classList.remove('menu'); showJunk(); });
  if (S.imap && S.addresses.length) {
    $('imap-btn').hidden = false;
    $('imap-btn').addEventListener('click', () => { $('app').classList.remove('menu'); showIMAP(); });
  }
  $('menu-btn').addEventListener('click', () => $('app').classList.toggle('menu'));
  $('select-all').addEventListener('change', (ev) => {
    S.selected = ev.target.checked ? new Set(S.messages.map((m) => m.id)) : new Set();
    renderList();
  });
  $('search-form').addEventListener('submit', (ev) => {
    ev.preventDefault();
    const q = $('search').value.trim();
    location.hash = q ? '#box/search/' + encodeURIComponent(q) : '#box/' + (S.box || special('inbox').id);
  });
  $('search').addEventListener('search', () => { if (!$('search').value && S.query) location.hash = '#box/' + special('inbox').id; });
  document.addEventListener('keydown', keys);
  document.addEventListener('click', (ev) => {
    if ($('app').classList.contains('menu') && !ev.target.closest('.side, #menu-btn')) $('app').classList.remove('menu');
  });
  window.addEventListener('hashchange', route);
  window.addEventListener('beforeunload', (ev) => { if (C && C.dirty) { ev.preventDefault(); C.close(true); } });
  // Ask once for desktop notifications, on the first click.
  if (window.Notification && Notification.permission === 'default') {
    document.addEventListener('click', () => Notification.requestPermission().catch(() => {}), { once: true });
  }
  route();
  connect();
  checkOutbox();
  S.ready = true;
}

start();
