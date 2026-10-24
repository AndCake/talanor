// File viewer overlay, used by the Files page and the Tasks app.
//
// openViewer(items, index) shows items[index]; arrows switch between them.
// An item is {name, mime, size, src, download, image, actions}:
//   src       URL that serves the file for viewing (inline where safe)
//   download  URL that downloads it
//   image     optional URL of a large preview image (e.g. for HEIC photos)
//   actions   optional [{label, danger, run(item) → Promise<bool close>}]

const css = new URL('viewer.css', import.meta.url).href;
if (!document.querySelector(`link[href="${css}"]`)) {
  const l = document.createElement('link');
  l.rel = 'stylesheet';
  l.href = css;
  document.head.append(l);
}

const MAX_TEXT = 2 * 1024 * 1024;
const TEXT_EXT = /\.(txt|md|markdown|log|csv|tsv|json|xml|ya?ml|toml|ini|conf|cfg|sh|bash|zsh|py|js|mjs|ts|go|rs|c|h|cpp|java|kt|rb|php|css|sql|diff|patch|env|vcf|ics)$/i;

export function viewKind(mime = '', name = '') {
  if (mime === 'image/svg+xml') return 'file';
  if (mime.startsWith('image/')) return 'image';
  if (mime.startsWith('video/')) return 'video';
  if (mime.startsWith('audio/')) return 'audio';
  if (mime === 'application/pdf') return 'pdf';
  if (mime.startsWith('text/') || /json|xml|javascript|x-sh|yaml|toml/.test(mime) || TEXT_EXT.test(name)) return 'text';
  return 'file';
}

export function fmtSize(n) {
  if (n == null) return '';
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

function svg(d) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 24 24');
  s.setAttribute('aria-hidden', 'true');
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  p.setAttribute('d', d);
  s.append(p);
  return s;
}

const I = {
  close: 'M6 6l12 12M18 6L6 18',
  prev: 'M15 5l-7 7 7 7',
  next: 'M9 5l7 7-7 7',
  download: 'M12 4v12M7 11l5 5 5-5M4 20h16',
  open: 'M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5',
  file: 'M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1zM14 3v5h5',
};

function iconBtn(d, label, onclick, cls = '') {
  const b = el('button', `vw-btn ${cls}`);
  b.type = 'button';
  b.title = label;
  b.setAttribute('aria-label', label);
  b.append(svg(d));
  b.addEventListener('click', onclick);
  return b;
}

let current = null;

export function openViewer(items, index = 0) {
  current?.close();
  const prevFocus = document.activeElement;
  // A modal <dialog>, so it is above other open dialogs (top layer).
  const box = el('dialog', 'vw');
  box.setAttribute('aria-label', 'File preview');
  const bar = el('div', 'vw-bar');
  const title = el('div', 'vw-title');
  const name = el('b');
  const sub = el('span');
  title.append(name, sub);
  const tools = el('div', 'vw-tools');
  bar.append(title, tools);
  const stage = el('div', 'vw-stage');
  const prev = iconBtn(I.prev, 'Previous', () => go(-1), 'vw-nav vw-prev');
  const next = iconBtn(I.next, 'Next', () => go(1), 'vw-nav vw-next');
  box.append(bar, stage, prev, next);
  document.body.append(box);
  document.body.classList.add('vw-open');
  box.addEventListener('cancel', (e) => {
    e.preventDefault();
    close();
  });

  let i = index;
  let abort = null;

  function show() {
    abort?.abort();
    abort = new AbortController();
    const it = items[i];
    const kind = viewKind(it.mime, it.name);
    name.textContent = it.name;
    sub.textContent = [items.length > 1 ? `${i + 1} / ${items.length}` : '', fmtSize(it.size)].filter(Boolean).join(' · ');
    prev.hidden = next.hidden = items.length < 2;
    tools.replaceChildren();
    for (const a of it.actions || []) {
      const b = el('button', `vw-act${a.danger ? ' danger' : ''}`, a.label);
      b.type = 'button';
      b.addEventListener('click', async () => {
        if (await a.run(it)) close();
      });
      tools.append(b);
    }
    if (it.download) {
      const a = el('a', 'vw-btn');
      a.href = it.download;
      a.title = 'Download';
      a.setAttribute('aria-label', 'Download');
      a.setAttribute('download', '');
      a.append(svg(I.download));
      tools.append(a);
    }
    if (it.src && kind !== 'file') {
      const a = el('a', 'vw-btn');
      a.href = it.src;
      a.target = '_blank';
      a.rel = 'noopener';
      a.title = 'Open in a new tab';
      a.setAttribute('aria-label', 'Open in a new tab');
      a.append(svg(I.open));
      tools.append(a);
    }
    tools.append(iconBtn(I.close, 'Close (Esc)', close));

    stage.replaceChildren();
    stage.className = `vw-stage vw-${kind}`;
    if (kind === 'image') {
      const img = el('img');
      img.alt = it.name;
      img.src = it.image || it.src;
      img.addEventListener('error', () => {
        if (it.image && img.src !== new URL(it.src, location.href).href) img.src = it.src;
        else fallback(it, 'This image cannot be shown.');
      });
      stage.append(img);
    } else if (kind === 'video' || kind === 'audio') {
      const m = el(kind);
      m.controls = true;
      m.autoplay = true;
      m.preload = 'metadata';
      m.src = it.src;
      m.addEventListener('error', () => fallback(it, `Your browser cannot play this ${kind} file.`));
      if (kind === 'audio') {
        const wrap = el('div', 'vw-card');
        const ic = svg('M9 18V6l11-2v12M9 18a2.5 2.5 0 1 1-5 0 2.5 2.5 0 0 1 5 0zM20 16a2.5 2.5 0 1 1-5 0 2.5 2.5 0 0 1 5 0z');
        wrap.append(ic, el('b', null, it.name), m);
        stage.append(wrap);
      } else {
        stage.append(m);
      }
    } else if (kind === 'pdf') {
      const f = el('iframe');
      f.src = it.src;
      f.title = it.name;
      stage.append(f);
    } else if (kind === 'text') {
      if (it.size > MAX_TEXT) {
        fallback(it, 'This file is too large to preview.');
      } else {
        const pre = el('pre', null, 'Loading…');
        stage.append(pre);
        fetch(it.src, { credentials: 'same-origin', signal: abort.signal })
          .then((r) => (r.ok ? r.text() : Promise.reject(new Error(r.status))))
          .then((t) => {
            pre.textContent = t.length > MAX_TEXT ? `${t.slice(0, MAX_TEXT)}\n…` : t;
          })
          .catch((e) => {
            if (e.name !== 'AbortError') fallback(it, 'The file could not be loaded.');
          });
      }
    } else {
      fallback(it, 'There is no preview for this type of file.');
    }
  }

  function fallback(it, msg) {
    stage.className = 'vw-stage vw-file';
    const card = el('div', 'vw-card');
    card.append(svg(I.file), el('b', null, it.name), el('p', null, msg));
    if (it.download) {
      const a = el('a', 'vw-dl', 'Download');
      a.href = it.download;
      a.setAttribute('download', '');
      card.append(a);
    }
    stage.replaceChildren(card);
  }

  function go(d) {
    if (items.length < 2) return;
    i = (i + d + items.length) % items.length;
    show();
  }

  function onKey(e) {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      close();
    } else if (e.key === 'ArrowLeft' && !e.target.closest?.('video,audio')) go(-1);
    else if (e.key === 'ArrowRight' && !e.target.closest?.('video,audio')) go(1);
  }

  // Swipe left/right on touch screens.
  let sx = null;
  stage.addEventListener('pointerdown', (e) => {
    if (e.pointerType !== 'mouse') sx = { x: e.clientX, y: e.clientY };
  });
  stage.addEventListener('pointerup', (e) => {
    if (!sx) return;
    const dx = e.clientX - sx.x;
    if (Math.abs(dx) > 60 && Math.abs(dx) > Math.abs(e.clientY - sx.y) * 1.5) go(dx < 0 ? 1 : -1);
    sx = null;
  });
  stage.addEventListener('click', (e) => {
    if (e.target === stage) close();
  });

  function close() {
    abort?.abort();
    removeEventListener('keydown', onKey, true);
    if (box.open) box.close();
    box.remove();
    document.body.classList.remove('vw-open');
    current = null;
    prevFocus?.focus?.({ preventScroll: true });
  }

  addEventListener('keydown', onKey, true);
  current = { close };
  box.showModal();
  show();
  box.focus();
  return current;
}
