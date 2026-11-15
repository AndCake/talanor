// The workbook in a Y.Doc, and conversion from / to the server's model
// (JSON for .xlsx, text for .csv).
//
//   book            Y.Map   format ("xlsx" | "csv"), delim (csv)
//   sheets          Y.Array of Y.Map {id, name}
//   cells/<id>      Y.Map   "r:c" -> raw input
//   styles/<id>     Y.Map   "r:c" -> style object (see xlsx.Style in Go)
//   layout/<id>     Y.Map   "w<col>" / "h<row>" -> px, "fr" / "fc" -> frozen rows / cols
//   merges/<id>     Y.Map   "r1:c1" -> "r2:c2"
//   cache/<id>      Y.Map   "r:c" -> value computed by the program that wrote the file
import * as Y from 'yjs';
import { Sheet, FErr, ERR } from './formula.js';
import { parseCSV, toCSV } from './csv.js';

export const key = (r, c) => r + ':' + c;
export const unkey = (k) => k.split(':').map(Number);

export function sheetMaps(doc, id) {
  return {
    cells: doc.getMap('cells/' + id),
    styles: doc.getMap('styles/' + id),
    layout: doc.getMap('layout/' + id),
    merges: doc.getMap('merges/' + id),
    cache: doc.getMap('cache/' + id),
  };
}

export function sheetList(doc) {
  return doc.getArray('sheets').toArray().map((m) => ({ id: m.get('id'), name: m.get('name'), map: m }));
}

export function format(doc) {
  return doc.getMap('book').get('format') || 'csv';
}

let idCounter = 0;
export function newSheetId() {
  return 's' + Date.now().toString(36) + (idCounter++).toString(36) + Math.random().toString(36).slice(2, 6);
}

export function addSheet(doc, name, id = newSheetId(), index) {
  const m = new Y.Map();
  m.set('id', id);
  m.set('name', name);
  const arr = doc.getArray('sheets');
  arr.insert(index == null ? arr.length : index, [m]);
  return id;
}

function cachedValue(v) {
  if (v && typeof v === 'object' && typeof v.e === 'string') return new FErr(v.e);
  return v;
}

/** The formula engines of all sheets of a workbook. */
export class Book {
  constructor(doc) {
    this.doc = doc;
    this.busy = new Set();
    this.engines = new Map();
  }

  engine(id) {
    let e = this.engines.get(id);
    if (!e) {
      const { cells } = sheetMaps(this.doc, id);
      e = new Sheet((r, c) => cells.get(key(r, c)), {
        busy: this.busy,
        resolve: (name) => {
          const s = sheetList(this.doc).find((x) => x.name.toLowerCase() === name.toLowerCase());
          return s ? this.engine(s.id) : null;
        },
      });
      this.engines.set(id, e);
    }
    return e;
  }

  invalidate() {
    for (const e of this.engines.values()) e.invalidate();
  }

  /** The value of a cell; formulas this engine cannot compute fall back to the file's cached result. */
  value(id, r, c) {
    const v = this.engine(id).value(r, c);
    if (v instanceof FErr && v.code === ERR.name.code) {
      const cached = sheetMaps(this.doc, id).cache.get(key(r, c));
      if (cached !== undefined) return cachedValue(cached);
    }
    return v;
  }
}

// --- server model <-> Y.Doc ---

export function modelToYDoc(model) {
  const doc = new Y.Doc();
  doc.transact(() => {
    doc.getMap('book').set('format', 'xlsx');
    const sheets = model && model.sheets && model.sheets.length ? model.sheets : [{ name: 'Sheet1', cells: {} }];
    sheets.forEach((sh, i) => {
      const id = 's' + (i + 1);
      addSheet(doc, sh.name || 'Sheet' + (i + 1), id);
      const m = sheetMaps(doc, id);
      for (const [k, v] of Object.entries(sh.cells || {})) if (v !== '') m.cells.set(k, v);
      for (const [k, v] of Object.entries(sh.styles || {})) if (v && Object.keys(v).length) m.styles.set(k, v);
      for (const [c, w] of Object.entries(sh.cols || {})) m.layout.set('w' + c, w);
      for (const [r, h] of Object.entries(sh.rows || {})) m.layout.set('h' + r, h);
      if (sh.freezeRows) m.layout.set('fr', sh.freezeRows);
      if (sh.freezeCols) m.layout.set('fc', sh.freezeCols);
      for (const g of sh.merges || []) {
        const [r1, c1, r2, c2] = g.split(':').map(Number);
        m.merges.set(key(r1, c1), key(r2, c2));
      }
      for (const [k, v] of Object.entries(sh.values || {})) {
        const raw = sh.cells && sh.cells[k];
        if (raw && raw[0] === '=') m.cache.set(k, v);
      }
    });
  });
  return doc;
}

function jsonValue(v) {
  if (v instanceof FErr) return { e: v.code };
  if (v == null) return undefined;
  if (typeof v === 'number' && !isFinite(v)) return { e: '#NUM!' };
  return v;
}

export function yDocToModel(doc, book = new Book(doc)) {
  book.invalidate();
  return {
    sheets: sheetList(doc).map(({ id, name }) => {
      const m = sheetMaps(doc, id);
      const sh = { name, cells: {}, values: {}, styles: {}, cols: {}, rows: {}, merges: [] };
      m.cells.forEach((v, k) => {
        if (v === '') return;
        sh.cells[k] = v;
        if (v[0] === '=') {
          const [r, c] = unkey(k);
          const val = jsonValue(book.value(id, r, c));
          if (val !== undefined) sh.values[k] = val;
        }
      });
      m.styles.forEach((v, k) => {
        if (v && Object.keys(v).length) sh.styles[k] = v;
      });
      m.layout.forEach((v, k) => {
        if (k[0] === 'w') sh.cols[k.slice(1)] = v;
        else if (k[0] === 'h') sh.rows[k.slice(1)] = v;
        else if (k === 'fr') sh.freezeRows = v;
        else if (k === 'fc') sh.freezeCols = v;
      });
      m.merges.forEach((v, k) => sh.merges.push(k + ':' + v));
      return sh;
    }),
  };
}

export function csvToYDoc(text) {
  const doc = new Y.Doc();
  const { rows, delim } = parseCSV(text || '');
  doc.transact(() => {
    const b = doc.getMap('book');
    b.set('format', 'csv');
    b.set('delim', delim);
    addSheet(doc, 'Sheet1', 's1');
    const { cells } = sheetMaps(doc, 's1');
    rows.forEach((row, r) => row.forEach((v, c) => {
      if (v !== '') cells.set(key(r, c), v);
    }));
  });
  return doc;
}

export function yDocToCSV(doc) {
  const first = sheetList(doc)[0];
  if (!first) return '';
  const { cells } = sheetMaps(doc, first.id);
  let maxR = -1, maxC = -1;
  cells.forEach((v, k) => {
    if (v === '') return;
    const [r, c] = unkey(k);
    if (r > maxR) maxR = r;
    if (c > maxC) maxC = c;
  });
  const rows = [];
  for (let r = 0; r <= maxR; r++) {
    const row = [];
    for (let c = 0; c <= maxC; c++) row.push(cells.get(key(r, c)) || '');
    rows.push(row);
  }
  return toCSV(rows, doc.getMap('book').get('delim') || ',');
}

/** Seeds a document from what the server sent, by file type. */
export function seedFor(name) {
  return /\.xlsx$/i.test(name)
    ? (content) => modelToYDoc(content ? JSON.parse(content) : null)
    : csvToYDoc;
}

export function serializeFor(name, book) {
  return /\.xlsx$/i.test(name)
    ? (doc) => JSON.stringify(yDocToModel(doc, book && book.doc === doc ? book : new Book(doc)))
    : yDocToCSV;
}
