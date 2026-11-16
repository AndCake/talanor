// Service worker: keeps the app files so it starts quickly (and shows its
// frame offline), and shows push notifications for mentions and direct
// messages. Messages themselves always come from the server.
const CACHE = 'gonext-chat-__VERSION__';
const FILES = ['./', 'app.mjs', 'md.mjs', 'ui.mjs', 'huddle.mjs', 'sounds.mjs', 'app.css', 'manifest.webmanifest', 'icon-32.png', 'icon-180.png', 'icon-192.png'];

self.addEventListener('install', (e) => {
  e.waitUntil(caches.open(CACHE).then((c) => c.addAll(FILES)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', (e) => {
  e.waitUntil((async () => {
    for (const k of await caches.keys()) if (k.startsWith('gonext-chat-') && k !== CACHE) await caches.delete(k);
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url);
  const scope = new URL(self.registration.scope);
  if (e.request.method !== 'GET' || url.origin !== scope.origin || !url.pathname.startsWith(scope.pathname)) return;
  const rel = url.pathname.slice(scope.pathname.length);
  if (rel.startsWith('api/') || rel.startsWith('join/')) return;
  const key = e.request.mode === 'navigate' || rel === '' || rel === 'index.html' ? './' : rel;
  if (!FILES.includes(key)) return;
  e.respondWith((async () => {
    // Network first for the page (it redirects to the login when logged
    // out), cache first for the other files (their cache is versioned).
    const cache = await caches.open(CACHE);
    if (key === './') {
      try {
        const res = await fetch(e.request);
        if (res.ok && !res.redirected) cache.put(key, res.clone());
        return res;
      } catch {
        const hit = await cache.match(key);
        if (hit) return hit;
        throw new Error('offline');
      }
    }
    const hit = await cache.match(key);
    if (hit) return hit;
    const res = await fetch(e.request);
    if (res.ok) cache.put(key, res.clone());
    return res;
  })());
});

self.addEventListener('push', (e) => {
  let data = {};
  try { data = e.data ? e.data.json() : {}; } catch { data = { title: 'New message', body: e.data && e.data.text() }; }
  e.waitUntil((async () => {
    // Skip the notification when the conversation is already on screen.
    const wins = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    for (const w of wins) {
      if (w.visibilityState === 'visible' && w.focused && data.room && w.url.endsWith('#room=' + data.room)) return;
    }
    await self.registration.showNotification(data.title || 'New message', {
      body: data.body || '', tag: data.tag, renotify: true, icon: 'icon-192.png', badge: 'icon-192.png',
      data: { url: data.url || './' },
    });
  })());
});

self.addEventListener('notificationclick', (e) => {
  e.notification.close();
  const target = new URL(e.notification.data && e.notification.data.url || './', self.registration.scope).href;
  e.waitUntil((async () => {
    const wins = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    for (const w of wins) {
      if (w.url.startsWith(self.registration.scope)) {
        await w.focus();
        w.postMessage({ type: 'open', url: target });
        return;
      }
    }
    await self.clients.openWindow(target);
  })());
});
