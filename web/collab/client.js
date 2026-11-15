// Collaboration client shared by the Documents and Sheets editors.
//
// The document lives in a Y.Doc. Local changes are pushed to the server in
// small batches; the server numbers them and sends every update (including
// our own) back over Server-Sent Events, so `lastSeq` always means "all
// updates up to here are in this doc". Saving sends the rendered file plus
// the full CRDT state, which lets the server shorten its update log.
import * as Y from 'yjs';
import * as awarenessProtocol from 'y-protocols/awareness';

export function toB64(u8) {
  let s = '';
  for (let i = 0; i < u8.length; i += 0x8000) s += String.fromCharCode.apply(null, u8.subarray(i, i + 0x8000));
  return btoa(s);
}

export function fromB64(b64) {
  const s = atob(b64);
  const u8 = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) u8[i] = s.charCodeAt(i);
  return u8;
}

const COLORS = ['#e8590c', '#2b8a3e', '#1971c2', '#c2255c', '#6741d9', '#0c8599', '#e67700', '#5c940d', '#ae3ec9', '#d6336c'];

export function colorFor(name) {
  let h = 0;
  for (const c of name) h = (h * 31 + c.charCodeAt(0)) >>> 0;
  return COLORS[h % COLORS.length];
}

/**
 * options:
 *   api       URL prefix of the collaboration API (ending in "/")
 *   file      file id
 *   csrf      request token
 *   user      {name, color}
 *   seed(content, init): Y.Doc          builds a document from the file
 *   serialize(doc: Y.Doc): string       renders the file to save
 *   onReady(info)                       first sync done (info: init event)
 *   onStatus(status, detail)            "connecting" | "online" | "offline" | "saving" | "saved" | "unsaved" | "error"
 *   onReset(kind)                       "reset" (changed elsewhere) | "deleted" | "stale"
 *   onPeers(list)                       [{clientID, name, color, ...state}]
 *   fetch, EventSource                  optional replacements (tests)
 */
export class Collab {
  constructor(options) {
    this.o = options;
    this.doc = new Y.Doc();
    this.awareness = new awarenessProtocol.Awareness(this.doc);
    this.awareness.setLocalStateField('user', options.user);
    this.client = String(this.doc.clientID);
    this.epoch = 0;
    this.lastSeq = 0;
    this.savedSeq = 0;
    this.ready = false;
    this.canWrite = false;
    this.pending = [];
    this.pushing = false;
    this.dirty = false;
    this.changeCounter = 0;
    this.saveTimer = null;
    this.firstChange = 0;
    this.closed = false;

    this.doc.on('update', (update, origin) => {
      if (origin === 'remote' || !this.ready || !this.canWrite) return;
      this.pending.push(update);
      this.changeCounter++;
      this.markDirty();
      this.flushSoon();
    });
    this.awareness.on('update', ({ added, updated, removed }, origin) => {
      if (origin === 'local') this.sendAwarenessSoon();
      this.emitPeers();
    });
    // Awareness entries time out after 30 s without a refresh.
    this.awarenessTimer = setInterval(() => this.sendAwareness(), 15000);
    window.addEventListener('pagehide', () => this.flushOnExit());
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'hidden') this.flushOnExit();
    });
    this.connect();
  }

  status(s, detail) {
    this.o.onStatus && this.o.onStatus(s, detail);
  }

  url(name) {
    return this.o.api + name;
  }

  connect() {
    this.status('connecting');
    const ES = this.o.EventSource || EventSource;
    const es = new ES(this.url('events?file=' + this.o.file + '&client=' + this.client));
    this.es = es;
    es.addEventListener('init', (e) => this.onInit(JSON.parse(e.data)));
    es.addEventListener('update', (e) => {
      const m = JSON.parse(e.data);
      Y.applyUpdate(this.doc, fromB64(m.data), 'remote');
      if (m.seq > this.lastSeq) this.lastSeq = m.seq;
    });
    es.addEventListener('awareness', (e) => {
      const m = JSON.parse(e.data);
      awarenessProtocol.applyAwarenessUpdate(this.awareness, fromB64(m.data), 'remote');
    });
    es.addEventListener('leave', (e) => {
      const m = JSON.parse(e.data);
      awarenessProtocol.removeAwarenessStates(this.awareness, [Number(m.client)], 'remote');
    });
    es.addEventListener('saved', (e) => {
      const m = JSON.parse(e.data);
      if (m.seq > this.savedSeq) this.savedSeq = m.seq;
    });
    es.addEventListener('reset', () => this.reset('reset'));
    es.addEventListener('deleted', () => this.reset('deleted'));
    es.onerror = () => {
      if (this.closed) return;
      if (es.readyState === ES.CLOSED) {
        // The server refused the stream (logged out, file gone): retry slowly.
        this.status('offline');
        setTimeout(() => !this.closed && this.connect(), 5000);
      } else {
        this.status('offline');
      }
    };
  }

  reset(kind) {
    if (this.closed) return;
    this.close();
    this.o.onReset && this.o.onReset(kind);
  }

  close() {
    this.closed = true;
    this.es && this.es.close();
    clearInterval(this.awarenessTimer);
  }

  async onInit(init) {
    if (this.ready && init.epoch !== this.epoch) return this.reset('reset');
    const first = !this.ready;
    this.epoch = init.epoch;
    this.canWrite = init.canWrite;
    this.savedSeq = init.savedSeq;
    const server = new Y.Doc();
    for (const u of init.updates) {
      const b = fromB64(u);
      Y.applyUpdate(this.doc, b, 'remote');
      Y.applyUpdate(server, b);
    }
    this.lastSeq = init.seq;
    if (!init.seeded) {
      const seeded = this.o.seed(init.content || '', init);
      const update = Y.encodeStateAsUpdate(seeded);
      if (this.canWrite) {
        const res = await this.post('push', { epoch: this.epoch, seed: true, updates: [toB64(update)] });
        if (res.ok) {
          Y.applyUpdate(this.doc, update, 'remote');
        } else if (res.status !== 409) {
          this.status('error', res.error);
        }
        // 409: someone else seeded first; their update arrives as a message.
      } else {
        Y.applyUpdate(this.doc, update, 'remote'); // read only: local copy
      }
    } else if (!first && this.canWrite) {
      // Reconnected: send whatever the server missed while we were away.
      const diff = Y.encodeStateAsUpdate(this.doc, Y.encodeStateVector(server));
      this.pending.push(diff);
      this.flushSoon();
    }
    server.destroy();
    this.ready = true;
    this.status(this.canWrite ? (this.dirty ? 'unsaved' : 'online') : 'readonly');
    if (first) {
      this.o.onReady && this.o.onReady(init);
      // Changes stored but never written to the file (an editor closed early).
      if (this.canWrite && init.seeded && init.seq > init.savedSeq) this.markDirty();
    }
    this.sendAwareness();
  }

  async post(name, body, keepalive) {
    try {
      const res = await (this.o.fetch || fetch)(this.url(name), {
        method: 'POST',
        credentials: 'same-origin',
        keepalive: !!keepalive,
        headers: { 'Content-Type': 'application/json', requesttoken: this.o.csrf },
        body: JSON.stringify(Object.assign({ file: this.o.file }, body)),
      });
      const data = await res.json().catch(() => ({}));
      return { ok: res.ok, status: res.status, error: data.error, data };
    } catch (err) {
      return { ok: false, status: 0, error: err.message };
    }
  }

  flushSoon() {
    if (this.flushTimer) return;
    this.flushTimer = setTimeout(() => {
      this.flushTimer = null;
      this.flush();
    }, 60);
  }

  async flush() {
    if (this.pushing || !this.pending.length || this.closed) return;
    this.pushing = true;
    const batch = this.pending;
    this.pending = [];
    const update = batch.length === 1 ? batch[0] : Y.mergeUpdates(batch);
    const res = await this.post('push', { epoch: this.epoch, updates: [toB64(update)] });
    this.pushing = false;
    if (res.ok) {
      if (this.pending.length) this.flushSoon();
      return;
    }
    if (res.status === 409) return this.reset('stale');
    if (res.status === 403 || res.status === 404 || res.status === 413) {
      this.status('error', res.error);
      return;
    }
    // Network trouble: keep the changes and try again.
    this.pending.unshift(update);
    this.status('offline');
    setTimeout(() => this.flush(), 3000);
  }

  markDirty() {
    if (!this.canWrite) return;
    if (!this.dirty) this.firstChange = Date.now();
    this.dirty = true;
    this.status('unsaved');
    clearTimeout(this.saveTimer);
    // Save 1.5 s after typing stops, but at least every 10 s while typing.
    const wait = Math.max(0, Math.min(1500, this.firstChange + 10000 - Date.now()));
    this.saveTimer = setTimeout(() => this.save(), wait);
  }

  async save(keepalive) {
    if (!this.dirty || !this.canWrite || this.closed && !keepalive) return;
    if (this.saving) {
      this.saveAgain = true;
      return;
    }
    if (this.pending.length || this.pushing || this.lastSeq < 1) {
      // Our changes must be stored (numbered) before the state can replace them.
      this.saveTimer = setTimeout(() => this.save(), 300);
      return;
    }
    this.saving = true;
    const counter = this.changeCounter;
    this.status('saving');
    const body = {
      epoch: this.epoch,
      seq: this.lastSeq,
      state: toB64(Y.encodeStateAsUpdate(this.doc)),
      content: this.o.serialize(this.doc),
    };
    const res = await this.post('save', body, keepalive);
    this.saving = false;
    if (res.ok) {
      if (counter === this.changeCounter) {
        this.dirty = false;
        this.status('saved');
      } else {
        this.markDirty();
      }
    } else if (res.status === 409) {
      return this.reset('stale');
    } else {
      this.status(res.status === 0 ? 'offline' : 'error', res.error);
      this.saveTimer = setTimeout(() => this.save(), 5000);
    }
    if (this.saveAgain) {
      this.saveAgain = false;
      this.save();
    }
  }

  flushOnExit() {
    if (!this.dirty || this.closed) return;
    this.flush();
    this.save(true);
  }

  sendAwarenessSoon() {
    if (this.awTimer) return;
    this.awTimer = setTimeout(() => {
      this.awTimer = null;
      this.sendAwareness();
    }, 80);
  }

  sendAwareness() {
    if (!this.ready || this.closed) return;
    const u = awarenessProtocol.encodeAwarenessUpdate(this.awareness, [this.doc.clientID]);
    this.post('awareness', { client: this.client, data: toB64(u) });
  }

  emitPeers() {
    if (!this.o.onPeers) return;
    const list = [];
    this.awareness.getStates().forEach((st, id) => {
      if (id !== this.doc.clientID && st.user) list.push(Object.assign({ clientID: id }, st));
    });
    this.o.onPeers(list);
  }
}

export { Y };
