// Talanor website: theme switch, repository links, starfield, scroll
// reveals, app filter, code tabs and copy buttons. No dependencies.

const root = document.documentElement;
root.classList.add('js');
const reduced = matchMedia('(prefers-reduced-motion: reduce)').matches;

// ---- theme --------------------------------------------------------------
for (const b of document.querySelectorAll('[data-theme-toggle]')) {
  b.addEventListener('click', (e) => {
    const next = root.dataset.theme === 'light' ? 'dark' : 'light';
    const apply = () => {
      root.dataset.theme = next;
      document.querySelector('meta[name="theme-color"]').content = next === 'light' ? '#F2F5FA' : '#0E1626';
      try { localStorage.setItem('talanor.site.theme', next); } catch {}
    };
    if (!document.startViewTransition || reduced) return apply();
    const r = b.getBoundingClientRect();
    const x = r.left + r.width / 2, y = r.top + r.height / 2;
    const end = Math.hypot(Math.max(x, innerWidth - x), Math.max(y, innerHeight - y));
    document.startViewTransition(apply).ready.then(() => {
      root.animate({ clipPath: [`circle(0 at ${x}px ${y}px)`, `circle(${end}px at ${x}px ${y}px)`] },
        { duration: 550, easing: 'cubic-bezier(.65,0,.35,1)', pseudoElement: '::view-transition-new(root)' });
    });
  });
}

// ---- repository links ---------------------------------------------------
// From <meta name="talanor-repo">, else from the GitHub Pages address.
function repoURL() {
  const m = document.querySelector('meta[name="talanor-repo"]')?.content.trim();
  if (m) return m.replace(/\/$/, '');
  const host = location.hostname.match(/^([^.]+)\.github\.io$/i);
  if (!host) return '';
  const repo = location.pathname.split('/').filter(Boolean)[0];
  return `https://github.com/${host[1]}/${repo || `${host[1]}.github.io`}`;
}
const repo = repoURL();
if (repo) {
  for (const a of document.querySelectorAll('[data-repo-link]')) a.href = repo + (a.dataset.repoPath || '');
  for (const s of document.querySelectorAll('.repo-url')) s.textContent = repo + '.git';
}

// ---- install command ----------------------------------------------------
// install.sh is served next to this page.
const installURL = new URL('install.sh', location.origin + location.pathname).href;
for (const s of document.querySelectorAll('[data-install-url]')) s.textContent = installURL;

// ---- header -------------------------------------------------------------
const top = document.querySelector('.top');
const onScroll = () => top.classList.toggle('scrolled', scrollY > 8);
addEventListener('scroll', onScroll, { passive: true });
onScroll();

// Highlight the section in view.
const navLinks = new Map([...document.querySelectorAll('.top-nav a')].map((a) => [a.hash.slice(1), a]));
const spy = new IntersectionObserver((entries) => {
  for (const e of entries) {
    if (!e.isIntersecting) continue;
    for (const a of navLinks.values()) a.classList.remove('on');
    navLinks.get(e.target.id)?.classList.add('on');
  }
}, { rootMargin: '-45% 0px -50% 0px' });
for (const id of navLinks.keys()) { const el = document.getElementById(id); if (el) spy.observe(el); }

// ---- reveal on scroll ---------------------------------------------------
const io = new IntersectionObserver((entries) => {
  for (const e of entries) if (e.isIntersecting) { e.target.classList.add('in'); io.unobserve(e.target); }
}, { rootMargin: '0px 0px -8% 0px' });
// Stagger siblings that come into view together.
for (const parent of new Set([...document.querySelectorAll('.reveal')].map((el) => el.parentElement))) {
  [...parent.children].filter((c) => c.classList.contains('reveal')).forEach((c, i) => c.style.setProperty('--d', `${Math.min(i, 8) * 60}ms`));
}
for (const el of document.querySelectorAll('.reveal')) io.observe(el);

// ---- app filter ---------------------------------------------------------
const tabs = document.querySelectorAll('.tabs [data-filter]');
for (const t of tabs) {
  t.addEventListener('click', () => {
    for (const o of tabs) o.setAttribute('aria-selected', String(o === t));
    const f = t.dataset.filter;
    let n = 0;
    for (const app of document.querySelectorAll('.app')) {
      app.hidden = f !== 'all' && !app.dataset.group.split(' ').includes(f);
      app.classList.remove('pop');
      if (app.hidden) continue;
      app.classList.add('in'); // shown at once, even if it never scrolled into view
      app.style.setProperty('--pd', `${Math.min(n++, 8) * 40}ms`);
      void app.offsetWidth; // restart the animation
      app.classList.add('pop');
    }
  });
}
// Light follows the pointer across app cards.
for (const app of document.querySelectorAll('.app')) {
  app.addEventListener('pointermove', (e) => {
    const r = app.getBoundingClientRect();
    app.style.setProperty('--mx', `${e.clientX - r.left}px`);
    app.style.setProperty('--my', `${e.clientY - r.top}px`);
  });
}

// ---- code tabs + copy buttons -------------------------------------------
for (const box of document.querySelectorAll('[data-tabs]')) {
  const btns = box.querySelectorAll('.code-tabs button');
  const panes = box.querySelectorAll('pre');
  btns.forEach((b, i) => b.addEventListener('click', () => {
    btns.forEach((o, j) => o.setAttribute('aria-selected', String(i === j)));
    panes.forEach((p, j) => { p.hidden = i !== j; });
  }));
}
const copyIcon = '<svg class="i"><use href="#i-copy"/></svg>';
const okIcon = '<svg class="i"><use href="#i-check"/></svg>';
for (const box of document.querySelectorAll('.codebox')) {
  const b = document.createElement('button');
  b.className = 'copy'; b.type = 'button'; b.setAttribute('aria-label', 'Copy'); b.innerHTML = copyIcon;
  b.addEventListener('click', () => {
    const pre = [...box.querySelectorAll('pre')].find((p) => !p.hidden);
    copy(b, pre.innerText.trim());
  });
  box.append(b);
}
for (const b of document.querySelectorAll('[data-copy]')) b.addEventListener('click', () => copy(b, b.dataset.copy));
for (const b of document.querySelectorAll('[data-copy-install]')) b.addEventListener('click', () => copy(b, `curl -fsSL ${installURL} | bash`));
async function copy(btn, text) {
  try { await navigator.clipboard.writeText(text); } catch { return; }
  btn.classList.add('done'); btn.innerHTML = okIcon;
  setTimeout(() => { btn.classList.remove('done'); btn.innerHTML = copyIcon; }, 1600);
}

// ---- hero miniature: clock and typed search -----------------------------
const clock = document.getElementById('mini-clock');
if (clock) {
  const tick = () => {
    const d = new Date();
    clock.textContent = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    clock.nextSibling.textContent = ' · ' + d.toLocaleDateString([], { weekday: 'long' });
    const h = d.getHours();
    clock.parentElement.previousElementSibling.textContent = `Good ${h < 5 ? 'evening' : h < 12 ? 'morning' : h < 18 ? 'afternoon' : 'evening'}, Alex`;
  };
  tick(); setInterval(tick, 15000);
}
const typed = document.querySelector('.typed');
if (typed) {
  const words = typed.dataset.words.split('|');
  if (reduced) typed.textContent = words[0];
  else (async () => {
    const wait = (ms) => new Promise((r) => setTimeout(r, ms));
    for (let n = 0; ; n++) {
      const w = words[n % words.length];
      for (let i = 1; i <= w.length; i++) { typed.textContent = w.slice(0, i); await wait(70 + Math.random() * 60); }
      await wait(1800);
      for (let i = w.length; i >= 0; i--) { typed.textContent = w.slice(0, i); await wait(28); }
      await wait(400);
    }
  })();
}

// ---- starfield ----------------------------------------------------------
const canvas = document.getElementById('stars');
const ctx = canvas.getContext('2d');
let stars = [], w = 0, h = 0, dpr = 1;
function resize() {
  dpr = Math.min(devicePixelRatio || 1, 2);
  w = innerWidth; h = innerHeight;
  canvas.width = w * dpr; canvas.height = h * dpr;
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  const n = Math.round(w * h / 9000);
  stars = Array.from({ length: n }, () => ({
    x: Math.random() * w, y: Math.random() * h,
    r: Math.random() < .08 ? 1.3 : Math.random() * .8 + .2,
    a: Math.random() * .6 + .15, p: Math.random() * Math.PI * 2, s: Math.random() * .8 + .2,
    z: Math.random() * .6 + .2,
    amber: Math.random() < .05,
  }));
}
function draw(t) {
  ctx.clearRect(0, 0, w, h);
  const rgb = getComputedStyle(root).getPropertyValue('--star').trim();
  const light = root.dataset.theme === 'light';
  const off = scrollY;
  for (const s of stars) {
    const tw = reduced ? 1 : .65 + .35 * Math.sin(t / 1000 * s.s + s.p);
    let y = (s.y - off * s.z * .15) % h; if (y < 0) y += h;
    ctx.globalAlpha = s.a * tw * (light ? .35 : 1);
    ctx.fillStyle = s.amber ? '#F5A623' : `rgb(${rgb})`;
    ctx.beginPath(); ctx.arc(s.x, y, s.r, 0, Math.PI * 2); ctx.fill();
  }
  if (!reduced && !document.hidden) requestAnimationFrame(draw);
}
resize();
addEventListener('resize', () => { resize(); if (reduced) draw(0); });
document.addEventListener('visibilitychange', () => { if (!document.hidden && !reduced) requestAnimationFrame(draw); });
if (reduced) { draw(0); addEventListener('scroll', () => draw(0), { passive: true }); }
else requestAnimationFrame(draw);
