// Campfire chat: rooms, direct messages, presence, mentions and push
// notifications. Data comes from api/ (JSON) and one Server-Sent Events
// stream per tab.
import { render, mentionsMe } from './md.mjs';
import { h, $, put, svg, icons, avatar, fmtTime, fmtFull, fmtDay, dayKey, toast, menu, dialog, copyText } from './ui.mjs';
import { createHuddle } from './huddle.mjs';
import { play, soundsOn, setSounds, unlockSounds } from './sounds.mjs';

const S = {
  me: null, csrf: '', server: '', canInvite: false, vapidKey: '', email: null, nav: '', account: '', logout: '',
  users: new Map(),     // id -> user
  byName: new Map(),    // lower-case user name -> user
  presence: new Map(),  // id -> online | away
  rooms: new Map(),     // id -> room
  msgs: new Map(),      // room id -> {list, more, loaded, loading}
  typing: new Map(),    // room id -> Map(user id -> expiry)
  marker: new Map(),    // room id -> last read when the room was opened (for the "New" line)
  drafts: new Map(),
  current: 0,
  client: Math.random().toString(36).slice(2, 12) + Date.now().toString(36),
  active: false,
  lastInput: Date.now(),
  es: null, connected: false, firstHello: true,
  huddles: new Map(),   // room id -> {room, since, participants: [{user, muted}]}
  huddleOn: false, iceServers: [],
  showHidden: false,    // list rooms whose notification level is "invisible"
};
let pendingSeq = 0;
const huddle = createHuddle({
  api, client: S.client, me: () => S.me.id, iceServers: () => S.iceServers, toast,
  changed: () => { renderHuddle(); renderSide(); renderStage(); },
});
const coarse = matchMedia('(pointer: coarse)').matches;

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
  let data = {};
  try { data = await res.json(); } catch { /* empty */ }
  if (!res.ok) throw new APIError(data.error || 'Something went wrong.', res.status);
  return data;
}

const fail = (e) => toast(e.message || String(e));

// --- start ---

async function boot() {
  if ('serviceWorker' in navigator) {
    navigator.serviceWorker.register('sw.js', { updateViaCache: 'none' }).then((reg) => { S.swReg = reg; }).catch(() => {});
    navigator.serviceWorker.addEventListener('message', (e) => {
      if (e.data && e.data.type === 'open') {
        const m = /#room=(\d+)/.exec(e.data.url || '');
        if (m) openRoom(+m[1]);
      }
    });
  }
  try {
    await loadBootstrap();
  } catch (e) {
    $('empty').hidden = false;
    $('empty').querySelector('p').textContent = e.message;
    return;
  }
  wireUI();
  unlockSounds();
  connect();
  trackActivity();
  syncPush();
  const fromHash = roomFromHash();
  let start = fromHash;
  if (!start) {
    try { start = +localStorage.getItem('chat.room') || 0; } catch { /* private mode */ }
  }
  if (!S.rooms.has(start)) start = [...S.rooms.values()].find((r) => r.kind === 'open')?.id || 0;
  if (start) openRoom(start, { show: !!fromHash || !coarse });
  else $('empty').hidden = false;
}

async function loadBootstrap() {
  const d = await api('bootstrap');
  S.me = d.me; S.csrf = d.csrf; S.server = d.server; S.canInvite = d.canInvite; S.vapidKey = d.vapidKey; S.email = d.email;
  S.nav = d.nav; S.account = d.account; S.logout = d.logout;
  S.huddleOn = d.huddleOn; S.iceServers = d.iceServers || [];
  checkVersion(d.version);
  S.huddles = new Map((d.huddles || []).map((x) => [x.room, x]));
  S.users.clear(); S.byName.clear();
  for (const u of d.users) addUser(u);
  S.presence = new Map(Object.entries(d.presence || {}).map(([k, v]) => [+k, v]));
  const seen = new Set();
  for (const r of d.rooms) {
    seen.add(r.id);
    S.rooms.set(r.id, r);
  }
  for (const id of [...S.rooms.keys()]) if (!seen.has(id)) dropRoom(id);
  renderSide();
  renderMe();
  if (S.current) renderHead();
  renderHuddle();
}

function addUser(u) {
  const old = S.users.get(u.id);
  if (old) S.byName.delete(old.username.toLowerCase());
  S.users.set(u.id, u);
  S.byName.set(u.username.toLowerCase(), u);
  if (S.me && u.id === S.me.id) S.me = u;
}

const userOf = (id) => S.users.get(id);
const nameOf = (id, fallback) => (userOf(id) || {}).name || fallback || 'Former member';

// --- live events ---

function connect() {
  if (S.es) S.es.close();
  const es = new EventSource(`api/events?client=${S.client}&active=${S.active ? 1 : 0}`);
  S.es = es;
  let offlineTimer = setTimeout(() => { $('offline').hidden = false; }, 4000);
  es.addEventListener('hello', (e) => {
    clearTimeout(offlineTimer);
    $('offline').hidden = true;
    S.connected = true;
    const d = JSON.parse(e.data);
    S.presence = new Map(Object.entries(d.presence || {}).map(([k, v]) => [+k, v]));
    if (!S.firstHello) { resync(); huddle.resync(); }
    S.firstHello = false;
    renderSide();
    if (S.current) renderHead();
  });
  es.addEventListener('error', () => {
    S.connected = false;
    clearTimeout(offlineTimer);
    offlineTimer = setTimeout(() => { if (!S.connected) $('offline').hidden = false; }, 4000);
    if (es.readyState === EventSource.CLOSED) {
      // The browser gave up (e.g. the session expired): check and retry.
      setTimeout(async () => {
        try { await api('bootstrap'); connect(); } catch (err) { if (err.status !== 401) setTimeout(connect, 5000); }
      }, 3000);
    }
  });
  const on = (name, fn) => es.addEventListener(name, (e) => { try { fn(JSON.parse(e.data)); } catch (err) { console.error(name, err); } });
  on('message', onMessage);
  on('huddle', (d) => {
    if (d.participants.length) S.huddles.set(d.room, d); else S.huddles.delete(d.room);
    if (d.room === huddle.H.room) huddle.keepOnly(new Set(d.participants.map((p) => p.user)));
    renderHuddle();
    renderSide();
    renderStage();
    if (d.room === S.current) renderMessages(); // the Join button in the note
  });
  on('notify', (d) => {
    const r = S.rooms.get(d.room);
    if (r) { r.notify = d.level; renderSide(); if (r.id === S.current) renderHead(); }
  });
  on('huddle-offer', huddle.onOffer);
  on('huddle-ice', huddle.onIce);
  on('huddle-left', huddle.onLeft);
  on('message-edit', (m) => {
    const st = S.msgs.get(m.room);
    if (!st) return;
    const i = st.list.findIndex((x) => x.id === m.id);
    if (i >= 0) { st.list[i] = m; if (m.room === S.current) renderMessages(); }
  });
  on('message-delete', (d) => {
    const st = S.msgs.get(d.room);
    if (!st) return;
    st.list = st.list.filter((x) => x.id !== d.id);
    if (d.room === S.current) renderMessages();
  });
  on('typing', (d) => {
    if (d.user === S.me.id) return;
    if (!S.typing.has(d.room)) S.typing.set(d.room, new Map());
    S.typing.get(d.room).set(d.user, Date.now() + 5000);
    renderTyping();
    setTimeout(renderTyping, 5100);
  });
  on('presence', (d) => {
    if (d.state === 'offline') S.presence.delete(d.user); else S.presence.set(d.user, d.state);
    renderSide();
    if (S.current) renderHead();
    if (d.user === S.me.id) renderMe();
  });
  on('room', (r) => {
    const old = S.rooms.get(r.id);
    if (old) Object.assign(old, { name: r.name, topic: r.topic, kind: r.kind, members: r.members, creator: r.creator });
    else S.rooms.set(r.id, fresh(r));
    renderSide();
    if (r.id === S.current) renderHead();
  });
  on('room-removed', (d) => {
    dropRoom(d.id);
    if (d.id === S.current) {
      toast('You are no longer in that room.');
      S.current = 0;
      const first = [...S.rooms.values()].find((r) => r.kind === 'open');
      if (first) openRoom(first.id); else $('empty').hidden = false;
    }
    renderSide();
  });
  on('read', (d) => {
    const r = S.rooms.get(d.room);
    if (r && d.message > r.lastRead) {
      r.lastRead = d.message;
      recount(r);
      renderSide();
    }
  });
  on('user', (u) => {
    addUser(u);
    renderSide();
    if (S.current) { renderHead(); renderMessages(); }
    if (u.id === S.me.id) renderMe();
  });
  on('user-removed', (d) => {
    S.users.delete(d.id);
    renderSide();
  });
}

// fresh completes a room the server announced to everyone with the
// per-person fields.
function fresh(r) {
  return { ...r, lastRead: 0, unread: 0, mentioned: false, notify: r.notify || 'everything' };
}

const isSelf = (r) => r.kind === 'direct' && (r.members || []).length === 1;

function dropRoom(id) {
  S.rooms.delete(id);
  S.msgs.delete(id);
  S.typing.delete(id);
}

async function resync() {
  try {
    await loadBootstrap();
    for (const [id, st] of S.msgs) {
      if (!S.rooms.has(id)) continue;
      if (id !== S.current) { st.loaded = false; continue; }
      const last = st.list.filter((m) => !m.pending).at(-1);
      if (!last) { st.loaded = false; await loadRoom(id); continue; }
      const d = await api(`messages?room=${id}&after=${last.id}`);
      if (d.more) { st.loaded = false; await loadRoom(id); continue; }
      for (const m of d.messages) addMessage(m);
    }
    if (S.current) { renderMessages(); maybeRead(); }
  } catch (e) { fail(e); }
}

// recount estimates unread counts locally after reads/new messages.
function recount(r) {
  const st = S.msgs.get(r.id);
  if (!st || !st.loaded) {
    if (r.lastRead >= r.lastMessage) { r.unread = 0; r.mentioned = false; }
    return;
  }
  const unread = st.list.filter((m) => !m.pending && !m.kind && m.id > r.lastRead && m.user !== S.me.id);
  r.unread = unread.length;
  r.mentioned = r.kind === 'direct' ? unread.length > 0 : unread.some((m) => mentionsMe(m.body, S.me.username));
}

function addMessage(m) {
  const st = S.msgs.get(m.room);
  if (!st) return false;
  if (st.list.some((x) => x.id === m.id)) return false;
  if (m.client) {
    const i = st.list.findIndex((x) => x.pending && x.client === m.client);
    if (i >= 0) { st.list[i] = m; return true; }
  }
  st.list.push(m);
  st.list.sort((a, b) => (a.pending ? 1 : 0) - (b.pending ? 1 : 0) || a.id - b.id);
  return true;
}

function onMessage(m) {
  const r = S.rooms.get(m.room);
  if (!r) return;
  r.lastMessage = Math.max(r.lastMessage, m.id);
  r.lastAt = m.created;
  const typing = S.typing.get(m.room);
  if (typing) typing.delete(m.user);
  addMessage(m);
  if (m.user === S.me.id) {
    r.lastRead = Math.max(r.lastRead, m.id);
  } else if (!m.kind && !(m.room === S.current && isLooking())) {
    r.unread = (r.unread || 0) + 1;
    if (r.kind === 'direct' || mentionsMe(m.body, S.me.username)) r.mentioned = true;
  }
  soundFor(r, m);
  if (m.room === S.current) {
    renderMessages();
    renderTyping();
    maybeRead();
  }
  renderSide();
}

// soundFor plays the sound a new message calls for, by the room's
// notification level: every message for "everything", mentions for
// "mentions"; a huddle starting for "everything". Messages in the room you
// are looking at make no sound.
function soundFor(r, m) {
  if (m.user === S.me.id || isSelf(r)) return;
  if (m.kind === 'huddle') {
    let d = {};
    try { d = JSON.parse(m.body); } catch { /* not a note we know */ }
    if (!d.ended && r.notify === 'everything' && huddle.H.room !== r.id) play('huddle');
    return;
  }
  if (m.kind) return;
  if (m.room === S.current && reading()) return;
  // In the background with notifications on, the notification rings instead.
  if (document.visibilityState === 'hidden' && S.pushOn) return;
  if (r.notify === 'everything' || (r.notify === 'mentions' && mentionsMe(m.body, S.me.username))) play('message');
}

// --- updates ---
//
// Installed apps are mostly resumed, not reloaded, so they would keep
// running old code. The app compares its version with the server's on
// start, after reconnecting and when it comes back to the foreground, and
// reloads when nothing would get lost (otherwise it offers a button).

const VERSION = document.querySelector('meta[name="app-version"]')?.content || '';
let lastVersionCheck = Date.now();

function checkVersion(v) {
  if (!v || !VERSION || v === VERSION || S.updating) return;
  S.updating = true;
  if (S.swReg) S.swReg.update().catch(() => {});
  reloadWhenSafe();
}

function safeToReload() {
  const drafts = [...S.drafts.values()].some((t) => t && t.trim());
  return !huddle.H.room && !drafts && !$('input').value.trim() && !tray.items.length && !$('dlg').open;
}

function reloadWhenSafe() {
  if (safeToReload()) { location.reload(); return; }
  const bar = $('update-bar');
  put(bar, h('span', null, 'A new version of the chat is ready.'),
    h('button.btn.sm', { type: 'button', onclick: () => location.reload() }, 'Reload'));
  bar.hidden = false;
}

async function pollVersion() {
  if (Date.now() - lastVersionCheck < 60e3) return;
  lastVersionCheck = Date.now();
  try { checkVersion((await api('version')).version); } catch { /* next time */ }
  if (S.swReg) S.swReg.update().catch(() => {});
}

// --- activity and presence ---

function isLooking() {
  return document.visibilityState === 'visible' && atBottom();
}

// reading: the window has the focus and shows the newest messages.
const reading = () => isLooking() && document.hasFocus();

function trackActivity() {
  const bump = () => {
    S.lastInput = Date.now();
    if (!S.active) updateActive();
  };
  for (const ev of ['pointerdown', 'keydown', 'wheel', 'touchstart']) addEventListener(ev, bump, { passive: true });
  document.addEventListener('visibilitychange', () => {
    updateActive();
    if (document.visibilityState === 'visible') { maybeRead(); pollVersion(); }
    else if (S.updating && safeToReload()) location.reload(); // in the background: nobody notices
  });
  setInterval(pollVersion, 30 * 60e3);
  addEventListener('focus', updateActive);
  setInterval(updateActive, 30000);
  updateActive();
}

function updateActive() {
  const active = document.visibilityState === 'visible' && Date.now() - S.lastInput < 5 * 60e3;
  if (active === S.active) return;
  S.active = active;
  if (S.connected) api('presence', { client: S.client, active }).catch(() => {});
}

// --- sidebar ---

function roomTitle(r) {
  if (r.kind !== 'direct') return r.name;
  const others = (r.members || []).filter((id) => id !== S.me.id);
  if (!others.length) return S.me.name + ' (you)';
  return others.map((id) => nameOf(id)).join(', ');
}

function roomIcon(r) {
  if (r.kind === 'direct') {
    const others = (r.members || []).filter((id) => id !== S.me.id);
    const u = userOf(others[0]) || S.me;
    return avatar(u, 24, others.length === 1 ? S.presence.get(u.id) || 'offline' : null);
  }
  return h('span.ri', null, svg(r.kind === 'closed' ? icons.lock : icons.hash));
}

// badgeOf shows what a room's notification level asks for: a count for
// "everything", @ for mentions, nothing (just bold) otherwise.
function badgeOf(r) {
  if (!(r.unread > 0)) return null;
  if (r.notify === 'everything') {
    return h('span.badge' + (r.mentioned ? '.hot' : ''), { title: r.mentioned ? 'Mentions you' : 'Unread' },
      r.mentioned && r.kind !== 'direct' ? '@' : (r.unread > 99 ? '99+' : String(r.unread)));
  }
  if (r.notify === 'mentions' && r.mentioned) return h('span.badge.hot', { title: 'Mentions you' }, '@');
  return null;
}

// wants tells whether a room's unread messages call for attention.
const wants = (r) => r.unread > 0 && (r.notify === 'everything' || (r.notify === 'mentions' && r.mentioned));

function renderSide() {
  const rooms = [...S.rooms.values()];
  const latest = (a, b) => (b.lastAt || 0) - (a.lastAt || 0) || a.id - b.id;
  const hidden = (r) => r.notify === 'invisible' && r.id !== S.current;
  const named = rooms.filter((r) => r.kind !== 'direct').sort(latest);
  // Your own notes stay on top of the direct conversations.
  const direct = rooms.filter((r) => r.kind === 'direct').sort((a, b) => isSelf(b) - isSelf(a) || latest(a, b));
  const item = (r) => {
    const unread = r.unread > 0 && r.notify !== 'invisible';
    const call = S.huddles.get(r.id);
    return h('li', null, h('a' + (r.id === S.current ? '.on' : '') + (unread ? '.unread' : '') +
      (r.notify === 'nothing' || r.notify === 'invisible' ? '.quiet' : ''), {
      href: '#room=' + r.id,
      'aria-current': r.id === S.current ? 'page' : null,
      onclick: (e) => { e.preventDefault(); openRoom(r.id); },
    }, roomIcon(r), h('span.rn', null, roomTitle(r)),
    call ? h('span.live' + (huddle.H.room === r.id ? '.mine' : ''), { title: call.participants.length + ' in the huddle' },
      svg(icons.headphones), String(call.participants.length)) : null,
    r.notify === 'nothing' ? svg(icons.bellOff, 'quiet-icon') : null,
    badgeOf(r)));
  };
  const nHidden = named.filter(hidden).length;
  put($('room-list'), ...named.filter((r) => S.showHidden || !hidden(r)).map(item),
    nHidden ? h('li.hint', null, h('button.linkish', {
      onclick: () => { S.showHidden = !S.showHidden; renderSide(); },
    }, S.showHidden ? 'Hide invisible rooms' : `${nHidden} invisible ${nHidden === 1 ? 'room' : 'rooms'}…`)) : null);
  put($('dm-list'), ...direct.map(item));
  if (!direct.some((r) => !isSelf(r))) {
    $('dm-list').append(h('li.hint', null, h('button.linkish', { onclick: newDirectDialog }, 'Message someone…')));
  }
  // Title and app badge.
  const unreadRooms = rooms.filter(wants).length;
  const hot = rooms.filter((r) => wants(r) && r.mentioned).length;
  document.title = (unreadRooms ? `(${unreadRooms}) ` : '') + (S.current && S.rooms.get(S.current) ? roomTitle(S.rooms.get(S.current)) + ' – ' : '') + S.server;
  if (navigator.setAppBadge) {
    if (hot) navigator.setAppBadge(hot).catch(() => {}); else navigator.clearAppBadge().catch(() => {});
  }
}

function renderMe() {
  $('me-av').replaceWith(Object.assign(avatar(S.me, 30, S.active ? 'online' : (S.presence.get(S.me.id) || 'away')), { id: 'me-av' }));
  $('me-name').textContent = S.me.name;
  $('invite-btn').hidden = !S.canInvite;
  $('appnav').innerHTML = S.nav; // trusted: the server's app bar links
  $('nav-user').textContent = S.me.name;
  $('nav-av').textContent = (S.me.name || '?').trim().charAt(0).toUpperCase();
  $('logout-csrf').value = S.csrf;
}

// --- opening a room ---

function roomFromHash() {
  const m = /room=(\d+)/.exec(location.hash);
  return m ? +m[1] : 0;
}

async function openRoom(id, opt = {}) {
  const r = S.rooms.get(id);
  if (!r) { toast('That room does not exist or you are not in it.'); return; }
  if (S.current && S.current !== id) S.drafts.set(S.current, $('input').value);
  const changed = S.current !== id;
  S.current = id;
  if (location.hash !== '#room=' + id) history.replaceState(null, '', '#room=' + id);
  try { localStorage.setItem('chat.room', String(id)); } catch { /* private mode */ }
  if (opt.show !== false) $('app').dataset.view = 'chat';
  $('empty').hidden = true;
  if (changed) {
    S.marker.set(id, r.lastRead);
    $('input').value = S.drafts.get(id) || '';
    autosize();
    $('input').placeholder = 'Message ' + (r.kind === 'direct' ? roomTitle(r) : (r.kind === 'closed' ? '' : '#') + r.name);
  }
  renderHead();
  renderSide();
  renderTyping();
  renderTray();
  const st = S.msgs.get(id);
  if (!st || !st.loaded) {
    put($('msgs'), h('div.loading', null, 'Loading…'));
    put($('older'));
    await loadRoom(id);
    if (S.current !== id) return;
  }
  renderMessages();
  scrollToStart(id);
  maybeRead();
  if (!coarse || opt.focus) $('input').focus({ preventScroll: true });
}

async function loadRoom(id) {
  const st = S.msgs.get(id) || { list: [], more: false, loaded: false };
  S.msgs.set(id, st);
  if (st.loading) return st.loading;
  st.loading = (async () => {
    try {
      const d = await api('messages?room=' + id);
      const pending = st.list.filter((m) => m.pending);
      st.list = d.messages.concat(pending);
      st.more = d.more;
      st.loaded = true;
      const r = S.rooms.get(id);
      if (r) recount(r);
    } catch (e) {
      fail(e);
    } finally {
      st.loading = null;
    }
  })();
  return st.loading;
}

async function loadOlder() {
  const id = S.current;
  const st = S.msgs.get(id);
  if (!st || !st.more || st.loadingOlder) return;
  const first = st.list.find((m) => !m.pending);
  if (!first) return;
  st.loadingOlder = true;
  try {
    const d = await api(`messages?room=${id}&before=${first.id}`);
    const log = $('log');
    const fromBottom = log.scrollHeight - log.scrollTop;
    st.list = d.messages.concat(st.list);
    st.more = d.more;
    if (S.current === id) {
      renderMessages();
      log.scrollTop = log.scrollHeight - fromBottom;
    }
  } catch (e) { fail(e); } finally { st.loadingOlder = false; }
}

function scrollToStart(id) {
  const log = $('log');
  const line = $('msgs').querySelector('.new-line');
  if (line && S.marker.get(id) > 0) line.scrollIntoView({ block: 'center' });
  else log.scrollTop = log.scrollHeight;
}

function atBottom() {
  const log = $('log');
  return log.scrollHeight - log.scrollTop - log.clientHeight < 40;
}

let readTimer;
function maybeRead() {
  clearTimeout(readTimer);
  readTimer = setTimeout(() => {
    const r = S.rooms.get(S.current);
    if (!r || document.visibilityState !== 'visible' || !atBottom()) return;
    const st = S.msgs.get(r.id);
    const last = st && st.list.filter((m) => !m.pending).at(-1);
    if (!last || last.id <= r.lastRead && !r.unread) return;
    r.lastRead = Math.max(r.lastRead, last.id);
    r.unread = 0;
    r.mentioned = false;
    renderSide();
    api('read', { room: r.id, message: last.id }).catch(() => {});
  }, 400);
}

// --- room header ---

function participants(r) {
  if (r.kind === 'open') return [...S.users.values()];
  return (r.members || []).map(userOf).filter(Boolean);
}

function renderHead() {
  const r = S.rooms.get(S.current);
  if (!r) return;
  const name = $('room-name');
  put(name, r.kind === 'direct' ? '' : svg(r.kind === 'closed' ? icons.lock : icons.hash, 'hi'), roomTitle(r));
  const topic = r.kind === 'direct'
    ? participants(r).filter((u) => u.id !== S.me.id).map((u) => presenceText(u.id)).join(' · ')
    : r.topic;
  $('room-topic').textContent = topic || '';
  $('room-topic').hidden = !topic;
  const people = participants(r).sort((a, b) => rank(a) - rank(b));
  const shown = people.slice(0, 4);
  put($('room-people'), ...shown.map((u) => avatar(u, 26, S.presence.get(u.id) || 'offline')),
    people.length > shown.length ? h('span.more', null, '+' + (people.length - shown.length)) : null);
  $('room-people').title = people.length + (people.length === 1 ? ' person' : ' people');
  $('room-people').hidden = isSelf(r);
  const nb = $('notify-btn');
  nb.hidden = isSelf(r);
  const lv = NOTIFY[r.notify] || NOTIFY.everything;
  put(nb, svg(icons[lv.icon]));
  nb.title = 'Notifications: ' + lv.label;
  nb.setAttribute('aria-label', nb.title);
  nb.classList.toggle('off', r.notify === 'nothing' || r.notify === 'invisible');
  renderHuddle();
}

// --- notification levels (per person and room) ---

const NOTIFY = {
  everything: { label: 'All messages', icon: 'bellRing', hint: 'Every message and huddle, with sound' },
  mentions: { label: 'Only @mentions', icon: 'bell', hint: 'Muted, except when someone mentions you' },
  nothing: { label: 'Muted', icon: 'bellOff', hint: 'No notifications or sounds at all' },
  invisible: { label: 'Muted and hidden', icon: 'eyeOff', hint: 'Muted and hidden from the list' },
};

function notifyMenu(anchor) {
  const r = S.rooms.get(S.current);
  if (!r || isSelf(r)) return;
  const levels = r.kind === 'direct' ? ['everything', 'mentions', 'nothing'] : ['everything', 'mentions', 'nothing', 'invisible'];
  menu(anchor, levels.map((lv) => ({
    label: NOTIFY[lv].label, hint: NOTIFY[lv].hint, icon: NOTIFY[lv].icon, checked: r.notify === lv,
    onclick: () => setNotify(r, lv),
  })));
}

async function setNotify(r, level) {
  const before = r.notify;
  r.notify = level;
  renderSide(); renderHead();
  try {
    await api('rooms/notify', { room: r.id, level });
  } catch (e) {
    r.notify = before;
    renderSide(); renderHead();
    fail(e);
  }
}

// --- huddles ---

function names(ids) {
  const n = ids.map((id) => (id === S.me.id ? 'you' : nameOf(id).split(' ')[0]));
  if (n.length <= 2) return n.join(' and ');
  return `${n[0]}, ${n[1]} and ${n.length - 2} more`;
}

function huddleAvatar(p, size) {
  const u = userOf(p.user) || { username: '?', name: 'Former member' };
  const el = avatar(u, size);
  const wrap = h('span.hp' + (huddle.H.speaking.has(p.user) ? '.speaking' : '') + (p.muted ? '.muted' : ''),
    { title: u.name + (p.muted ? ' (muted)' : ''), dataset: { uid: p.user } }, el,
    p.muted ? h('span.mute-badge', null, svg(icons.micOff)) : null);
  return wrap;
}

function renderHuddle() {
  if (!S.me) return;
  const H = huddle.H;
  const r = S.rooms.get(S.current);
  const here = r && S.huddles.get(r.id);
  const inHere = r && H.room === r.id;
  // Header button.
  const btn = $('huddle-btn');
  btn.hidden = !S.huddleOn || !r || isSelf(r);
  btn.classList.toggle('live', !!here);
  btn.classList.toggle('in', !!inHere);
  btn.title = inHere ? 'Leave the huddle' : here ? 'Join the huddle' : 'Start a huddle';
  btn.setAttribute('aria-label', btn.title);
  // Banner in a room with a huddle you are not in.
  const banner = $('huddle-banner');
  if (here && !inHere) {
    banner.hidden = false;
    const ids = here.participants.map((p) => p.user);
    put(banner, h('span.hb-icon', null, svg(icons.headphones)),
      h('span.hb-faces', null, ...here.participants.slice(0, 5).map((p) => huddleAvatar(p, 26))),
      h('span.hb-text', null, `${names(ids)} ${ids.length === 1 && ids[0] !== S.me.id ? 'is' : 'are'} in a huddle`),
      h('button.btn.sm', { type: 'button', onclick: () => huddle.join(r.id) }, 'Join'));
  } else {
    banner.hidden = true;
  }
  // Bar while you are in a huddle.
  const bar = $('huddle-bar');
  if (!H.room) { bar.hidden = true; return; }
  const room = S.rooms.get(H.room);
  const st = S.huddles.get(H.room) || { participants: [{ user: S.me.id, muted: H.muted }] };
  bar.hidden = false;
  put(bar,
    h('button.hbar-room', { type: 'button', title: 'Go to the room', onclick: () => openRoom(H.room) },
      svg(icons.headphones),
      h('span', null, h('b', null, H.connecting ? 'Connecting…' : 'Huddle'), h('small', null, room ? roomTitle(room) : ''))),
    h('span.hbar-faces', null, ...st.participants.map((p) => huddleAvatar(p, 30))),
    h('span.hbar-sp'),
    H.screen ? h('span.hbar-sharing', null, 'You are sharing your screen') : null,
    huddle.canCamera() ? h('button.hbar-btn' + (H.camera ? '.on' : ''), {
      type: 'button', onclick: () => huddle.toggleCamera(),
      title: H.camera ? 'Turn the camera off' : 'Turn the camera on', 'aria-label': H.camera ? 'Turn the camera off' : 'Turn the camera on',
      'aria-pressed': H.camera ? 'true' : 'false', disabled: H.connecting,
    }, svg(H.camera ? icons.videoOff : icons.video)) : null,
    huddle.canShare() ? h('button.hbar-btn' + (H.screen ? '.on' : ''), {
      type: 'button', onclick: () => huddle.toggleScreen(),
      title: H.screen ? 'Stop sharing' : 'Share your screen', 'aria-label': H.screen ? 'Stop sharing' : 'Share your screen',
      'aria-pressed': H.screen ? 'true' : 'false', disabled: H.connecting,
    }, svg(H.screen ? icons.screenOff : icons.screen)) : null,
    h('button.hbar-btn' + (H.muted ? '.off' : ''), {
      type: 'button', onclick: () => huddle.toggleMute(),
      title: H.muted ? 'Unmute' : 'Mute', 'aria-label': H.muted ? 'Unmute' : 'Mute', 'aria-pressed': H.muted ? 'true' : 'false',
    }, svg(H.muted ? icons.micOff : icons.mic)),
    h('button.hbar-btn.leave', { type: 'button', title: 'Leave the huddle', 'aria-label': 'Leave the huddle', onclick: () => huddle.leave() },
      svg(icons.hangup)));
}

// renderStage shows the screens shared in your huddle above the messages,
// and the cameras (yours too) below them, or as a grid when nobody shares.
function renderStage() {
  const stage = $('stage');
  const H = huddle.H;
  const st = H.room && S.huddles.get(H.room);
  const sharing = st ? st.participants.filter((p) => p.screen && p.user !== S.me.id && H.videos.has(p.user)) : [];
  const cams = st ? st.participants.filter((p) => p.camera && (p.user === S.me.id ? H.selfView : H.cams.has(p.user))) : [];
  if (H.selfView && !cams.some((p) => p.user === S.me.id)) cams.unshift({ user: S.me.id });
  if (!sharing.length && !cams.length) {
    stage.hidden = true;
    put(stage);
    return;
  }
  stage.hidden = false;
  const camTiles = cams.map((p) => {
    const me = p.user === S.me.id;
    const video = me ? H.selfView : H.cams.get(p.user);
    const tile = video.closest('.cam') || h('div.cam', null, video);
    tile.classList.toggle('me', me);
    tile.classList.toggle('speaking', H.speaking.has(p.user));
    const part = st && st.participants.find((x) => x.user === p.user);
    put(tile, video, h('span.cam-name', null, me ? 'You' : nameOf(p.user), part && part.muted ? svg(icons.micOff) : null));
    if (video.paused) video.play().catch(() => {});
    return tile;
  });
  stage.classList.toggle('cams-only', !sharing.length);
  let strip = stage.querySelector(':scope > .cams');
  if (camTiles.length) {
    if (!strip) strip = h('div.cams');
    strip.classList.toggle('n2', camTiles.length === 2);
    strip.classList.toggle('n3', camTiles.length >= 3);
    if (camTiles.length !== strip.children.length || camTiles.some((t, i) => strip.children[i] !== t)) put(strip, ...camTiles);
  } else {
    strip = null;
  }
  const tiles = sharing.map((p) => {
    const video = H.videos.get(p.user);
    const tile = video.closest('.screen') || h('div.screen', null, video);
    put(tile, video,
      h('div.screen-bar', null, h('span', null, nameOf(p.user) + ' is sharing'),
        h('button.icon-btn.sm', {
          type: 'button', title: 'Full screen', 'aria-label': 'Full screen',
          onclick: () => (document.fullscreenElement ? document.exitFullscreen() : tile.requestFullscreen?.())?.catch?.(() => {}),
        }, svg(icons.expand))));
    if (video.paused) video.play().catch(() => {});
    return tile;
  });
  stage.classList.toggle('two', tiles.length > 1);
  if (strip) tiles.push(strip);
  // Keep the tiles that are already showing (no flicker of the video).
  if (tiles.length !== stage.children.length || tiles.some((t, i) => stage.children[i] !== t)) put(stage, ...tiles);
}

function toggleHuddle() {
  const r = S.rooms.get(S.current);
  if (!r) return;
  if (huddle.H.room === r.id) huddle.leave();
  else huddle.join(r.id);
}

function rank(u) {
  const p = S.presence.get(u.id);
  return p === 'online' ? 0 : p === 'away' ? 1 : 2;
}

function presenceText(id) {
  const p = S.presence.get(id);
  return p === 'online' ? 'Online' : p === 'away' ? 'Away' : 'Offline';
}

// --- messages ---

const ctx = () => ({ users: S.byName, me: S.me.username });

function renderMessages() {
  const r = S.rooms.get(S.current);
  const st = S.msgs.get(S.current);
  if (!r || !st) return;
  const log = $('log');
  const stick = atBottom();
  const top = log.scrollTop;
  const marker = S.marker.get(r.id) || 0;
  const out = [];
  let prev = null, markerShown = false;
  for (const m of st.list) {
    if (!prev || dayKey(prev.created) !== dayKey(m.created)) {
      out.push(h('div.day', null, h('span', null, fmtDay(m.created))));
      prev = null;
    }
    if (!markerShown && marker > 0 && !m.pending && m.id > marker && m.user !== S.me.id) {
      out.push(h('div.new-line', null, h('span', null, 'New')));
      markerShown = true;
      prev = null;
    }
    if (m.kind) {
      out.push(noteNode(m));
      prev = null;
      continue;
    }
    const cont = prev && prev.user === m.user && m.created - prev.created < 5 * 60e3 && !prev.failed;
    out.push(messageNode(m, cont));
    prev = m;
  }
  if (!st.list.length) {
    out.push(h('div.intro', null,
      h('div.intro-icon', null, r.kind === 'direct' ? avatar(participants(r).find((u) => u.id !== S.me.id) || S.me, 56) : svg(r.kind === 'closed' ? icons.lock : icons.hash)),
      h('h3', null, isSelf(r) ? 'Your notes' : r.kind === 'direct' ? roomTitle(r) : 'Welcome to ' + r.name),
      h('p', null, isSelf(r) ? 'Only you can see this. Keep notes, links and files here.'
        : r.kind === 'direct' ? 'This is the start of your conversation.' : (r.topic || 'This is the very beginning of the room. Say hello!'))));
  }
  put($('msgs'), ...out);
  put($('older'), st.more ? h('button.btn.ghost.sm', { onclick: loadOlder }, 'Load earlier messages') : null);
  if (stick) log.scrollTop = log.scrollHeight;
  else log.scrollTop = top;
}

function fmtDuration(ms) {
  const min = Math.round(ms / 60e3);
  if (min < 1) return 'less than a minute';
  if (min < 60) return min + (min === 1 ? ' minute' : ' minutes');
  const hrs = Math.floor(min / 60), rest = min % 60;
  return hrs + ' h' + (rest ? ' ' + rest + ' min' : '');
}

// noteNode shows a note of the server: a huddle started or ended.
function noteNode(m) {
  let d = {};
  try { d = JSON.parse(m.body); } catch { /* old or broken note */ }
  const time = h('time', { datetime: new Date(m.created).toISOString(), title: fmtFull(m.created) }, fmtTime(m.created));
  const who = (d.people || []).map((id) => (id === S.me.id ? 'you' : nameOf(id).split(' ')[0]));
  const withWhom = who.length ? ' · with ' + (who.length <= 3 ? who.join(', ') : `${who.slice(0, 3).join(', ')} and ${who.length - 3} more`) : '';
  let text, live = null;
  if (m.kind === 'huddle' && !d.ended) {
    text = `${m.user === S.me.id ? 'You' : nameOf(m.user, m.author)} started a huddle`;
    const now = S.huddles.get(m.room);
    if (now && now.since === d.since && huddle.H.room !== m.room) {
      live = h('button.btn.sm', { type: 'button', onclick: () => huddle.join(m.room) }, 'Join');
    } else if (now && now.since === d.since) {
      live = h('span.note-live', null, 'You are in it');
    }
  } else if (m.kind === 'huddle') {
    text = `${m.user === S.me.id ? 'You' : nameOf(m.user, m.author)} had a huddle · ${fmtDuration(d.ended - d.since)}${withWhom}`;
  } else if (m.kind === 'huddle-end') {
    text = `Huddle ended · ${fmtDuration(d.ended - d.since)}${withWhom}`;
  } else {
    text = m.body;
  }
  return h('div.note' + (m.kind === 'huddle' && !d.ended ? '.live' : ''), { dataset: { id: m.id } },
    h('span.note-icon', null, svg(icons.headphones)), h('span.note-text', null, text), time, live);
}

function messageNode(m, cont) {
  const u = userOf(m.user);
  const mine = m.user === S.me.id;
  const mention = !mine && (mentionsMe(m.body, S.me.username));
  const cls = 'div.msg' + (cont ? '.cont' : '') + (mine ? '.mine' : '') + (mention ? '.mention' : '') +
    (m.pending ? '.pending' : '') + (m.failed ? '.failed' : '');
  const time = h('time', { datetime: new Date(m.created).toISOString(), title: fmtFull(m.created) }, fmtTime(m.created));
  const body = h('div.body', { html: render(m.body, ctx()) });
  const node = h(cls, { dataset: { id: m.id } },
    h('div.gutter', null, cont ? time : avatar(u || { username: m.author, name: m.author }, 36, null)),
    h('div.content', null,
      cont ? null : h('div.meta', null, h('b.who', null, u ? u.name : m.author), time),
      body,
      m.files && m.files.length ? filesNode(m) : null,
      m.edited ? h('span.edited', { title: 'Edited ' + fmtFull(m.edited) }, '(edited)') : null,
      m.failed ? h('div.retry', null, 'Not sent. ',
        h('button.linkish', { onclick: () => retry(m) }, 'Try again'), ' · ',
        h('button.linkish', { onclick: () => discard(m) }, 'Discard')) : null));
  if (mine && !m.pending && !m.failed) {
    node.tabIndex = -1; // tap to show the actions on touch screens
    if (coarse) node.addEventListener('click', (e) => { if (!e.target.closest('a, button')) node.focus(); });
    node.append(h('div.actions', null,
      h('button.icon-btn.sm', { title: 'Edit', 'aria-label': 'Edit message', onclick: () => startEdit(m, node) }, svg(icons.edit)),
      h('button.icon-btn.sm', { title: 'Delete', 'aria-label': 'Delete message', onclick: () => removeMessage(m) }, svg(icons.trash))));
  }
  return node;
}

// --- files in messages ---

const fileURL = (a, opt = '') => `api/file?id=${a.id}${opt}`;

function fitBox(w, hgt, maxW, maxH) {
  if (!w || !hgt) return [maxW, maxH];
  const k = Math.min(1, maxW / w, maxH / hgt);
  return [Math.round(w * k), Math.round(hgt * k)];
}

function filesNode(m) {
  const imgs = m.files.filter((a) => /^image\/(png|jpeg|gif|webp)$/.test(a.mime));
  const other = m.files.filter((a) => !imgs.includes(a));
  return h('div.files', null,
    imgs.length ? h('div.pics' + (imgs.length > 1 ? '.grid' : ''), null, ...imgs.map((a) => {
      const [w, hh] = imgs.length > 1 ? [160, 160] : fitBox(a.width, a.height, 360, 280);
      const src = a.local || fileURL(a, '&preview=1');
      return h('a.pic', { href: a.local || fileURL(a), title: a.name, onclick: (e) => { if (!a.local) { e.preventDefault(); showPicture(a); } } },
        h('img', { src, alt: a.name, width: w, height: hh, loading: 'lazy', decoding: 'async' }));
    })) : null,
    ...other.map((a) => h('a.file', { href: a.local ? null : fileURL(a, '&dl=1'), download: a.name },
      h('span.file-icon', null, svg(icons.doc), h('small', null, ext(a.name))),
      h('span.file-meta', null, h('b', null, a.name), h('small', null, humanSize(a.size))),
      a.local ? null : svg(icons.install, 'dl'))));
}

function ext(name) {
  const m = /\.([a-z0-9]{1,5})$/i.exec(name);
  return m ? m[1].toUpperCase() : '';
}

function humanSize(n) {
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return Math.round(n / 1024) + ' KB';
  return (n / 1024 / 1024).toFixed(n < 10 * 1024 * 1024 ? 1 : 0) + ' MB';
}

function showPicture(a) {
  dialog(a.name,
    h('a.lightbox', { href: fileURL(a), target: '_blank', rel: 'noopener' }, h('img', { src: fileURL(a), alt: a.name })),
    h('div.row', null, h('a.btn.ghost', { href: fileURL(a, '&dl=1'), download: a.name }, svg(icons.install), 'Download')));
  $('dlg').classList.add('wide');
  $('dlg').addEventListener('close', () => $('dlg').classList.remove('wide'), { once: true });
}

// Attachments being prepared in the composer.
const tray = { items: [], seq: 0 };

function addFiles(list) {
  const r = S.rooms.get(S.current);
  if (!r) return;
  for (const f of list) {
    if (tray.items.length >= 10) { toast('At most 10 files per message.'); break; }
    if (f.size > 25 * 1024 * 1024) { toast(`${f.name} is larger than 25 MB.`); continue; }
    const it = { key: ++tray.seq, room: r.id, name: f.name || 'pasted.png', size: f.size, mime: f.type, progress: 0, file: f };
    if (/^image\//.test(f.type)) it.local = URL.createObjectURL(f);
    tray.items.push(it);
    uploadItem(it);
  }
  renderTray();
}

function uploadItem(it) {
  const xhr = new XMLHttpRequest();
  it.xhr = xhr;
  xhr.open('POST', `api/upload?room=${it.room}&name=${encodeURIComponent(it.name)}`);
  xhr.setRequestHeader('requesttoken', S.csrf);
  xhr.upload.onprogress = (e) => { if (e.lengthComputable) { it.progress = e.loaded / e.total; renderTray(); } };
  xhr.onload = () => {
    let d = {};
    try { d = JSON.parse(xhr.responseText); } catch { /* not JSON */ }
    if (xhr.status === 200) Object.assign(it, { id: d.id, mime: d.mime, width: d.width, height: d.height, progress: 1 });
    else it.error = d.error || 'Upload failed';
    renderTray();
  };
  xhr.onerror = () => { it.error = 'Upload failed'; renderTray(); };
  xhr.send(it.file);
}

async function shareFromFiles(path, name) {
  const r = S.rooms.get(S.current);
  if (!r) return;
  const it = { key: ++tray.seq, room: r.id, name, size: 0, progress: 0.5 };
  tray.items.push(it);
  renderTray();
  try {
    const d = await api('share', { room: r.id, path });
    Object.assign(it, { id: d.id, mime: d.mime, size: d.size, width: d.width, height: d.height, progress: 1 });
    if (d.preview || /^image\//.test(d.mime)) it.remote = fileURL(d, '&preview=1');
  } catch (e) { it.error = e.message; }
  renderTray();
}

function dropItem(it) {
  if (it.xhr && !it.id) it.xhr.abort();
  if (it.local) URL.revokeObjectURL(it.local);
  tray.items = tray.items.filter((x) => x !== it);
  renderTray();
}

function renderTray() {
  const el = $('tray');
  // Attachments belong to the room they were added in.
  const items = tray.items.filter((it) => it.room === S.current);
  el.hidden = !items.length;
  put(el, ...items.map((it) => h('div.chip' + (it.error ? '.bad' : '') + (it.id ? '' : '.busy'), { title: it.error || it.name },
    it.local || it.remote ? h('img', { src: it.local || it.remote, alt: '' }) : h('span.file-icon.sm', null, svg(icons.doc)),
    h('span.chip-name', null, it.error ? it.error : it.name),
    !it.id && !it.error ? h('span.bar', null, h('i', { vars: { '--p': Math.round(it.progress * 100) + '%' } })) : null,
    h('button.x', { type: 'button', 'aria-label': 'Remove ' + it.name, onclick: () => dropItem(it) }, svg('<path d="M7 7l10 10M17 7 7 17"/>')))));
}

function attachMenu(anchor) {
  if (S.me.limited) { $('file-input').click(); return; }
  menu(anchor, [
    { label: 'Upload from this device', icon: 'upload', onclick: () => $('file-input').click() },
    { label: 'Share from Files', icon: 'folder', onclick: () => filesDialog('/') },
  ]);
}

async function filesDialog(dir) {
  let d;
  try { d = await api('browse?dir=' + encodeURIComponent(dir)); } catch (e) { return fail(e); }
  const rows = d.entries.map((e) => h('button.fentry', {
    type: 'button',
    onclick: () => {
      if (e.dir) filesDialog(e.path);
      else { $('dlg').close(); shareFromFiles(e.path, e.name); }
    },
  }, svg(e.dir ? icons.folder : icons.doc), h('span.pn', null, h('b', null, e.name), e.dir ? null : h('span', null, humanSize(e.size)))));
  dialog('Share from Files',
    h('div.crumb', null,
      d.parent ? h('button.icon-btn.sm', { type: 'button', 'aria-label': 'Up', onclick: () => filesDialog(d.parent) }, svg('<path d="M15 5l-7 7 7 7"/>')) : null,
      h('b', null, d.dir === '/' ? 'Files' : d.dir)),
    h('div.fbrowse', null, ...(rows.length ? rows : [h('p.muted', null, 'This folder is empty.')])),
    h('p.muted', null, 'A copy is posted to the conversation, so everyone in it can open it.'));
}

async function send(body) {
  const r = S.rooms.get(S.current);
  if (!r) return;
  const st = S.msgs.get(r.id);
  const items = tray.items.filter((it) => it.room === r.id && it.id);
  tray.items = tray.items.filter((it) => it.room !== r.id || (!it.id && !it.error));
  renderTray();
  const files = items.map((it) => ({ id: it.id, name: it.name, mime: it.mime, size: it.size, width: it.width, height: it.height, local: it.local || it.remote }));
  const client = 'c' + S.client.slice(0, 8) + (++pendingSeq);
  const m = { id: 1e15 + pendingSeq, client, room: r.id, user: S.me.id, author: S.me.name, body, created: Date.now(), pending: true, files };
  st.list.push(m);
  renderMessages();
  $('log').scrollTop = $('log').scrollHeight;
  try {
    const saved = await api('send', { room: r.id, body, client, files: files.map((f) => f.id) });
    saved.client = client;
    addMessage(saved);
    r.lastRead = Math.max(r.lastRead, saved.id);
  } catch (e) {
    m.failed = true;
    m.pending = false;
    fail(e);
  }
  if (S.current === r.id) renderMessages();
}

function retry(m) {
  const st = S.msgs.get(m.room);
  st.list = st.list.filter((x) => x !== m);
  for (const f of m.files || []) tray.items.push({ ...f, key: ++tray.seq, room: m.room, progress: 1 });
  send(m.body);
}

function discard(m) {
  const st = S.msgs.get(m.room);
  st.list = st.list.filter((x) => x !== m);
  renderMessages();
}

function startEdit(m, node) {
  const body = node.querySelector('.body');
  const ta = h('textarea.edit', { rows: 1, 'aria-label': 'Edit message' });
  ta.value = m.body;
  const done = () => { renderMessages(); $('input').focus({ preventScroll: true }); };
  const save = async () => {
    const text = ta.value.trim();
    if (!text && !(m.files || []).length) return removeMessage(m);
    if (text === m.body) return done();
    try {
      const saved = await api('edit', { id: m.id, body: text });
      Object.assign(m, saved);
    } catch (e) { fail(e); }
    done();
  };
  ta.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') { e.preventDefault(); done(); }
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); save(); }
  });
  ta.addEventListener('input', () => fit(ta));
  body.replaceWith(h('div.edit-box', null, ta,
    h('div.edit-hint', null, 'Enter to save · Esc to cancel · ',
      h('button.linkish', { type: 'button', onclick: save }, 'Save'))));
  fit(ta);
  ta.focus();
  ta.setSelectionRange(ta.value.length, ta.value.length);
}

async function removeMessage(m) {
  if (!confirm('Delete this message?')) return;
  try {
    await api('delete', { id: m.id });
    const st = S.msgs.get(m.room);
    st.list = st.list.filter((x) => x.id !== m.id);
    renderMessages();
  } catch (e) { fail(e); }
}

// --- typing ---

function renderTyping() {
  const map = S.typing.get(S.current);
  const now = Date.now();
  const names = [];
  if (map) {
    for (const [id, until] of map) {
      if (until < now) map.delete(id); else names.push(nameOf(id).split(' ')[0]);
    }
  }
  const el = $('typing');
  if (!names.length) { el.textContent = ''; el.classList.remove('on'); return; }
  el.classList.add('on');
  put(el, h('span.dots', null, h('i'), h('i'), h('i')),
    names.length === 1 ? `${names[0]} is typing…`
      : names.length === 2 ? `${names[0]} and ${names[1]} are typing…`
        : 'Several people are typing…');
}

// --- composer ---

function fit(ta) {
  ta.style.height = 'auto';
  ta.style.height = Math.min(ta.scrollHeight, window.innerHeight * 0.4) + 'px';
}
const autosize = () => fit($('input'));

let lastTyping = 0;
const mention = { open: false, items: [], index: 0, start: 0 };

function wireUI() {
  const input = $('input');
  $('composer').addEventListener('submit', (e) => {
    e.preventDefault();
    const text = input.value.trim();
    const items = tray.items.filter((it) => it.room === S.current);
    if (items.some((it) => !it.id && !it.error)) { toast('Please wait until the files are uploaded.'); return; }
    if ((!text && !items.some((it) => it.id)) || !S.current) return;
    input.value = '';
    S.drafts.delete(S.current);
    autosize();
    closeMention();
    send(text);
    input.focus({ preventScroll: true });
  });
  input.addEventListener('keydown', (e) => {
    if (mention.open) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        mention.index = (mention.index + (e.key === 'ArrowDown' ? 1 : mention.items.length - 1)) % mention.items.length;
        renderMention();
        return;
      }
      if (e.key === 'Enter' || e.key === 'Tab') { e.preventDefault(); pickMention(mention.items[mention.index]); return; }
      if (e.key === 'Escape') { e.preventDefault(); closeMention(); return; }
    }
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && !coarse) {
      e.preventDefault();
      $('composer').requestSubmit();
    }
    if (e.key === 'ArrowUp' && !input.value) {
      const st = S.msgs.get(S.current);
      const own = st && [...st.list].reverse().find((m) => m.user === S.me.id && !m.kind && !m.pending && !m.failed);
      const node = own && $('msgs').querySelector(`.msg[data-id="${own.id}"]`);
      if (node) { e.preventDefault(); startEdit(own, node); }
    }
  });
  input.addEventListener('input', () => {
    autosize();
    updateMention();
    if (input.value.trim() && Date.now() - lastTyping > 3000 && S.current) {
      lastTyping = Date.now();
      api('typing', { room: S.current }).catch(() => {});
    }
  });
  input.addEventListener('click', updateMention);
  input.addEventListener('blur', () => setTimeout(closeMention, 150));

  $('log').addEventListener('scroll', () => {
    if ($('log').scrollTop < 200) loadOlder();
    if (atBottom()) maybeRead();
  }, { passive: true });

  // Files: button, paste and drag and drop.
  $('attach-btn').addEventListener('click', (e) => attachMenu(e.currentTarget));
  $('file-input').addEventListener('change', (e) => { addFiles([...e.target.files]); e.target.value = ''; });
  input.addEventListener('paste', (e) => {
    const files = [...(e.clipboardData ? e.clipboardData.files : [])];
    if (files.length) { e.preventDefault(); addFiles(files); }
  });
  const chat = $('chat');
  let dragDepth = 0;
  chat.addEventListener('dragenter', (e) => {
    if (![...e.dataTransfer.types].includes('Files')) return;
    e.preventDefault();
    if (++dragDepth === 1) chat.classList.add('dropping');
  });
  chat.addEventListener('dragover', (e) => { if ([...e.dataTransfer.types].includes('Files')) e.preventDefault(); });
  chat.addEventListener('dragleave', () => { if (--dragDepth <= 0) { dragDepth = 0; chat.classList.remove('dropping'); } });
  chat.addEventListener('drop', (e) => {
    dragDepth = 0;
    chat.classList.remove('dropping');
    if (!e.dataTransfer.files.length) return;
    e.preventDefault();
    addFiles([...e.dataTransfer.files]);
  });

  $('back-btn').addEventListener('click', () => { $('app').dataset.view = 'list'; });
  $('huddle-btn').addEventListener('click', toggleHuddle);
  addEventListener('pagehide', () => huddle.leaveOnUnload(S.csrf));
  $('new-room').addEventListener('click', newRoomDialog);
  $('new-dm').addEventListener('click', newDirectDialog);
  $('invite-btn').addEventListener('click', () => inviteDialog(0));
  $('me-btn').addEventListener('click', profileDialog);
  $('room-people').addEventListener('click', () => peopleDialog(S.rooms.get(S.current)));
  $('room-menu-btn').addEventListener('click', (e) => roomMenu(e.currentTarget));
  $('notify-btn').addEventListener('click', (e) => notifyMenu(e.currentTarget));
  addEventListener('hashchange', () => {
    const id = roomFromHash();
    if (id && id !== S.current) openRoom(id);
  });
  addEventListener('resize', () => { if (atBottom()) $('log').scrollTop = $('log').scrollHeight; });
  addEventListener('beforeinstallprompt', (e) => { e.preventDefault(); S.installPrompt = e; });
}

function mentionCandidates(q) {
  const r = S.rooms.get(S.current);
  if (!r) return [];
  q = q.toLowerCase();
  return participants(r)
    .filter((u) => u.id !== S.me.id)
    .filter((u) => !q || u.username.toLowerCase().startsWith(q) || u.name.toLowerCase().split(/\s+/).some((w) => w.startsWith(q)))
    .sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name))
    .slice(0, 6);
}

function updateMention() {
  const input = $('input');
  const before = input.value.slice(0, input.selectionStart);
  const m = /(?:^|\s)@([\w.@-]{0,30})$/.exec(before);
  if (!m) return closeMention();
  const items = mentionCandidates(m[1]);
  if (!items.length) return closeMention();
  Object.assign(mention, { open: true, items, index: 0, start: before.length - m[1].length - 1 });
  renderMention();
}

function renderMention() {
  const pop = $('mention-pop');
  pop.hidden = false;
  put(pop, ...mention.items.map((u, i) => h('button.mopt' + (i === mention.index ? '.on' : ''), {
    type: 'button', role: 'option', 'aria-selected': i === mention.index ? 'true' : 'false',
    onpointerdown: (e) => { e.preventDefault(); pickMention(u); },
  }, avatar(u, 22, S.presence.get(u.id) || 'offline'), h('b', null, u.name), h('span', null, '@' + u.username))));
}

function pickMention(u) {
  const input = $('input');
  const end = input.selectionStart;
  const text = '@' + u.username + ' ';
  input.value = input.value.slice(0, mention.start) + text + input.value.slice(end);
  const pos = mention.start + text.length;
  input.setSelectionRange(pos, pos);
  closeMention();
  input.focus();
}

function closeMention() {
  mention.open = false;
  $('mention-pop').hidden = true;
}

// --- people picker (shared by dialogs) ---

function peoplePicker(users, selected = new Set()) {
  const search = h('input', { type: 'search', placeholder: 'Search people', 'aria-label': 'Search people' });
  const list = h('div.pick');
  const draw = () => {
    const q = search.value.trim().toLowerCase();
    put(list, ...users
      .filter((u) => !q || u.name.toLowerCase().includes(q) || u.username.toLowerCase().includes(q))
      .map((u) => {
        const cb = h('input', { type: 'checkbox', checked: selected.has(u.id) });
        cb.addEventListener('change', () => { if (cb.checked) selected.add(u.id); else selected.delete(u.id); });
        return h('label.pick-row', null, cb, avatar(u, 28, S.presence.get(u.id) || 'offline'),
          h('span.pn', null, h('b', null, u.name), h('span', null, '@' + u.username + (u.limited ? ' · chat member' : ''))));
      }));
    if (!list.children.length) list.append(h('p.muted', null, 'Nobody found.'));
  };
  search.addEventListener('input', draw);
  draw();
  return { el: h('div.picker', null, search, list), selected };
}

const others = () => [...S.users.values()].filter((u) => u.id !== S.me.id).sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));

// --- dialogs ---

function newRoomDialog() {
  const name = h('input', { type: 'text', maxlength: 80, required: true, placeholder: 'e.g. Book club' });
  const topic = h('input', { type: 'text', maxlength: 300, placeholder: 'What is it about? (optional)' });
  const open = h('input', { type: 'radio', name: 'kind', value: 'open', checked: true });
  const closed = h('input', { type: 'radio', name: 'kind', value: 'closed' });
  const picker = peoplePicker(others());
  const who = h('div.field', { hidden: true }, h('span.lbl', null, 'Who is in it?'), picker.el);
  const sync = () => { who.hidden = !closed.checked; };
  open.addEventListener('change', sync);
  closed.addEventListener('change', sync);
  let close;
  const form = h('form.stack', {
    onsubmit: async (e) => {
      e.preventDefault();
      try {
        const r = await api('rooms/create', { name: name.value, topic: topic.value, closed: closed.checked, members: [...picker.selected] });
        S.rooms.set(r.id, fresh(r));
        close();
        openRoom(r.id);
      } catch (err) { fail(err); }
    },
  },
  h('label', null, 'Name', name),
  h('label', null, 'Topic', topic),
  h('fieldset.kinds', null,
    h('label.kind', null, open, h('span', null, svg(icons.hash), h('b', null, 'Open'), h('small', null, 'Everyone can see and join it.'))),
    h('label.kind', null, closed, h('span', null, svg(icons.lock), h('b', null, 'Private'), h('small', null, 'Only the people you add.')))),
  who,
  h('div.row', null, h('button.btn', { type: 'submit' }, 'Create room')));
  close = dialog('New room', form);
}

function newDirectDialog() {
  const picker = peoplePicker(others());
  let close;
  const form = h('form.stack', {
    onsubmit: async (e) => {
      e.preventDefault();
      if (!picker.selected.size) return toast('Pick someone first.');
      try {
        const r = await api('direct', { users: [...picker.selected] });
        if (!S.rooms.has(r.id)) S.rooms.set(r.id, fresh(r));
        close();
        openRoom(r.id, { focus: true });
      } catch (err) { fail(err); }
    },
  }, picker.el, h('div.row', null, h('button.btn', { type: 'submit' }, 'Start conversation')));
  if (!others().length) {
    close = dialog('Message someone', h('p.muted', null, 'Nobody else is here yet.' + (S.canInvite ? ' Invite someone first.' : '')),
      S.canInvite ? h('button.btn', { onclick: () => inviteDialog(0) }, 'Invite people') : null);
    return;
  }
  close = dialog('Message someone', form);
}

async function startDirect(u) {
  try {
    const r = await api('direct', { users: [u.id] });
    if (!S.rooms.has(r.id)) S.rooms.set(r.id, fresh(r));
    $('dlg').close();
    openRoom(r.id, { focus: true });
  } catch (e) { fail(e); }
}

function roomMenu(anchor) {
  const r = S.rooms.get(S.current);
  if (!r) return;
  const canDelete = r.kind !== 'direct' && (r.creator === S.me.id || (!r.creator && !S.me.limited));
  menu(anchor, [
    r.kind !== 'direct' && { label: 'Edit name and topic', icon: 'edit', onclick: () => editRoomDialog(r) },
    !isSelf(r) && { label: 'Notifications: ' + (NOTIFY[r.notify] || NOTIFY.everything).label, icon: 'bell', onclick: () => notifyMenu(anchor) },
    !isSelf(r) && { label: r.kind === 'closed' ? 'People and members' : 'People', icon: 'people', onclick: () => peopleDialog(r) },
    { label: 'Link and QR code', icon: 'qr', onclick: () => linkDialog(r) },
    S.canInvite && r.kind !== 'direct' && { label: 'Invite someone new', icon: 'plus', onclick: () => inviteDialog(r.id) },
    r.kind !== 'open' && !isSelf(r) && { label: r.kind === 'direct' ? 'Leave conversation' : 'Leave room', icon: 'leave', onclick: () => leaveRoom(r) },
    canDelete && { label: 'Delete room', icon: 'trash', danger: true, onclick: () => deleteRoom(r) },
  ]);
}

function editRoomDialog(r) {
  const name = h('input', { type: 'text', maxlength: 80, required: true });
  const topic = h('input', { type: 'text', maxlength: 300 });
  name.value = r.name;
  topic.value = r.topic;
  let close;
  close = dialog('Edit room', h('form.stack', {
    onsubmit: async (e) => {
      e.preventDefault();
      try {
        const u = await api('rooms/update', { room: r.id, name: name.value, topic: topic.value });
        Object.assign(r, { name: u.name, topic: u.topic });
        renderHead(); renderSide();
        close();
      } catch (err) { fail(err); }
    },
  }, h('label', null, 'Name', name), h('label', null, 'Topic', topic),
  h('div.row', null, h('button.btn', { type: 'submit' }, 'Save'))));
}

function peopleDialog(r) {
  if (!r) return;
  const people = participants(r).sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
  const row = (u) => h('div.person', null, avatar(u, 36, S.presence.get(u.id) || 'offline'),
    h('span.pn', null, h('b', null, u.name + (u.id === S.me.id ? ' (you)' : '')),
      h('span', null, '@' + u.username + ' · ' + presenceText(u.id) + (u.limited ? ' · chat member' : ''))),
    u.id !== S.me.id ? h('button.btn.ghost.sm', { onclick: () => startDirect(u) }, 'Message') : null,
    r.kind === 'closed' && r.creator === S.me.id && u.id !== S.me.id
      ? h('button.icon-btn.sm', { title: 'Remove from room', 'aria-label': 'Remove ' + u.name, onclick: () => changeMembers(r, [], [u.id]) }, svg(icons.trash)) : null);
  const content = [h('div.people', null, ...people.map(row))];
  if (r.kind === 'closed') {
    const outside = others().filter((u) => !(r.members || []).includes(u.id));
    if (outside.length) {
      const picker = peoplePicker(outside);
      content.push(h('details.add', null, h('summary', null, 'Add people'),
        h('form.stack', {
          onsubmit: (e) => { e.preventDefault(); if (picker.selected.size) changeMembers(r, [...picker.selected], []); },
        }, picker.el, h('div.row', null, h('button.btn', { type: 'submit' }, 'Add to room')))));
    }
  }
  dialog(r.kind === 'open' ? 'Everyone' : 'People in ' + roomTitle(r), ...content);
}

async function changeMembers(r, add, remove) {
  try {
    const u = await api('rooms/members', { room: r.id, add, remove });
    Object.assign(r, { members: u.members });
    renderHead();
    peopleDialog(r);
  } catch (e) { fail(e); }
}

async function linkDialog(r) {
  try {
    const d = await api('roomlink?room=' + r.id);
    dialog('Link to ' + roomTitle(r),
      h('p.muted', null, r.kind === 'open'
        ? 'Everyone with an account can open this link or scan the code to jump into the room.'
        : 'Only people in this room can open it. To bring someone new, use “Invite someone new”.'),
      h('img.qr', { src: d.qr, alt: 'QR code of the room link', width: 220, height: 220 }),
      h('div.copy-row', null, h('input', { type: 'text', readOnly: true, value: d.url, onfocus: (e) => e.target.select() }),
        h('button.btn.ghost', { type: 'button', onclick: () => copyText(d.url) }, svg(icons.copy), 'Copy')));
  } catch (e) { fail(e); }
}

async function leaveRoom(r) {
  if (!confirm(`Leave ${roomTitle(r)}? You can be added again later.`)) return;
  try {
    await api('rooms/leave', { room: r.id });
  } catch (e) { fail(e); }
}

async function deleteRoom(r) {
  if (!confirm(`Delete ${r.name} and all its messages for everyone? This cannot be undone.`)) return;
  try {
    await api('rooms/delete', { room: r.id });
  } catch (e) { fail(e); }
}

async function inviteDialog(roomID) {
  const sel = h('select', null, h('option', { value: '0' }, 'Just the open rooms'),
    ...[...S.rooms.values()].filter((r) => r.kind !== 'direct').sort((a, b) => a.name.localeCompare(b.name))
      .map((r) => h('option', { value: String(r.id), selected: r.id === roomID }, (r.kind === 'closed' ? '🔒 ' : '# ') + r.name)));
  const result = h('div.invite-result');
  const list = h('div.invites');
  const drawList = async () => {
    try {
      const d = await api('invites');
      put(list, ...(d.invites.length ? [h('h3', null, 'Open invites')] : []), ...d.invites.map((iv) =>
        h('div.invite', null,
          h('span', null, (iv.roomName ? iv.roomName : 'Open rooms') + ' · expires ' + fmtDay(iv.expires * 1000).toLowerCase()),
          h('button.linkish', { onclick: async () => { await api('invites/revoke', { id: iv.id }).catch(fail); drawList(); } }, 'Revoke'))));
    } catch (e) { fail(e); }
  };
  const form = h('form.stack', {
    onsubmit: async (e) => {
      e.preventDefault();
      try {
        const d = await api('invites/create', { room: +sel.value });
        put(result, 
          h('img.qr', { src: d.qr, alt: 'QR code of the invite link', width: 220, height: 220 }),
          h('div.copy-row', null, h('input', { type: 'text', readOnly: true, value: d.url, onfocus: (ev) => ev.target.select() }),
            h('button.btn.ghost', { type: 'button', onclick: () => copyText(d.url) }, svg(icons.copy), 'Copy')),
          navigator.share ? h('button.btn.ghost', { type: 'button', onclick: () => navigator.share({ title: 'Join ' + S.server, url: d.url }).catch(() => {}) }, svg(icons.link), 'Share…') : null,
          h('p.muted', null, 'The link works once and for 7 days. Whoever opens it picks a name and password and gets a chat-only account.'));
        drawList();
      } catch (err) { fail(err); }
    },
  }, h('label', null, 'They join', sel), h('div.row', null, h('button.btn', { type: 'submit' }, 'Create invite link')));
  dialog('Invite someone new', h('p.muted', null, 'Create a one-time link or let them scan the QR code with their phone.'), form, result, list);
  drawList();
}

// --- profile, notifications, install ---

async function profileDialog() {
  const file = h('input', { type: 'file', accept: 'image/*', hidden: true });
  file.addEventListener('change', async () => {
    const f = file.files[0];
    if (!f) return;
    try {
      const u = await api('avatar', f, true);
      addUser(u); renderMe(); profileDialog();
      toast('Picture updated.');
    } catch (e) { fail(e); }
  });
  const notif = h('div.notif');
  const push = await pushState();
  if (push === 'unsupported') {
    notif.append(h('p.muted', null, /iPhone|iPad/.test(navigator.userAgent)
      ? 'To get notifications on iPhone and iPad, add this app to the Home Screen first (Share → Add to Home Screen) and open it from there.'
      : 'This browser cannot show notifications.'));
  } else if (push === 'denied') {
    notif.append(h('p.muted', null, 'Notifications are blocked for this site in the browser settings.'));
  } else {
    const cb = h('input', { type: 'checkbox', checked: push === 'on' });
    cb.addEventListener('change', async () => {
      cb.disabled = true;
      try {
        if (cb.checked) await enablePush(); else await disablePush();
      } catch (e) { cb.checked = !cb.checked; fail(e); }
      cb.disabled = false;
    });
    notif.append(h('label.switch', null, cb, h('span', null, h('b', null, 'Notifications on this device'),
      h('small', null, 'While you are away, as set with the bell of each room.'))));
  }
  const snd = h('input', { type: 'checkbox', checked: soundsOn() });
  snd.addEventListener('change', () => { setSounds(snd.checked); if (snd.checked) play('message'); });
  notif.append(h('label.switch', null, snd, h('span', null, h('b', null, 'Sounds on this device'),
    h('small', null, 'For new messages and huddles, as set with the bell of each room.'))));
  if (S.email && S.email.available) {
    const em = h('input', { type: 'checkbox', checked: S.email.on });
    em.addEventListener('change', async () => {
      em.disabled = true;
      try { await api('email', { on: em.checked }); S.email.on = em.checked; } catch (e) { em.checked = !em.checked; fail(e); }
      em.disabled = false;
    });
    notif.append(h('label.switch', null, em, h('span', null, h('b', null, 'Email about missed messages'),
      h('small', null, 'Direct messages and @mentions you have not read after a few minutes, while you are away.'))));
  }
  const presence = S.active ? 'online' : (S.presence.get(S.me.id) || 'away');
  const logout = h('form', { method: 'post', action: S.logout }, h('input', { type: 'hidden', name: 'csrf', value: S.csrf }),
    h('button.mi.danger', { type: 'submit' }, svg(icons.out), 'Log out'));
  dialog('Profile',
    h('div.profile', null,
      h('button.av-edit', { type: 'button', title: 'Change picture', onclick: () => file.click() }, avatar(S.me, 72, presence), h('span.cam', null, svg(icons.camera))),
      h('div', null, h('b.big', null, S.me.name), h('div.muted', null, '@' + S.me.username + (S.me.limited ? ' · chat member' : ''))),
      file),
    h('div.row.wrap', null,
      h('button.btn.ghost.sm', { type: 'button', onclick: () => file.click() }, svg(icons.camera), 'Change picture'),
      S.me.avatar ? h('button.btn.ghost.sm', { type: 'button', onclick: async () => {
        try { await api('avatar/delete', {}); addUser({ ...S.me, avatar: '' }); renderMe(); profileDialog(); } catch (e) { fail(e); }
      } }, 'Remove picture') : null),
    notif,
    h('nav.links', null,
      S.installPrompt ? h('button.mi', { type: 'button', onclick: async () => { S.installPrompt.prompt(); S.installPrompt = null; } }, svg(icons.install), 'Install the app') : null,
      h('a.mi', { href: S.account }, svg(icons.user), 'Name, password and two-factor login'),
      logout));
}

function b64ToBytes(s) {
  const b = atob(s.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - s.length % 4) % 4));
  return Uint8Array.from(b, (c) => c.charCodeAt(0));
}

function bytesToB64(buf) {
  return btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

async function pushState() {
  if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) return 'unsupported';
  if (Notification.permission === 'denied') return 'denied';
  try {
    const reg = await navigator.serviceWorker.ready;
    return (await reg.pushManager.getSubscription()) ? 'on' : 'off';
  } catch { return 'unsupported'; }
}

async function enablePush() {
  const perm = await Notification.requestPermission();
  if (perm !== 'granted') throw new Error('Notifications were not allowed.');
  const reg = await navigator.serviceWorker.ready;
  let sub = await reg.pushManager.getSubscription();
  if (!sub) sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64ToBytes(S.vapidKey) });
  await api('push/subscribe', sub.toJSON());
  S.pushOn = true;
  toast('Notifications are on for this device.');
}

async function disablePush() {
  const reg = await navigator.serviceWorker.ready;
  const sub = await reg.pushManager.getSubscription();
  if (sub) {
    await api('push/unsubscribe', { endpoint: sub.endpoint }).catch(() => {});
    await sub.unsubscribe();
  }
  S.pushOn = false;
  toast('Notifications are off for this device.');
}

// syncPush re-registers an existing subscription (e.g. after the server's
// key changed, or the subscription was renewed by the browser).
async function syncPush() {
  if (await pushState() !== 'on') return;
  try {
    const reg = await navigator.serviceWorker.ready;
    let sub = await reg.pushManager.getSubscription();
    const key = sub.options && sub.options.applicationServerKey;
    if (key && bytesToB64(key) !== S.vapidKey) {
      await sub.unsubscribe();
      sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64ToBytes(S.vapidKey) });
    }
    await api('push/subscribe', sub.toJSON());
    S.pushOn = true;
  } catch { /* try again next time */ }
}

boot();
