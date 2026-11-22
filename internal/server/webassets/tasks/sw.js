// Service worker: keeps the app files so the board opens offline. Task data
// is not cached here; the app keeps it in IndexedDB and syncs it itself.
const CACHE = 'gonext-tasks-__VERSION__';
const FILES = ['./', 'app.mjs', 'board.mjs', 'store.mjs', 'md.mjs', 'app.css', 'manifest.webmanifest', 'icon-180.png', 'icon-192.png', 'icon-512.png'];

self.addEventListener('install', (e) => {
  e.waitUntil(caches.open(CACHE).then((c) => c.addAll(FILES)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', (e) => {
  e.waitUntil((async () => {
    for (const k of await caches.keys()) if (k.startsWith('gonext-tasks-') && k !== CACHE) await caches.delete(k);
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url);
  const scope = new URL(self.registration.scope);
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
