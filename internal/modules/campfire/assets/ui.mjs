// Small DOM helpers shared by the chat app.

/**
 * h creates an element: h('button.btn.ghost', {onclick, title}, 'Text', child)
 */
export function h(tag, attrs, ...children) {
  const [name, ...classes] = tag.split('.');
  const el = document.createElement(name || 'div');
  if (classes.length) el.className = classes.join(' ');
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
      else if (k === 'html') el.innerHTML = v;
      else if (k === 'dataset') Object.assign(el.dataset, v);
      else if (k === 'vars') for (const [n, val] of Object.entries(v)) el.style.setProperty(n, val);
      else if (k in el && k !== 'list' && typeof v !== 'string') el[k] = v;
      else el.setAttribute(k, v === true ? '' : v);
    }
  }
  for (const c of children.flat()) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

export const $ = (id) => document.getElementById(id);

/** put replaces an element's children, skipping null/false (replaceChildren would print "null"). */
export function put(el, ...kids) {
  el.replaceChildren(...kids.flat().filter((c) => c != null && c !== false));
  return el;
}

export function svg(inner, cls) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 24 24');
  s.setAttribute('aria-hidden', 'true');
  if (cls) s.setAttribute('class', cls);
  s.innerHTML = inner;
  return s;
}

export const icons = {
  edit: '<path d="M4 20h4L19 9l-4-4L4 16z"/><path d="M13.5 6.5l4 4"/>',
  trash: '<path d="M5 7h14M10 11v6M14 11v6M6.5 7l1 12.5h9l1-12.5M9.5 7V4.5h5V7"/>',
  lock: '<rect x="5" y="11" width="14" height="9.5" rx="2.5"/><path d="M8.5 11V8a3.5 3.5 0 0 1 7 0v3"/>',
  hash: '<path d="M9.5 4 8 20M16 4l-1.5 16M4.5 9h15M4 15h15"/>',
  qr: '<rect x="4" y="4" width="6" height="6" rx="1"/><rect x="14" y="4" width="6" height="6" rx="1"/><rect x="4" y="14" width="6" height="6" rx="1"/><path d="M14 14h2v2h-2zM18 18h2v2h-2zM14 18h2M18 14h2"/>',
  people: '<circle cx="9" cy="8.5" r="3.3"/><path d="M3 19.5c.5-3.2 3-5 6-5s5.5 1.8 6 5"/><path d="M15.5 5.5a3.2 3.2 0 0 1 0 6.2M17.5 14.7c1.9.6 3.2 2.3 3.5 4.8"/>',
  leave: '<path d="M14 5h4.5v14H14M10 8l-4 4 4 4M6 12h10"/>',
  bell: '<path d="M6 16.5V11a6 6 0 0 1 12 0v5.5l1.5 1.5h-15z"/><path d="M10 20.5a2 2 0 0 0 4 0"/>',
  user: '<circle cx="12" cy="8.5" r="3.8"/><path d="M4.5 20.5c.6-3.6 3.7-5.8 7.5-5.8s6.9 2.2 7.5 5.8"/>',
  out: '<path d="M10 5H5.5v14H10M14 8l4 4-4 4M18 12H8"/>',
  install: '<path d="M12 4v11M7.5 10.5 12 15l4.5-4.5M5 19.5h14"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  copy: '<rect x="8.5" y="8.5" width="11" height="11" rx="2"/><path d="M15.5 8.5V6a1.5 1.5 0 0 0-1.5-1.5H6A1.5 1.5 0 0 0 4.5 6v8A1.5 1.5 0 0 0 6 15.5h2.5"/>',
  link: '<path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1"/>',
  camera: '<path d="M4 8.5h3l1.8-2.5h6.4L17 8.5h3v10.5H4z"/><circle cx="12" cy="13.5" r="3.3"/>',
  clip: '<path d="M20 11.5l-7.8 7.8a5 5 0 0 1-7.1-7.1l8.1-8.1a3.3 3.3 0 0 1 4.7 4.7l-8.1 8.1a1.7 1.7 0 0 1-2.4-2.4l7.4-7.4"/>',
  doc: '<path d="M6 3.5h8l4 4V20.5H6z"/><path d="M14 3.5v4h4"/>',
  folder: '<path d="M3 7.5A2.5 2.5 0 0 1 5.5 5H9l2 2.5h7.5A2.5 2.5 0 0 1 21 10v7.5a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z"/>',
  upload: '<path d="M12 16V4.5M7.5 9 12 4.5 16.5 9M5 19.5h14"/>',
  headphones: '<path d="M4 15v-3a8 8 0 0 1 16 0v3"/><rect x="3.5" y="14" width="4.5" height="6.5" rx="1.8"/><rect x="16" y="14" width="4.5" height="6.5" rx="1.8"/>',
  mic: '<rect x="9" y="3.5" width="6" height="11" rx="3"/><path d="M5.5 11.5a6.5 6.5 0 0 0 13 0M12 18v2.5"/>',
  micOff: '<path d="M15 10V6.5a3 3 0 0 0-5.8-1.1M9 9v2.5a3 3 0 0 0 4.7 2.5M5.5 11.5a6.5 6.5 0 0 0 10.6 5M18.5 11.5a6.4 6.4 0 0 1-.6 2.7M12 18v2.5M4 4l16 16"/>',
  bellRing: '<path d="M6 16.5V11a6 6 0 0 1 12 0v5.5l1.5 1.5h-15z"/><path d="M10 20.5a2 2 0 0 0 4 0M3 8.5a9 9 0 0 1 2.5-5M21 8.5a9 9 0 0 0-2.5-5"/>',
  bellOff: '<path d="M8.5 5.6A6 6 0 0 1 18 11v4.5M6 9.8v6.7L4.5 18H17M10 20.5a2 2 0 0 0 4 0M4 4l16 16"/>',
  eyeOff: '<path d="M10.6 6.1A9.8 9.8 0 0 1 12 6c5 0 8.5 4.5 9.5 6a17 17 0 0 1-2.6 3.1M6.6 7.6C4.5 9 3 11 2.5 12c1 1.5 4.5 6 9.5 6 1.6 0 3-.4 4.3-1.1M9.9 9.9a3 3 0 0 0 4.2 4.2M4 4l16 16"/>',
  video: '<rect x="2.5" y="6.5" width="13" height="11" rx="2.2"/><path d="m15.5 10.6 5.5-3.1v9l-5.5-3.1"/>',
  videoOff: '<rect x="2.5" y="6.5" width="13" height="11" rx="2.2"/><path d="m15.5 10.6 5.5-3.1v9l-5.5-3.1M3 4l18 16"/>',
  screen: '<rect x="3" y="4.5" width="18" height="12" rx="2"/><path d="M8.5 20h7M12 16.5V20M12 13.5v-6M9.2 10.2 12 7.5l2.8 2.7"/>',
  screenOff: '<rect x="3" y="4.5" width="18" height="12" rx="2"/><path d="M8.5 20h7M12 16.5V20M9.5 8l5 5M14.5 8l-5 5"/>',
  expand: '<path d="M4.5 9V4.5H9M15 4.5h4.5V9M19.5 15v4.5H15M9 19.5H4.5V15"/>',
  check: '<path d="M5 12.5l4.5 4.5L19 7.5"/>',
  hangup: '<path d="M3.5 14.5c4.7-4.6 12.3-4.6 17 0l-2.2 2.3-3.3-1.5v-2.4a10.4 10.4 0 0 0-6 0v2.4l-3.3 1.5z"/>',
};

// --- avatars ---

function hue(s) {
  let x = 0;
  for (const c of String(s)) x = (x * 31 + c.codePointAt(0)) >>> 0;
  return x % 360;
}

export function initials(name) {
  const parts = String(name || '?').trim().split(/\s+/).filter(Boolean);
  const first = [...(parts[0] || '?')][0] || '?';
  const second = parts.length > 1 ? [...parts[parts.length - 1]][0] : '';
  return (first + second).toUpperCase();
}

/** avatar renders a person's picture or initials, with an optional presence dot. */
export function avatar(user, size = 36, presence) {
  const el = h('span.av', { vars: { '--s': size + 'px', '--h': hue(user ? user.username : '?') } });
  if (user && user.avatar) el.append(h('img', { src: user.avatar, alt: '', loading: 'lazy', decoding: 'async' }));
  else el.append(h('span.ini', null, initials(user ? user.name : '?')));
  if (presence) el.append(h('span.dot.' + presence, { title: presence === 'online' ? 'Online' : presence === 'away' ? 'Away' : 'Offline' }));
  return el;
}

// --- time ---

const timeFmt = new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' });
const dayFmt = new Intl.DateTimeFormat(undefined, { weekday: 'long', month: 'long', day: 'numeric' });
const dayYearFmt = new Intl.DateTimeFormat(undefined, { year: 'numeric', month: 'long', day: 'numeric' });
const fullFmt = new Intl.DateTimeFormat(undefined, { dateStyle: 'full', timeStyle: 'short' });

export const fmtTime = (ms) => timeFmt.format(new Date(ms));
export const fmtFull = (ms) => fullFmt.format(new Date(ms));

export function dayKey(ms) {
  const d = new Date(ms);
  return d.getFullYear() * 10000 + d.getMonth() * 100 + d.getDate();
}

export function fmtDay(ms) {
  const d = new Date(ms), now = new Date();
  const k = dayKey(ms);
  if (k === dayKey(now)) return 'Today';
  if (k === dayKey(now.getTime() - 864e5)) return 'Yesterday';
  if (now - d < 6 * 864e5) return dayFmt.format(d);
  return d.getFullYear() === now.getFullYear() ? dayFmt.format(d) : dayYearFmt.format(d);
}

// --- toast, menus, dialogs ---

let toastTimer;
export function toast(text, ms = 3500) {
  const t = $('toast');
  t.textContent = text;
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.hidden = true; }, ms);
}

/**
 * menu opens a small menu next to an anchor element.
 * items: [{label, icon, onclick, danger, hint, checked}] (null entries are skipped)
 */
export function menu(anchor, items) {
  const m = $('menu');
  put(m, ...items.filter(Boolean).map((it) =>
    h('button.mi' + (it.danger ? '.danger' : '') + (it.checked ? '.checked' : ''), {
      role: it.checked === undefined ? 'menuitem' : 'menuitemradio',
      'aria-checked': it.checked === undefined ? null : String(!!it.checked),
      onclick: () => { close(); it.onclick(); },
    }, it.icon ? svg(icons[it.icon]) : null,
    it.hint ? h('span.mi-text', null, h('span', null, it.label), h('small', null, it.hint)) : it.label,
    it.checked ? svg(icons.check, 'mi-check') : null)));
  m.hidden = false;
  const r = anchor.getBoundingClientRect();
  const w = m.offsetWidth, hgt = m.offsetHeight;
  let left = Math.min(r.right - w, window.innerWidth - w - 8);
  left = Math.max(8, left);
  let top = r.bottom + 6;
  if (top + hgt > window.innerHeight - 8) top = Math.max(8, r.top - hgt - 6);
  m.style.left = left + 'px';
  m.style.top = top + 'px';
  const first = m.querySelector('button');
  if (first) first.focus();
  function close() {
    m.hidden = true;
    document.removeEventListener('pointerdown', outside, true);
    document.removeEventListener('keydown', key, true);
  }
  function outside(e) { if (!m.contains(e.target)) close(); }
  function key(e) {
    if (e.key === 'Escape') { close(); anchor.focus(); }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      const bs = [...m.querySelectorAll('button')];
      const i = bs.indexOf(document.activeElement);
      bs[(i + (e.key === 'ArrowDown' ? 1 : bs.length - 1)) % bs.length].focus();
      e.preventDefault();
    }
  }
  setTimeout(() => {
    document.addEventListener('pointerdown', outside, true);
    document.addEventListener('keydown', key, true);
  });
  return close;
}

/**
 * dialog shows the shared <dialog> with a title and content; returns a
 * function that closes it.
 */
export function dialog(title, ...content) {
  const d = $('dlg');
  if (d.open) d.close();
  put(d,
    h('header.dlg-head', null,
      h('h2', { id: 'dlg-title' }, title),
      h('button.icon-btn', { type: 'button', 'aria-label': 'Close', onclick: () => d.close() },
        svg('<path d="M6 6l12 12M18 6 6 18"/>'))),
    h('div.dlg-body', null, ...content));
  d.showModal();
  const f = d.querySelector('input:not([type=hidden]):not([type=checkbox]):not([type=radio]), textarea');
  if (f) f.focus();
  return () => d.close();
}

export async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    toast('Copied.');
  } catch {
    toast('Copying is not allowed here; select the text instead.');
  }
}
