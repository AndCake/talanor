// Service worker: keeps the app files so the board opens offline. Task data
// is not cached here; the app keeps it in IndexedDB and syncs it itself.
const CACHE = 'talanor-tasks-__VERSION__';
const FILES = ['./', 'app.mjs', 'board.mjs', 'store.mjs', 'md.mjs', 'app.css', 'manifest.webmanifest', 'icon-180.png', 'icon-192.png', 'icon-512.png'];
// The theme of all pages: not part of the app's version, so always asked
// from the network first, the copy only for when there is no connection.
const SHARED = ['../../core/theme.css', '../../core/theme.js'];
const sharedPaths = SHARED.map((f) => new URL(f, self.location).pathname);

self.addEventListener('install', (e) => {
  e.waitUntil(caches.open(CACHE).then((c) => c.addAll(FILES).then(() => Promise.allSettled(SHARED.map((f) => c.add(f))))).then(() => self.skipWaiting()));
});

self.addEventListener('activate', (e) => {
  e.waitUntil((async () => {
    for (const k of await caches.keys()) if (/^(talanor|gonext)-tasks-/.test(k) && k !== CACHE) await caches.delete(k);
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url);
  const scope = new URL(self.registration.scope);
  if (e.request.method === 'GET' && url.origin === scope.origin && sharedPaths.includes(url.pathname)) {
    const key = SHARED[sharedPaths.indexOf(url.pathname)];
    e.respondWith((async () => {
      const cache = await caches.open(CACHE);
      try {
        const res = await fetch(e.request, { cache: 'no-cache' });
        if (res.ok) cache.put(key, res.clone());
        return res;
      } catch {
        const hit = await cache.match(key);
        if (hit) return hit;
        throw new Error('offline');
      }
    })());
    return;
  }
  if (e.request.method !== 'GET' || url.origin !== scope.origin || !url.pathname.startsWith(scope.pathname)) return;
  const rel = url.pathname.slice(scope.pathname.length);
  if (rel.startsWith('api/')) return;
  const key = e.request.mode === 'navigate' || rel === '' || rel === 'index.html' ? './' : rel;
  if (!FILES.includes(key)) return;
  e.respondWith((async () => {
    const cache = await caches.open(CACHE);
    const hit = await cache.match(key);
    if (hit) return hit;
    const res = await fetch(e.request);
    if (res.ok) cache.put(key, res.clone());
    return res;
  })());
});
