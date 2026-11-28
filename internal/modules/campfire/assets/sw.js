// Service worker: keeps a copy of the app files so the app opens offline,
// and shows push notifications. The files always come from the network
// first (the server answers "not modified" when nothing changed), so a new
// version is picked up by the next start or reload; the page itself checks
// the server's version and reloads when it changed (app.mjs).
const CACHE = 'talanor-chat-__VERSION__';
const FILES = ['./', 'app.mjs', 'md.mjs', 'ui.mjs', 'huddle.mjs', 'sounds.mjs', 'app.css', 'manifest.webmanifest', 'icon-32.png', 'icon-180.png', 'icon-192.png',
  '../../core/theme.css', '../../core/theme.js'];
const sharedPaths = FILES.filter((f) => f.startsWith('../')).map((f) => new URL(f, self.location).pathname);

self.addEventListener('install', (e) => {
  // One missing file (or the page redirecting to the login) must not stop
  // the update; the page is stored when it is opened.
  e.waitUntil((async () => {
    const cache = await caches.open(CACHE);
    await Promise.allSettled(FILES.filter((f) => f !== './').map(async (f) => {
      const res = await fetch(f, { cache: 'no-cache' });
      if (res.ok) await cache.put(f, res);
    }));
    await self.skipWaiting();
  })());
});

self.addEventListener('activate', (e) => {
  e.waitUntil((async () => {
    for (const k of await caches.keys()) if (/^(talanor|gonext)-chat-/.test(k) && k !== CACHE) await caches.delete(k);
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url);
  const scope = new URL(self.registration.scope);
  if (e.request.method !== 'GET' || url.origin !== scope.origin) return;
  let key;
  if (sharedPaths.includes(url.pathname)) {
    key = '../../core/' + url.pathname.split('/').pop(); // the theme of all pages
  } else {
    if (!url.pathname.startsWith(scope.pathname)) return;
    const rel = url.pathname.slice(scope.pathname.length);
    if (rel.startsWith('api/') || rel.startsWith('join/')) return;
    key = e.request.mode === 'navigate' || rel === '' || rel === 'index.html' ? './' : rel;
  }
  if (!FILES.includes(key)) return;
  e.respondWith((async () => {
    // Network first (the page redirects to the login when logged out); the
    // copy is only for when there is no connection.
    const cache = await caches.open(CACHE);
    try {
      const res = await fetch(e.request, key === './' ? undefined : { cache: 'no-cache' });
      if (res.ok && !res.redirected) cache.put(key, res.clone());
      return res;
    } catch {
      const hit = await cache.match(key);
      if (hit) return hit;
      throw new Error('offline');
    }
  })());
});

self.addEventListener('push', (e) => {
  let data = {};
  try { data = e.data ? e.data.json() : {}; } catch { data = { title: 'New message', body: e.data && e.data.text() }; }
  e.waitUntil((async () => {
    // Skip the notification when the chat is on screen on this device: the
    // page plays a sound for it (as set for the room).
    // Notifications of other apps (reminders, shares) always show.
    const wins = data.always ? [] : await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    for (const w of wins) {
      if (w.visibilityState === 'visible' && w.url.startsWith(self.registration.scope)) return;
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
    // Links to other apps (a calendar event, a shared folder) open there.
    if (!target.startsWith(self.registration.scope)) {
      await self.clients.openWindow(target);
      return;
    }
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
