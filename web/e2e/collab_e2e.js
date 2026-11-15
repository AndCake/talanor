// End-to-end check of real-time collaboration against a running server:
// two simulated browsers (the real client code from web/collab) edit the
// same spreadsheet and the same document, and the saved files are checked
// over WebDAV.
//
//   deno run --allow-net --allow-env e2e/collab_e2e.js http://127.0.0.1:8080 user password
//
// It creates /Documents/e2e-*.csv and e2e-*.md in the user's files.

const [base, user, pass] = Deno.args;
if (!pass) {
  console.error('usage: collab_e2e.js <server url> <user> <password>');
  Deno.exit(2);
}

const nativeFetch = globalThis.fetch;

// --- a minimal browser for the client code: cookies, EventSource, window ---

function browser() {
  let cookie = '';
  const f = async (url, init = {}) => {
    const headers = new Headers(init.headers || {});
    if (cookie) headers.set('Cookie', cookie);
    const res = await nativeFetch(new URL(url, base), { ...init, headers, redirect: 'manual' });
    const set = res.headers.get('set-cookie');
    if (set) cookie = set.split(';')[0];
    return res;
  };
  class SSE {
    constructor(url) {
      this.listeners = {};
      this.readyState = 0;
      this.ctrl = new AbortController();
      this.run(url);
    }
    addEventListener(type, fn) {
      (this.listeners[type] ||= []).push(fn);
    }
    async run(url) {
      const res = await f(url, { signal: this.ctrl.signal });
      this.readyState = 1;
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buf = '';
      try {
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          buf += value;
          let i;
          while ((i = buf.indexOf('\n\n')) >= 0) {
            const block = buf.slice(0, i);
            buf = buf.slice(i + 2);
            let type = 'message', data = '';
            for (const line of block.split('\n')) {
              if (line.startsWith('event: ')) type = line.slice(7);
              else if (line.startsWith('data: ')) data += line.slice(6);
            }
            if (data) for (const fn of this.listeners[type] || []) fn({ data });
          }
        }
      } catch { /* closed */ }
    }
    close() {
      this.readyState = 2;
      this.ctrl.abort();
    }
  }
  SSE.CLOSED = 2;
  return { fetch: f, EventSource: SSE };
}

const noop = { addEventListener() {} };
globalThis.window = noop;
globalThis.document = { addEventListener() {}, getElementById: () => null, documentElement: { style: {} }, visibilityState: 'visible' };

const { Collab, Y } = await import('../collab/client.js');
const { csvToYDoc, yDocToCSV } = await import('../sheets/main.js');
const { markdownToYDoc, yDocToMarkdown, docxToYDoc, yDocToDocx } = await import('../docs/editor.js');

async function login(b) {
  const res = await b.fetch('/index.php/login', {
    method: 'POST',
    body: new URLSearchParams({ user, password: pass }),
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
  });
  if (res.status !== 303) throw new Error('login failed: ' + res.status);
}

async function dav(method, path, body) {
  const res = await nativeFetch(new URL('/remote.php/webdav' + path, base), {
    method, body, headers: { Authorization: 'Basic ' + btoa(user + ':' + pass) },
  });
  const text = await res.text();
  if (res.status >= 300) throw new Error(method + ' ' + path + ': ' + res.status);
  return text;
}

async function open(b, app, path, seed, serialize) {
  const res = await b.fetch('/index.php/apps/' + app + '/edit?path=' + encodeURIComponent(path));
  const html = await res.text();
  const attr = (n) => (html.match(new RegExp(n + '="([^"]*)"')) || [])[1];
  if (!attr('data-file')) throw new Error('no editor page for ' + path + ' (' + res.status + ')');
  const statuses = [];
  let ready;
  const readyP = new Promise((r) => (ready = r));
  const c = new Collab({
    api: attr('data-api'), file: +attr('data-file'), csrf: attr('data-csrf'),
    user: { name: user, color: '#123456' }, seed, serialize,
    onStatus: (s) => statuses.push(s),
    onReady: ready,
    onReset: (k) => statuses.push('reset:' + k),
    fetch: b.fetch, EventSource: b.EventSource,
  });
  await readyP;
  return { c, statuses };
}

const until = async (what, fn, ms = 5000) => {
  const t0 = Date.now();
  while (!(await fn())) {
    if (Date.now() - t0 > ms) throw new Error('timeout: ' + what);
    await new Promise((r) => setTimeout(r, 50));
  }
};

let failures = 0;
const check = (name, ok, detail) => {
  console.log((ok ? 'ok   ' : 'FAIL ') + name + (ok || !detail ? '' : '\n     ' + detail));
  if (!ok) failures++;
};

const A = browser(), B = browser();

const stamp = Date.now();

// --- Sheets ---
await login(A);
await login(B);
const csvPath = `/Documents/e2e-${stamp}.csv`;
await dav('PUT', csvPath, 'Item,Qty\nApples,3\n');

const sa = await open(A, 'sheets', csvPath, csvToYDoc, yDocToCSV);
const sb = await open(B, 'sheets', csvPath, csvToYDoc, yDocToCSV);
check('sheet: both see the file', sa.c.doc.getMap('cells/s1').get('1:1') === '3' && sb.c.doc.getMap('cells/s1').get('0:0') === 'Item');

// Concurrent edits in different cells.
sa.c.doc.getMap('cells/s1').set('2:0', 'Pears');
sb.c.doc.getMap('cells/s1').set('2:1', '=B2*2');
await until('sheet edits merged', () =>
  sa.c.doc.getMap('cells/s1').get('2:1') === '=B2*2' && sb.c.doc.getMap('cells/s1').get('2:0') === 'Pears');
check('sheet: concurrent edits merged', true);

await until('sheet saved', async () => (await dav('GET', csvPath)) === 'Item,Qty\nApples,3\nPears,=B2*2\n', 8000)
  .then(() => check('sheet: CSV saved with both edits', true))
  .catch(async (e) => check('sheet: CSV saved with both edits', false, JSON.stringify(await dav('GET', csvPath))));

// A change from outside (e.g. the desktop client) resets the editors.
await dav('PUT', csvPath, 'Changed,elsewhere\n');
await until('reset', () => sa.statuses.includes('reset:reset') && sb.statuses.includes('reset:reset'))
  .then(() => check('sheet: external change resets editors', true))
  .catch(() => check('sheet: external change resets editors', false, sa.statuses.join(',')));
sa.c.close();
sb.c.close();

// --- Documents ---
const mdPath = `/Documents/e2e-${stamp}.md`;
await dav('PUT', mdPath, '# Title\n\nFirst paragraph.\n');
const da = await open(A, 'docs', mdPath, markdownToYDoc, yDocToMarkdown);
const db = await open(B, 'docs', mdPath, markdownToYDoc, yDocToMarkdown);
const para = (text) => {
  const p = new Y.XmlElement('paragraph');
  p.insert(0, [new Y.XmlText(text)]);
  return p;
};
da.c.doc.getXmlFragment('prosemirror').push([para('From A.')]);
db.c.doc.getXmlFragment('prosemirror').push([para('From B.')]);
await until('doc merged', () => {
  const ma = yDocToMarkdown(da.c.doc), mb = yDocToMarkdown(db.c.doc);
  return ma === mb && ma.includes('From A.') && ma.includes('From B.');
}).then(() => check('doc: concurrent paragraphs merged identically', true))
  .catch(() => check('doc: concurrent paragraphs merged identically', false, yDocToMarkdown(da.c.doc) + ' / ' + yDocToMarkdown(db.c.doc)));
await until('doc saved', async () => {
  const md = await dav('GET', mdPath);
  return md.startsWith('# Title\n\nFirst paragraph.\n') && md.includes('From A.') && md.includes('From B.');
}, 8000).then(() => check('doc: Markdown saved with both edits', true))
  .catch(async () => check('doc: Markdown saved with both edits', false, JSON.stringify(await dav('GET', mdPath))));

// A third editor joining later catches up from the server.
const C = browser();
await login(C);
const dc = await open(C, 'docs', mdPath, markdownToYDoc, yDocToMarkdown);
check('doc: late joiner gets the merged document', yDocToMarkdown(dc.c.doc) === yDocToMarkdown(da.c.doc));
for (const x of [da, db, dc]) x.c.close();

// --- Word document ---
{
  const res = await A.fetch('/index.php/apps/docs/');
  const csrf = ((await res.text()).match(/name="csrf" value="([^"]+)"/) || [])[1];
  const created = await A.fetch('/index.php/apps/docs/', {
    method: 'POST', body: new URLSearchParams({ csrf, name: 'e2e-' + stamp }),
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
  });
  const loc = decodeURIComponent((created.headers.get('location') || '').split('path=')[1] || '').replace(/\+/g, ' ');
  check('docx: new document created', loc.endsWith('.docx'), loc);
  const docxPath = loc;
  const xa = await open(A, 'docs', docxPath, (c) => docxToYDoc(c), (d) => yDocToDocx(d));
  const xb = await open(B, 'docs', docxPath, (c) => docxToYDoc(c), (d) => yDocToDocx(d));
  xa.c.doc.getXmlFragment('prosemirror').push([para('Word from A.')]);
  xb.c.doc.getXmlFragment('prosemirror').push([para('Word from B.')]);
  await until('docx merged', () => {
    const a = yDocToDocx(xa.c.doc), b = yDocToDocx(xb.c.doc);
    return a === b && a.includes('Word from A.') && a.includes('Word from B.');
  }).then(() => check('docx: concurrent edits merged identically', true))
    .catch(() => check('docx: concurrent edits merged identically', false));
  await until('docx saved', () => xa.statuses.includes('saved') || xb.statuses.includes('saved'), 8000).catch(() => {});
  await new Promise((r) => setTimeout(r, 300));
  xa.c.close();
  xb.c.close();
  // Put the saved file back: the server reads the .docx again and a new
  // editor starts from what was written into the file.
  const bytes = await (await nativeFetch(new URL('/remote.php/webdav' + docxPath.split('/').map(encodeURIComponent).join('/'), base), {
    headers: { Authorization: 'Basic ' + btoa(user + ':' + pass) } })).arrayBuffer();
  check('docx: the saved file is a Word document', new Uint8Array(bytes)[0] === 0x50 && new Uint8Array(bytes)[1] === 0x4b);
  await nativeFetch(new URL('/remote.php/webdav' + docxPath.split('/').map(encodeURIComponent).join('/'), base), {
    method: 'PUT', body: bytes, headers: { Authorization: 'Basic ' + btoa(user + ':' + pass) } });
  let seeded = '';
  const xc = await open(C, 'docs', docxPath, (c) => ((seeded = c), docxToYDoc(c)), (d) => yDocToDocx(d));
  check('docx: both edits are in the file', seeded.includes('Word from A.') && seeded.includes('Word from B.'), seeded.slice(0, 300));
  xc.c.close();
  await dav('DELETE', docxPath);
}

// --- Presentation ---
{
  const { presentationToYDoc, yDocToPresentation } = await import('../slides/main.js');
  const model = await import('../slides/model.js');
  const res = await A.fetch('/index.php/apps/slides/');
  const csrf = ((await res.text()).match(/name="csrf" value="([^"]+)"/) || [])[1];
  const created = await A.fetch('/index.php/apps/slides/', {
    method: 'POST', body: new URLSearchParams({ csrf, name: 'e2e-' + stamp }),
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
  });
  const pptxPath = decodeURIComponent((created.headers.get('location') || '').split('path=')[1] || '').replace(/\+/g, ' ');
  check('pptx: new presentation created', pptxPath.endsWith('.pptx'), pptxPath);
  const ser = (d) => JSON.stringify(yDocToPresentation(d));
  const pa = await open(A, 'slides', pptxPath, (c) => presentationToYDoc(c), ser);
  const pb = await open(B, 'slides', pptxPath, (c) => presentationToYDoc(c), ser);
  const first = model.slideIds(pa.c.doc)[0];
  pa.c.doc.transact(() => model.addElement(pa.c.doc, first, {
    type: 'text', x: 10, y: 20, w: 300, h: 50,
    text: { type: 'doc', content: [{ type: 'paragraph', attrs: { align: null, level: 0, list: null }, content: [{ type: 'text', text: 'Box from A' }] }] },
  }, 9));
  pb.c.doc.transact(() => model.notesText(pb.c.doc, first).insert(0, 'Notes from B'));
  await until('pptx merged', () => ser(pa.c.doc) === ser(pb.c.doc) && ser(pa.c.doc).includes('Box from A') && ser(pa.c.doc).includes('Notes from B'))
    .then(() => check('pptx: concurrent edits merged identically', true))
    .catch(() => check('pptx: concurrent edits merged identically', false));
  await until('pptx saved', () => pa.statuses.includes('saved') || pb.statuses.includes('saved'), 8000).catch(() => {});
  await new Promise((r) => setTimeout(r, 300));
  pa.c.close();
  pb.c.close();
  const url = new URL('/remote.php/webdav' + pptxPath.split('/').map(encodeURIComponent).join('/'), base);
  const auth = { Authorization: 'Basic ' + btoa(user + ':' + pass) };
  const bytes = await (await nativeFetch(url, { headers: auth })).arrayBuffer();
  check('pptx: the saved file is a PowerPoint file', new Uint8Array(bytes)[0] === 0x50);
  await nativeFetch(url, { method: 'PUT', body: bytes, headers: auth });
  let seeded = '';
  const pc = await open(C, 'slides', pptxPath, (c) => ((seeded = c), presentationToYDoc(c)), ser);
  check('pptx: both edits are in the file', seeded.includes('Box from A') && seeded.includes('Notes from B'), seeded.slice(0, 300));
  pc.c.close();
  await dav('DELETE', pptxPath);
}

await dav('DELETE', csvPath);
await dav('DELETE', mdPath);
console.log(failures ? `${failures} check(s) failed` : 'all checks passed');
Deno.exit(failures ? 1 : 0);
