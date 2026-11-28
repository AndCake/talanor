// Offline store and sync engine.
//
// The server state of every board is kept in IndexedDB together with an
// outbox of changes not yet confirmed by the server. The UI shows the server
// state with the outbox applied (see view() in board.mjs), so changes appear
// at once and survive reloads and being offline. sync() sends the outbox and
// then fetches what changed on the server (from phones, other browsers).

import { view, coalesce } from './board.mjs';

// The name from before the rename to Talanor: the database holds changes
// made offline that are not synced yet.
const DB_NAME = 'gonext-tasks';
const API = new URL('api/', document.baseURI).pathname;
const tz = () => Intl.DateTimeFormat().resolvedOptions().timeZone || '';

function req(r) {
  return new Promise((resolve, reject) => {
    r.onsuccess = () => resolve(r.result);
    r.onerror = () => reject(r.error);
  });
}

function txDone(tx) {
  return new Promise((resolve, reject) => {
    tx.oncomplete = () => resolve();
    tx.onerror = tx.onabort = () => reject(tx.error);
  });
}

class HTTPError extends Error {
  constructor(status, msg) {
    super(msg || `HTTP ${status}`);
    this.status = status;
  }
}

export class Store extends EventTarget {
  constructor() {
    super();
    this.db = null;
    this.user = null; // {user, displayName}
    this.csrf = '';
    this.boards = []; // [{id, name, color, readOnly, owner, token}]
    this.base = new Map(); // board id → Map(uri → item)
    this.tokens = new Map(); // board id → last synced token
    this.outbox = []; // [{seq, board, type, uri, uid, kind, fields, time}]
    this.sending = new Set(); // seqs in flight
    this.status = 'idle'; // idle | syncing | offline | login | error
    this.lastError = '';
    this.running = null;
    this.again = false;
    this.retry = 0;
    this.timer = 0;
  }

  async open() {
    const open = indexedDB.open(DB_NAME, 1);
    open.onupgradeneeded = () => {
      const db = open.result;
      db.createObjectStore('meta');
      db.createObjectStore('boards', { keyPath: 'id' });
      db.createObjectStore('items', { keyPath: ['board', 'uri'] }).createIndex('board', 'board');
      db.createObjectStore('outbox', { keyPath: 'seq' });
    };
    this.db = await req(open);
    const tx = this.db.transaction(['meta', 'boards', 'items', 'outbox']);
    const [user, boards, items, outbox, tokens] = await Promise.all([
      req(tx.objectStore('meta').get('user')),
      req(tx.objectStore('boards').getAll()),
      req(tx.objectStore('items').getAll()),
      req(tx.objectStore('outbox').getAll()),
      req(tx.objectStore('meta').get('tokens')),
    ]);
    this.user = user || null;
    this.boards = boards.sort((a, b) => (a.order ?? 0) - (b.order ?? 0));
    for (const it of items) this.baseOf(it.board).set(it.uri, it);
    this.outbox = outbox;
    this.tokens = new Map(Object.entries(tokens || {}));
  }

  baseOf(board) {
    if (!this.base.has(board)) this.base.set(board, new Map());
    return this.base.get(board);
  }

  items(board) {
    return view(this.baseOf(board), this.outbox.filter((o) => o.board === board));
  }

  board(id) {
    return this.boards.find((b) => b.id === id) || null;
  }

  pending() {
    return this.outbox.length;
  }

  emit(type, detail) {
    this.dispatchEvent(new CustomEvent(type, { detail }));
  }

  setStatus(status, err = '') {
    if (this.status === status && this.lastError === err) return;
    this.status = status;
    this.lastError = err;
    this.emit('status');
  }

  // --- local changes ---

  // change queues a change: {type: create|update|delete, uri, uid, kind, fields}.
  async change(board, op) {
    op = { ...op, board, time: Math.floor(Date.now() / 1000), fields: op.fields || {} };
    // Increasing sequence numbers, also across reloads.
    op.seq = Math.max(Date.now() * 1000, ...this.outbox.map((o) => o.seq + 1));
    const tx = this.db.transaction('outbox', 'readwrite');
    const store = tx.objectStore('outbox');
    const next = coalesce(this.outbox, op, this.sending);
    // Persist the merged queue: rewrite entries of this task.
    const changed = new Set([...this.outbox, ...next].filter((o) => o.uri === op.uri && o.board === board).map((o) => o.seq));
    for (const seq of changed) {
      const o = next.find((x) => x.seq === seq);
      if (o) store.put(o);
      else store.delete(seq);
    }
    await txDone(tx);
    this.outbox = next;
    this.emit('change', { board });
    this.schedule(50);
  }

  // --- sync ---

  schedule(ms = 0) {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.sync(), ms);
  }

  async api(path, opts = {}, retried = false) {
    const url = new URL(API + path, location.origin);
    if (!path.startsWith('session')) url.searchParams.set('tz', tz());
    let res;
    try {
      res = await fetch(url, {
        ...opts,
        credentials: 'same-origin',
        cache: 'no-store',
        headers: { requesttoken: this.csrf, ...(opts.body ? { 'Content-Type': 'application/json' } : {}) },
      });
    } catch (e) {
      throw new HTTPError(0, 'offline');
    }
    if (res.status === 401 && !retried && !path.startsWith('session')) {
      await this.session();
      return this.api(path, opts, true);
    }
    if (res.status === 204) return null;
    let body = null;
    try {
      body = await res.json();
    } catch (e) {
      // Captive portals, proxies, … answer with something else.
      throw new HTTPError(res.ok ? 0 : res.status, 'unexpected response');
    }
    if (!res.ok) throw new HTTPError(res.status, body && body.error);
    return body;
  }

  async session() {
    const s = await this.api('session');
    this.csrf = s.csrf;
    if (!this.user || this.user.user !== s.user) {
      // Another account on this device: forget the previous one's data.
      if (this.user) await this.clear();
      this.user = { user: s.user, displayName: s.displayName };
      await this.putMeta('user', this.user);
      this.emit('user');
    }
  }

  async clear() {
    const tx = this.db.transaction(['meta', 'boards', 'items', 'outbox'], 'readwrite');
    for (const n of ['meta', 'boards', 'items', 'outbox']) tx.objectStore(n).clear();
    await txDone(tx);
    this.boards = [];
    this.base = new Map();
    this.tokens = new Map();
    this.outbox = [];
    this.user = null;
  }

  async putMeta(key, value) {
    const tx = this.db.transaction('meta', 'readwrite');
    tx.objectStore('meta').put(value, key);
    await txDone(tx);
  }

  // sync runs one round; calls during a round start another one after it.
  sync() {
    if (this.running) {
      this.again = true;
      return this.running;
    }
    clearTimeout(this.timer);
    this.running = (async () => {
      do {
        this.again = false;
        await this.round();
      } while (this.again && this.status !== 'offline' && this.status !== 'login');
    })().finally(() => {
      this.running = null;
    });
    return this.running;
  }

  async round() {
    if (!navigator.onLine) {
      this.setStatus('offline');
      return;
    }
    this.setStatus('syncing');
    try {
      if (!this.csrf) await this.session();
      await this.flush();
      await this.pull();
      this.retry = 0;
      this.setStatus(this.outbox.length ? 'error' : 'idle', this.outbox.length ? this.lastError : '');
    } catch (e) {
      if (e.status === 401) {
        this.setStatus('login');
        return;
      }
      const offline = e.status === 0 || e.status >= 500;
      this.setStatus(offline ? 'offline' : 'error', e.message);
      // Back off: 5s, 10s, 20s … up to 5 minutes.
      this.retry = Math.min(this.retry + 1, 7);
      this.schedule(Math.min(5000 * 2 ** (this.retry - 1), 300000));
    }
  }

  async flush() {
    const boards = [...new Set(this.outbox.map((o) => o.board))];
    for (const board of boards) {
      const ops = this.outbox.filter((o) => o.board === board);
      if (!ops.length) continue;
      ops.forEach((o) => this.sending.add(o.seq));
      let res;
      try {
        res = await this.api(`boards/${encodeURIComponent(board)}/ops`, {
          method: 'POST',
          body: JSON.stringify({ ops: ops.map((o) => ({ id: String(o.seq), type: o.type, uri: o.uri, uid: o.uid, kind: o.kind, fields: o.fields })) }),
        });
      } catch (e) {
        ops.forEach((o) => this.sending.delete(o.seq));
        if (e.status === 403 || e.status === 404) {
          // Read-only or gone: these changes can never be applied.
          await this.drop(ops.map((o) => o.seq));
          this.emit('problem', { board, message: e.status === 403 ? 'This board is read-only, your changes were discarded.' : 'This board no longer exists.' });
          continue;
        }
        throw e;
      }
      const base = this.baseOf(board);
      const tx = this.db.transaction(['items', 'outbox'], 'readwrite');
      const errors = [];
      for (const r of res.results) {
        const op = ops.find((o) => String(o.seq) === r.id);
        if (r.item) {
          base.set(r.item.uri, { ...r.item, board });
          tx.objectStore('items').put({ ...r.item, board });
        } else if (r.gone && op) {
          base.delete(op.uri);
          tx.objectStore('items').delete([board, op.uri]);
        } else if (!r.ok) {
          errors.push(r.error);
        }
      }
      for (const o of ops) tx.objectStore('outbox').delete(o.seq);
      await txDone(tx);
      const sent = new Set(ops.map((o) => o.seq));
      this.outbox = this.outbox.filter((o) => !sent.has(o.seq));
      ops.forEach((o) => this.sending.delete(o.seq));
      if (errors.length) this.emit('problem', { board, message: `The server rejected a change: ${errors[0]}` });
      this.emit('change', { board });
    }
  }

  async drop(seqs) {
    const tx = this.db.transaction('outbox', 'readwrite');
    seqs.forEach((s) => tx.objectStore('outbox').delete(s));
    await txDone(tx);
    const set = new Set(seqs);
    this.outbox = this.outbox.filter((o) => !set.has(o.seq));
  }

  async pull() {
    const { boards } = await this.api('boards');
    const ids = new Set(boards.map((b) => b.id));
    const gone = this.boards.filter((b) => !ids.has(b.id)).map((b) => b.id);
    const tx = this.db.transaction(['boards', 'items'], 'readwrite');
    tx.objectStore('boards').clear();
    boards.forEach((b, i) => tx.objectStore('boards').put({ ...b, order: i }));
    for (const id of gone) {
      for (const uri of this.baseOf(id).keys()) tx.objectStore('items').delete([id, uri]);
      this.base.delete(id);
      this.tokens.delete(id);
    }
    await txDone(tx);
    if (gone.length) await this.drop(this.outbox.filter((o) => gone.includes(o.board)).map((o) => o.seq));
    this.boards = boards;
    this.emit('boards');
    for (const b of boards) {
      if (String(this.tokens.get(b.id)) !== String(b.token)) await this.pullBoard(b.id);
    }
  }

  async pullBoard(board) {
    const since = this.tokens.get(board) || '';
    const res = await this.api(`boards/${encodeURIComponent(board)}/changes?since=${since}`);
    const base = this.baseOf(board);
    const tx = this.db.transaction(['items', 'meta'], 'readwrite');
    const items = tx.objectStore('items');
    if (res.full) {
      for (const uri of base.keys()) items.delete([board, uri]);
      base.clear();
    }
    for (const it of res.items) {
      base.set(it.uri, { ...it, board });
      items.put({ ...it, board });
    }
    for (const uri of res.deleted) {
      base.delete(uri);
      items.delete([board, uri]);
    }
    this.tokens.set(board, res.board.token);
    tx.objectStore('meta').put(Object.fromEntries(this.tokens), 'tokens');
    await txDone(tx);
    this.emit('change', { board });
  }

  // --- attachments (online only) ---

  attachmentURL(board, id, query = '') {
    return `${API}boards/${encodeURIComponent(board)}/attachments/${encodeURIComponent(id)}${query}`;
  }

  // putItem stores a card as returned by the server.
  async putItem(board, item) {
    this.baseOf(board).set(item.uri, { ...item, board });
    const tx = this.db.transaction('items', 'readwrite');
    tx.objectStore('items').put({ ...item, board });
    await txDone(tx);
    this.emit('change', { board });
  }

  // uploadAttachment sends a file and attaches it to the card. progress
  // gets the fraction sent.
  async uploadAttachment(board, uri, file, progress) {
    if (!navigator.onLine) throw new HTTPError(0, 'offline');
    if (!this.csrf) await this.session();
    const body = await new Promise((resolve, reject) => {
      const x = new XMLHttpRequest();
      x.open('POST', `${API}boards/${encodeURIComponent(board)}/attachments?card=${encodeURIComponent(uri)}`);
      x.setRequestHeader('requesttoken', this.csrf);
      x.upload.onprogress = (e) => progress?.(e.total ? e.loaded / e.total : 0);
      x.onload = () => {
        let res = null;
        try {
          res = JSON.parse(x.responseText);
        } catch (e) {
          // not JSON
        }
        if (x.status === 201 && res?.item) resolve(res);
        else reject(new HTTPError(x.status, res?.error || (x.status === 413 ? 'The file is too large.' : '')));
      };
      x.onerror = () => reject(new HTTPError(0, 'offline'));
      const fd = new FormData();
      fd.append('file', file, file.name || 'pasted image.png');
      x.send(fd);
    });
    await this.putItem(board, body.item);
    return body.item;
  }

  async deleteAttachment(board, uri, att) {
    const q = `?card=${encodeURIComponent(uri)}${att.id ? '' : `&url=${encodeURIComponent(att.url)}`}`;
    const res = await this.api(`boards/${encodeURIComponent(board)}/attachments/${encodeURIComponent(att.id || '-')}${q}`, { method: 'DELETE' });
    await this.putItem(board, res.item);
  }

  // --- comments (online only) ---

  async comments(board, cardUID) {
    return this.api(`boards/${encodeURIComponent(board)}/comments?card=${encodeURIComponent(cardUID)}`);
  }

  async addComment(board, cardUID, body) {
    const c = await this.api(`boards/${encodeURIComponent(board)}/comments`, { method: 'POST', body: JSON.stringify({ card: cardUID, body }) });
    this.countComments(board, cardUID, 1);
    return c;
  }

  async editComment(board, id, body) {
    return this.api(`boards/${encodeURIComponent(board)}/comments/${id}`, { method: 'PATCH', body: JSON.stringify({ body }) });
  }

  async deleteComment(board, cardUID, id) {
    await this.api(`boards/${encodeURIComponent(board)}/comments/${id}`, { method: 'DELETE' });
    this.countComments(board, cardUID, -1);
  }

  // countComments adjusts the card's comment count until the next sync
  // brings the server's.
  countComments(board, cardUID, delta) {
    const b = this.board(board);
    if (!b) return;
    b.comments = { ...(b.comments || {}) };
    b.comments[cardUID] = Math.max(0, (b.comments[cardUID] || 0) + delta);
    this.emit('change', { board });
  }

  // --- boards (online only) ---

  async createBoard(name) {
    const b = await this.api('boards', { method: 'POST', body: JSON.stringify({ name }) });
    await this.sync();
    return b;
  }

  async updateBoard(id, fields) {
    await this.api(`boards/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(fields) });
    await this.sync();
  }

  async deleteBoard(id) {
    await this.api(`boards/${encodeURIComponent(id)}`, { method: 'DELETE' });
    await this.sync();
  }
}
