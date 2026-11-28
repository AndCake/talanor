// Dashboard: clock, live search, ticking tasks off, upload, reloading the
// cards when the tab comes back, and the CPU line of the System card.

const root = document.getElementById('db');
if (root) start();

function start() {
  const prefix = root.dataset.prefix || '';
  const csrf = root.dataset.csrf || '';
  const tz = root.dataset.tz || undefined;

  // The time zone is not known yet: take the browser's (like the calendar does).
  if (root.dataset.tzAuto && !sessionStorage.getItem('tzauto')) {
    try {
      const z = Intl.DateTimeFormat().resolvedOptions().timeZone;
      if (z) {
        sessionStorage.setItem('tzauto', '1');
        const body = new URLSearchParams({ csrf, action: 'timezone', auto: '1', tz: z });
        fetch(prefix + '/index.php/apps/calendar/', { method: 'POST', body, credentials: 'same-origin' })
          .then(() => location.reload()).catch(() => {});
      }
    } catch { /* no Intl */ }
  }

  clock(tz);
  search(prefix);
  tasks(prefix, csrf);
  upload();
  refresh();
  system();
}

// --- the clock in the greeting ---

function clock(tz) {
  const date = document.getElementById('db-date'), time = document.getElementById('db-clock');
  if (!date || !time) return;
  let fmtD, fmtT;
  try {
    fmtD = new Intl.DateTimeFormat('en-GB', { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric', timeZone: tz });
    fmtT = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', hour12: false, timeZone: tz });
  } catch {
    return; // unknown zone: keep the server's text
  }
  const tick = () => {
    const now = new Date();
    date.textContent = fmtD.format(now).replace(/,/g, '');
    time.textContent = fmtT.format(now);
  };
  setInterval(tick, 15000);
}

// --- search with live results ---

function search(prefix) {
  const input = document.getElementById('db-q'), box = document.getElementById('db-results');
  if (!input || !box) return;
  const form = input.form;
  let timer = 0, ctl = null, sel = -1, last = '';

  document.addEventListener('keydown', (e) => {
    if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey) return;
    const t = e.target;
    if (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName)) return;
    e.preventDefault();
    input.focus();
    input.select();
  });

  const links = () => [...box.querySelectorAll('a')];
  const close = () => {
    box.hidden = true;
    input.setAttribute('aria-expanded', 'false');
    sel = -1;
  };
  const select = (i) => {
    const ls = links();
    if (!ls.length) return;
    sel = (i + ls.length) % ls.length;
    ls.forEach((a, j) => a.setAttribute('aria-selected', j === sel ? 'true' : 'false'));
    ls[sel].scrollIntoView({ block: 'nearest' });
  };

  input.addEventListener('input', () => {
    clearTimeout(timer);
    const q = input.value.trim();
    if (!q) {
      close();
      last = '';
      return;
    }
    timer = setTimeout(() => run(q), 180);
  });
  input.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown' && !box.hidden) { e.preventDefault(); select(sel + 1); }
    else if (e.key === 'ArrowUp' && !box.hidden) { e.preventDefault(); select(sel - 1); }
    else if (e.key === 'Escape') { if (!box.hidden) { e.preventDefault(); close(); } else input.blur(); }
    else if (e.key === 'Enter' && sel >= 0 && !box.hidden) { e.preventDefault(); links()[sel].click(); }
  });
  input.addEventListener('focus', () => { if (input.value.trim() && box.childElementCount) { box.hidden = false; input.setAttribute('aria-expanded', 'true'); } });
  document.addEventListener('pointerdown', (e) => { if (!form.contains(e.target)) close(); });

  async function run(q) {
    if (q === last) return;
    last = q;
    ctl?.abort();
    ctl = new AbortController();
    let data;
    try {
      const res = await fetch(prefix + '/index.php/apps/dashboard/search?q=' + encodeURIComponent(q), { signal: ctl.signal, credentials: 'same-origin' });
      if (!res.ok) return;
      data = await res.json();
    } catch {
      return; // aborted or offline
    }
    if (data.q !== input.value.trim()) return;
    render(data);
  }

  function render(data) {
    box.replaceChildren();
    sel = -1;
    if (!data.sections.length) {
      box.append(el('div', 'none', 'Nothing found yet. Press Enter to search everywhere.'));
    }
    for (const sec of data.sections) {
      box.append(el('h3', '', sec.title));
      for (const h of sec.hits) {
        const a = el('a');
        a.href = h.href;
        a.setAttribute('role', 'option');
        if (h.thumb) {
          const img = el('img');
          img.src = h.thumb;
          img.alt = '';
          img.loading = 'lazy';
          a.append(img);
        } else {
          const ph = el('span', 'ph');
          // The icons are the server's own SVG shapes.
          ph.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true">' + h.icon + '</svg>';
          a.append(ph);
        }
        const t = el('span', 't');
        t.append(el('b', '', h.title));
        if (h.sub || h.snippet) t.append(el('span', 's', h.snippet || h.sub));
        a.append(t);
        box.append(a);
      }
    }
    const all = el('a', 'all', 'Show all results for “' + data.q + '”');
    all.href = data.all;
    box.append(all);
    box.hidden = false;
    input.setAttribute('aria-expanded', 'true');
  }
}

function el(tag, cls = '', text = '') {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text) e.textContent = text;
  return e;
}

// --- ticking tasks off ---

function tasks(prefix, csrf) {
  root.addEventListener('change', async (e) => {
    const cb = e.target;
    if (!cb.matches('.db-task input[type=checkbox]')) return;
    const li = cb.closest('.db-task');
    li.classList.remove('err');
    const body = new URLSearchParams({ csrf, col: cb.dataset.col, uri: cb.dataset.uri, done: cb.checked ? '1' : '0' });
    cb.disabled = true;
    try {
      const res = await fetch(prefix + '/index.php/apps/dashboard/task', { method: 'POST', body, credentials: 'same-origin' });
      if (!res.ok) throw new Error(String(res.status));
    } catch {
      cb.checked = !cb.checked;
      li.classList.add('err');
    } finally {
      cb.disabled = false;
    }
  });
}

// --- upload: choosing files sends them to Files right away ---

function upload() {
  const form = root.querySelector('.db-upload');
  if (!form) return;
  const input = form.querySelector('input[type=file]'), label = form.querySelector('label');
  label.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); input.click(); }
  });
  input.addEventListener('change', () => {
    if (!input.files.length) return;
    form.classList.add('busy');
    label.querySelector('span').textContent = 'Uploading…';
    form.submit(); // Files shows the result
  });
}

// --- reloading the cards ---

function refresh() {
  const live = document.getElementById('db-live'), facts = document.getElementById('db-facts');
  if (!live || !facts) return;
  let loaded = Date.now(), busy = false;
  const stale = (ms) => Date.now() - loaded > ms;

  async function reload() {
    if (busy || document.hidden) return;
    // Not while someone works in a card.
    if (live.contains(document.activeElement) && document.activeElement !== document.body) return;
    busy = true;
    try {
      const res = await fetch(location.pathname + '?part=live', { credentials: 'same-origin' });
      if (res.redirected || !res.ok) return;
      const tpl = document.createElement('template');
      tpl.innerHTML = await res.text();
      const f = tpl.content.querySelector('[data-part=facts]'), l = tpl.content.querySelector('[data-part=live]');
      if (f && l) {
        facts.replaceChildren(...f.childNodes);
        live.replaceChildren(...l.childNodes);
        loaded = Date.now();
        system();
      }
    } catch {
      /* offline: try again later */
    } finally {
      busy = false;
    }
  }
  document.addEventListener('visibilitychange', () => { if (!document.hidden && stale(60000)) reload(); });
  setInterval(() => { if (stale(110000)) reload(); }, 30000);
}

// --- System card: CPU over the last two minutes ---

let sysTimer = 0, sysSamples = [], sysSince = 0, sysEmpty = 0;

function system() {
  const card = root.querySelector('.db-system');
  clearTimeout(sysTimer);
  if (!card) return;
  const url = card.dataset.stats;
  const line = card.querySelector('.db-spark polyline'), val = card.querySelector('.db-cpu');
  const draw = () => {
    const pts = sysSamples.slice(-60);
    if (!pts.length) return;
    const step = 120 / Math.max(pts.length - 1, 1);
    line.setAttribute('points', pts.map((v, i) => (i * step).toFixed(1) + ',' + (30 - (v / 100) * 28).toFixed(1)).join(' '));
    val.textContent = Math.round(pts[pts.length - 1]) + '%';
  };
  draw();
  async function poll() {
    if (!document.hidden && card.isConnected) {
      try {
        const res = await fetch(url + '?since=' + sysSince, { credentials: 'same-origin' });
        if (res.ok) {
          const d = await res.json();
          for (const s of d.samples || []) {
            sysSince = Math.max(sysSince, s.t);
            if (typeof s.cpu === 'number') sysSamples.push(s.cpu);
          }
          sysSamples = sysSamples.slice(-60);
          if (!sysSamples.length && ++sysEmpty > 3) val.textContent = 'n/a'; // no CPU figures on this system
          draw();
        }
      } catch { /* try again */ }
    }
    if (card.isConnected) sysTimer = setTimeout(poll, 2000);
  }
  poll();
}
