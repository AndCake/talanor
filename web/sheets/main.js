// Sheets: a collaborative spreadsheet for CSV files.
//
// Cells live in a Y.Map "cells" keyed "row:col" (0-based) with the raw
// input ("12", "hello", "=SUM(A1:A3)"); formulas are computed in the
// browser. The file is saved as CSV with formulas kept as "=..." text,
// which other spreadsheet programs understand.
import { Collab, colorFor, Y } from '../collab/client.js';
import { statusText, renderPeers } from '../collab/ui.js';
import { Sheet, display, shiftFormula, moveFormula, colName, addr, parseAddr, FErr, FUNCTIONS } from './formula.js';
import { parseCSV, toCSV, parseTSV, toTSV } from './csv.js';

const LOCAL = 'local';
const key = (r, c) => r + ':' + c;
const unkey = (k) => k.split(':').map(Number);

export function csvToYDoc(text) {
  const doc = new Y.Doc();
  const { rows, delim } = parseCSV(text || '');
  const cells = doc.getMap('cells');
  doc.transact(() => {
    rows.forEach((row, r) => row.forEach((v, c) => {
      if (v !== '') cells.set(key(r, c), v);
    }));
    doc.getMap('meta').set('delim', delim);
  });
  return doc;
}

export function yDocToCSV(doc) {
  const cells = doc.getMap('cells');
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
  return toCSV(rows, doc.getMap('meta').get('delim') || ',');
}

const MIN_ROWS = 100, MIN_COLS = 26, DEFAULT_W = 100;

class Grid {
  constructor(app, collab, canWrite) {
    this.app = app;
    this.collab = collab;
    this.doc = collab.doc;
    this.cells = this.doc.getMap('cells');
    this.meta = this.doc.getMap('meta');
    this.canWrite = canWrite;
    this.engine = new Sheet((r, c) => this.cells.get(key(r, c)));
    this.undo = new Y.UndoManager([this.cells, this.meta], { trackedOrigins: new Set([LOCAL]) });
    this.rows = 0;
    this.cols = 0;
    this.tds = [];
    this.shown = new Set(); // keys of cells showing something
    this.active = { r: 0, c: 0 };
    this.anchor = { r: 0, c: 0 };
    this.editing = null; // 'cell' | 'bar'

    this.scroll = app.querySelector('.sh-scroll');
    this.wrap = app.querySelector('.sh-wrap');
    this.table = app.querySelector('.sh-grid');
    this.colgroup = this.table.querySelector('colgroup');
    this.thead = this.table.querySelector('thead tr');
    this.tbody = this.table.querySelector('tbody');
    this.selBox = app.querySelector('.sh-sel');
    this.activeBox = app.querySelector('.sh-active');
    this.input = app.querySelector('.sh-input');
    this.bar = app.querySelector('#sh-formula');
    this.nameBox = app.querySelector('#sh-addr');
    this.menu = app.querySelector('.sh-menu');
    this.peerLayer = app.querySelector('.sh-peers');

    this.thead.append(document.createElement('th'));
    this.thead.firstChild.className = 'sh-corner';
    this.colgroup.append(document.createElement('col'));
    this.colgroup.firstChild.style.width = '46px';
    this.ensureSize(MIN_ROWS - 1, MIN_COLS - 1);
    this.fitData();
    this.applyWidths();

    this.cells.observe(() => this.scheduleRefresh());
    this.meta.observe(() => this.applyWidths());
    this.refresh();
    this.select(0, 0);
    this.bindEvents();
    collab.awareness.on('change', () => this.drawPeers());
  }

  // --- layout ---

  fitData() {
    let maxR = 0, maxC = 0;
    this.cells.forEach((v, k) => {
      const [r, c] = unkey(k);
      if (r > maxR) maxR = r;
      if (c > maxC) maxC = c;
    });
    this.ensureSize(maxR + 30, maxC + 5);
  }

  ensureSize(r, c) {
    while (this.cols <= c) {
      const ci = this.cols++;
      const th = document.createElement('th');
      th.className = 'sh-ch';
      th.dataset.c = ci;
      th.textContent = colName(ci);
      const h = document.createElement('span');
      h.className = 'sh-resize';
      h.dataset.c = ci;
      th.append(h);
      this.thead.append(th);
      const col = document.createElement('col');
      col.style.width = (this.meta.get('w' + ci) || DEFAULT_W) + 'px';
      this.colgroup.append(col);
      for (let ri = 0; ri < this.rows; ri++) this.addCell(ri, ci);
    }
    while (this.rows <= r) {
      const ri = this.rows++;
      const tr = document.createElement('tr');
      const th = document.createElement('th');
      th.className = 'sh-rh';
      th.dataset.r = ri;
      th.textContent = ri + 1;
      tr.append(th);
      this.tbody.append(tr);
      this.tds[ri] = [];
      for (let ci = 0; ci < this.cols; ci++) this.addCell(ri, ci);
    }
  }

  addCell(r, c) {
    const td = document.createElement('td');
    td.dataset.r = r;
    td.dataset.c = c;
    this.tbody.children[r].append(td);
    this.tds[r][c] = td;
  }

  applyWidths() {
    const cols = this.colgroup.children;
    for (let c = 0; c < this.cols; c++) cols[c + 1].style.width = (this.meta.get('w' + c) || DEFAULT_W) + 'px';
    this.drawSelection();
  }

  scheduleRefresh() {
    if (this.refreshPending) return;
    this.refreshPending = true;
    requestAnimationFrame(() => {
      this.refreshPending = false;
      this.refresh();
    });
  }

  refresh() {
    this.engine.invalidate();
    this.fitData();
    const now = new Set();
    this.cells.forEach((v, k) => {
      if (v !== '') now.add(k);
    });
    for (const k of this.shown) {
      if (!now.has(k)) {
        const [r, c] = unkey(k);
        const td = this.tds[r] && this.tds[r][c];
        if (td) {
          td.textContent = '';
          td.className = '';
        }
      }
    }
    for (const k of now) {
      const [r, c] = unkey(k);
      const v = this.engine.value(r, c);
      const td = this.tds[r][c];
      const text = display(v);
      if (td.textContent !== text) td.textContent = text;
      const cls = v instanceof FErr ? 'err' : typeof v === 'number' ? 'num' : typeof v === 'boolean' ? 'bool' : '';
      if (td.className !== cls) td.className = cls;
      td.title = v instanceof FErr ? v.code + ' in ' + this.cells.get(k) : '';
    }
    this.shown = now;
    if (!this.editing) this.showActive();
    this.drawSelection();
  }

  // --- selection ---

  range() {
    return {
      r1: Math.min(this.anchor.r, this.active.r), r2: Math.max(this.anchor.r, this.active.r),
      c1: Math.min(this.anchor.c, this.active.c), c2: Math.max(this.anchor.c, this.active.c),
    };
  }

  select(r, c, extend) {
    r = Math.max(0, r);
    c = Math.max(0, c);
    this.ensureSize(r + 10, c + 3);
    this.active = { r, c };
    if (!extend) this.anchor = { r, c };
    this.showActive();
    this.drawSelection();
    this.scrollIntoView(r, c);
    this.collab.awareness.setLocalStateField('cell', { r, c });
  }

  showActive() {
    const { r, c } = this.active;
    this.nameBox.value = addr(r, c);
    if (this.editing !== 'bar') this.bar.value = this.cells.get(key(r, c)) || '';
  }

  rect(r1, c1, r2, c2) {
    const a = this.tds[r1][c1], b = this.tds[r2][c2];
    return { left: a.offsetLeft, top: a.offsetTop, width: b.offsetLeft + b.offsetWidth - a.offsetLeft, height: b.offsetTop + b.offsetHeight - a.offsetTop };
  }

  place(el, rc) {
    el.style.left = rc.left + 'px';
    el.style.top = rc.top + 'px';
    el.style.width = rc.width + 'px';
    el.style.height = rc.height + 'px';
  }

  drawSelection() {
    if (!this.tds.length) return;
    const g = this.range();
    this.place(this.selBox, this.rect(g.r1, g.c1, g.r2, g.c2));
    this.selBox.hidden = g.r1 === g.r2 && g.c1 === g.c2;
    this.place(this.activeBox, this.rect(this.active.r, this.active.c, this.active.r, this.active.c));
    for (const th of this.thead.querySelectorAll('.on')) th.classList.remove('on');
    for (const th of this.tbody.querySelectorAll('th.on')) th.classList.remove('on');
    for (let c = g.c1; c <= g.c2; c++) this.thead.children[c + 1].classList.add('on');
    for (let r = g.r1; r <= g.r2; r++) this.tbody.children[r].firstChild.classList.add('on');
    this.drawPeers();
  }

  drawPeers() {
    this.peerLayer.textContent = '';
    this.collab.awareness.getStates().forEach((st, id) => {
      if (id === this.doc.clientID || !st.cell || !st.user) return;
      const { r, c } = st.cell;
      if (!this.tds[r] || !this.tds[r][c]) return;
      const box = document.createElement('div');
      box.className = 'sh-peer';
      box.style.borderColor = st.user.color;
      this.place(box, this.rect(r, c, r, c));
      const tag = document.createElement('span');
      tag.textContent = st.user.name;
      tag.style.background = st.user.color;
      box.append(tag);
      this.peerLayer.append(box);
    });
  }

  scrollIntoView(r, c) {
    const td = this.tds[r][c];
    const s = this.scroll;
    const headH = this.thead.offsetHeight, headW = this.tbody.children[0].firstChild.offsetWidth;
    if (td.offsetTop - headH < s.scrollTop) s.scrollTop = td.offsetTop - headH;
    else if (td.offsetTop + td.offsetHeight > s.scrollTop + s.clientHeight) s.scrollTop = td.offsetTop + td.offsetHeight - s.clientHeight;
    if (td.offsetLeft - headW < s.scrollLeft) s.scrollLeft = td.offsetLeft - headW;
    else if (td.offsetLeft + td.offsetWidth > s.scrollLeft + s.clientWidth) s.scrollLeft = td.offsetLeft + td.offsetWidth - s.clientWidth;
  }

  // --- editing ---

  setCells(changes) {
    if (!this.canWrite) return;
    this.doc.transact(() => {
      for (const [k, v] of changes) {
        if (v === '' || v == null) {
          if (this.cells.has(k)) this.cells.delete(k);
        } else if (this.cells.get(k) !== v) this.cells.set(k, v);
      }
    }, LOCAL);
  }

  startEdit(initial) {
    if (!this.canWrite) return;
    const { r, c } = this.active;
    this.editing = 'cell';
    this.place(this.input, this.rect(r, c, r, c));
    this.input.hidden = false;
    this.input.value = initial !== undefined ? initial : this.cells.get(key(r, c)) || '';
    this.bar.value = this.input.value;
    this.input.focus();
    const n = this.input.value.length;
    this.input.setSelectionRange(n, n);
  }

  commit(moveR, moveC) {
    if (!this.editing) return;
    const v = this.editing === 'bar' ? this.bar.value : this.input.value;
    this.editing = null;
    this.input.hidden = true;
    const { r, c } = this.active;
    this.setCells([[key(r, c), v]]);
    this.scroll.focus({ preventScroll: true });
    this.select(r + (moveR || 0), c + (moveC || 0));
  }

  cancel() {
    this.editing = null;
    this.input.hidden = true;
    this.showActive();
    this.scroll.focus({ preventScroll: true });
  }

  clearSelection() {
    const g = this.range(), ch = [];
    for (let r = g.r1; r <= g.r2; r++) for (let c = g.c1; c <= g.c2; c++) ch.push([key(r, c), '']);
    this.setCells(ch);
  }

  selectionRaw() {
    const g = this.range(), rows = [];
    for (let r = g.r1; r <= g.r2; r++) {
      const row = [];
      for (let c = g.c1; c <= g.c2; c++) row.push(this.cells.get(key(r, c)) || '');
      rows.push(row);
    }
    return { g, rows };
  }

  copy(e, cut) {
    const { g, rows } = this.selectionRaw();
    const shown = rows.map((row, i) => row.map((_, j) => display(this.engine.value(g.r1 + i, g.c1 + j))));
    e.clipboardData.setData('text/plain', toTSV(shown));
    try {
      e.clipboardData.setData('application/x-gonext-cells', JSON.stringify({ r: g.r1, c: g.c1, rows }));
    } catch { /* not supported by every browser */ }
    e.preventDefault();
    if (cut) this.clearSelection();
  }

  paste(e) {
    if (!this.canWrite) return;
    e.preventDefault();
    let data = null;
    try {
      data = JSON.parse(e.clipboardData.getData('application/x-gonext-cells') || 'null');
    } catch { /* plain text */ }
    const { r, c } = this.active;
    let rows, dr = 0, dc = 0;
    if (data && Array.isArray(data.rows)) {
      rows = data.rows;
      dr = r - data.r;
      dc = c - data.c;
    } else {
      rows = parseTSV(e.clipboardData.getData('text/plain'));
    }
    const ch = [];
    rows.forEach((row, i) => row.forEach((v, j) => {
      if (v && v[0] === '=' && (dr || dc)) v = '=' + moveFormula(v.slice(1), dr, dc);
      ch.push([key(r + i, c + j), v]);
    }));
    this.ensureSize(r + rows.length, c + Math.max(...rows.map((x) => x.length)));
    this.setCells(ch);
    this.anchor = { r, c };
    this.active = { r: r + rows.length - 1, c: c + Math.max(1, ...rows.map((x) => x.length)) - 1 };
    this.showActive();
    this.drawSelection();
  }

  // Inserts (count > 0) or deletes (count < 0) rows or columns at index at.
  shift(axis, at, count) {
    if (!this.canWrite) return;
    const next = new Map();
    this.cells.forEach((v, k) => {
      let [r, c] = unkey(k);
      let idx = axis === 'r' ? r : c;
      if (count < 0 && idx >= at && idx < at - count) return;
      if (idx >= at) idx += count;
      if (axis === 'r') r = idx;
      else c = idx;
      next.set(key(r, c), v[0] === '=' ? '=' + shiftFormula(v.slice(1), axis, at, count) : v);
    });
    this.doc.transact(() => {
      for (const k of [...this.cells.keys()]) if (!next.has(k)) this.cells.delete(k);
      for (const [k, v] of next) if (this.cells.get(k) !== v) this.cells.set(k, v);
      if (axis === 'c') {
        const widths = [];
        for (let c = 0; c < this.cols; c++) widths.push(this.meta.get('w' + c));
        const moved = count > 0 ? [...widths.slice(0, at), ...Array(count).fill(undefined), ...widths.slice(at)]
          : [...widths.slice(0, at), ...widths.slice(at - count)];
        for (let c = 0; c < Math.max(widths.length, moved.length); c++) {
          if (moved[c] === undefined) this.meta.delete('w' + c);
          else if (this.meta.get('w' + c) !== moved[c]) this.meta.set('w' + c, moved[c]);
        }
      }
    }, LOCAL);
  }

  showMenu(x, y, axis, idx) {
    if (!this.canWrite) return;
    const name = axis === 'r' ? 'row' : 'column';
    const g = this.range();
    const n = axis === 'r' ? g.r2 - g.r1 + 1 : g.c2 - g.c1 + 1;
    const first = axis === 'r' ? g.r1 : g.c1;
    const items = axis === 'r'
      ? [['Insert row above', () => this.shift('r', idx, 1)], ['Insert row below', () => this.shift('r', idx + 1, 1)],
         [n > 1 ? `Delete ${n} rows` : 'Delete row', () => this.shift('r', first, -n)]]
      : [['Insert column left', () => this.shift('c', idx, 1)], ['Insert column right', () => this.shift('c', idx + 1, 1)],
         [n > 1 ? `Delete ${n} columns` : 'Delete column', () => this.shift('c', first, -n)]];
    this.menu.textContent = '';
    for (const [label, fn] of items) {
      const b = document.createElement('button');
      b.type = 'button';
      b.textContent = label;
      b.addEventListener('click', () => {
        this.menu.hidden = true;
        fn();
        this.scroll.focus({ preventScroll: true });
      });
      this.menu.append(b);
    }
    this.menu.hidden = false;
    this.menu.style.left = Math.min(x, innerWidth - 200) + 'px';
    this.menu.style.top = Math.min(y, innerHeight - 130) + 'px';
    this.menu.firstChild.focus();
    this.menu.setAttribute('aria-label', name + ' actions');
  }

  // --- events ---

  cellAt(target) {
    const td = target.closest && target.closest('td');
    if (!td || !this.tbody.contains(td)) return null;
    return { r: +td.dataset.r, c: +td.dataset.c };
  }

  bindEvents() {
    const s = this.scroll;
    let dragging = false;
    s.addEventListener('mousedown', (e) => {
      if (e.button !== 0) return;
      if (e.target.classList.contains('sh-resize')) return this.startResize(e);
      const th = e.target.closest('th');
      if (this.editing && e.target !== this.input) this.commit();
      if (th && th.classList.contains('sh-ch')) {
        const c = +th.dataset.c;
        if (!e.shiftKey) this.anchor = { r: 0, c };
        this.active = { r: this.rows - 1, c };
        this.anchor.r = 0;
        this.showActive();
        this.drawSelection();
        e.preventDefault();
        s.focus({ preventScroll: true });
        return;
      }
      if (th && th.classList.contains('sh-rh')) {
        const r = +th.dataset.r;
        if (!e.shiftKey) this.anchor = { r, c: 0 };
        this.active = { r, c: this.cols - 1 };
        this.anchor.c = 0;
        this.showActive();
        this.drawSelection();
        e.preventDefault();
        s.focus({ preventScroll: true });
        return;
      }
      const at = this.cellAt(e.target);
      if (!at) return;
      e.preventDefault();
      s.focus({ preventScroll: true });
      this.select(at.r, at.c, e.shiftKey);
      dragging = true;
    });
    s.addEventListener('mouseover', (e) => {
      if (!dragging) return;
      const at = this.cellAt(e.target);
      if (at) {
        this.active = at;
        this.showActive();
        this.drawSelection();
      }
    });
    window.addEventListener('mouseup', () => {
      dragging = false;
    });
    s.addEventListener('dblclick', (e) => {
      if (this.cellAt(e.target)) this.startEdit();
    });
    s.addEventListener('contextmenu', (e) => {
      const th = e.target.closest('th');
      if (!th || !(th.classList.contains('sh-ch') || th.classList.contains('sh-rh'))) return;
      e.preventDefault();
      const axis = th.classList.contains('sh-rh') ? 'r' : 'c';
      const idx = axis === 'r' ? +th.dataset.r : +th.dataset.c;
      const g = this.range();
      const inside = axis === 'r' ? idx >= g.r1 && idx <= g.r2 : idx >= g.c1 && idx <= g.c2;
      if (!inside) {
        if (axis === 'r') {
          this.anchor = { r: idx, c: 0 };
          this.active = { r: idx, c: this.cols - 1 };
        } else {
          this.anchor = { r: 0, c: idx };
          this.active = { r: this.rows - 1, c: idx };
        }
        this.drawSelection();
      }
      this.showMenu(e.clientX, e.clientY, axis, idx);
    });
    document.addEventListener('mousedown', (e) => {
      if (!this.menu.hidden && !this.menu.contains(e.target)) this.menu.hidden = true;
    });
    s.addEventListener('scroll', () => {
      if (this.rows - 20 < (s.scrollTop + s.clientHeight) / 24) this.ensureSize(this.rows + 50, 0);
    });

    s.addEventListener('keydown', (e) => this.onKey(e));
    this.input.addEventListener('keydown', (e) => this.onEditKey(e));
    this.input.addEventListener('input', () => {
      this.bar.value = this.input.value;
    });
    this.bar.addEventListener('focus', () => {
      if (!this.canWrite) return;
      if (this.editing === 'cell') {
        this.input.hidden = true;
      }
      this.editing = 'bar';
    });
    this.bar.addEventListener('keydown', (e) => this.onEditKey(e));
    this.bar.addEventListener('blur', () => {
      if (this.editing === 'bar') this.commit();
    });
    this.nameBox.addEventListener('keydown', (e) => {
      if (e.key !== 'Enter') return;
      e.preventDefault();
      const [a, b] = this.nameBox.value.trim().split(':');
      const p = parseAddr(a), q = b ? parseAddr(b) : p;
      if (p && q) {
        this.select(p.r, p.c);
        if (b) {
          this.active = q;
          this.ensureSize(q.r, q.c);
          this.drawSelection();
        }
      }
      s.focus({ preventScroll: true });
    });
    document.addEventListener('copy', (e) => {
      if (document.activeElement === s) this.copy(e, false);
    });
    document.addEventListener('cut', (e) => {
      if (document.activeElement === s && this.canWrite) this.copy(e, true);
    });
    document.addEventListener('paste', (e) => {
      if (document.activeElement === s) this.paste(e);
    });
    for (const [sel, fn] of [['#sh-undo', () => this.undo.undo()], ['#sh-redo', () => this.undo.redo()]]) {
      const b = this.app.querySelector(sel);
      if (b) b.addEventListener('click', () => {
        fn();
        s.focus({ preventScroll: true });
      });
    }
    window.addEventListener('resize', () => this.drawSelection());
    s.focus({ preventScroll: true });
  }

  onKey(e) {
    if (this.editing) return;
    const { r, c } = this.active;
    const mod = e.ctrlKey || e.metaKey;
    const page = Math.max(1, Math.floor(this.scroll.clientHeight / 24) - 1);
    const move = (dr, dc) => {
      e.preventDefault();
      if (e.shiftKey && e.key !== 'Tab' && e.key !== 'Enter') this.select(r + dr, c + dc, true);
      else this.select(r + dr, c + dc);
    };
    switch (e.key) {
      case 'ArrowUp': return move(mod ? -r : -1, 0);
      case 'ArrowDown': return move(mod ? this.lastRow(c) - r : 1, 0);
      case 'ArrowLeft': return move(0, mod ? -c : -1);
      case 'ArrowRight': return move(0, mod ? this.lastCol(r) - c : 1);
      case 'PageUp': return move(-Math.min(r, page), 0);
      case 'PageDown': return move(page, 0);
      case 'Home': return move(mod ? -r : 0, -c);
      case 'Tab': return move(0, e.shiftKey ? (c ? -1 : 0) : 1);
      case 'Enter':
        e.preventDefault();
        if (e.shiftKey) return this.select(r - 1, c);
        return this.startEdit();
      case 'F2':
        e.preventDefault();
        return this.startEdit();
      case 'Delete':
      case 'Backspace':
        e.preventDefault();
        return this.clearSelection();
      case 'Escape':
        this.anchor = { ...this.active };
        return this.drawSelection();
    }
    if (mod) {
      const k = e.key.toLowerCase();
      if (k === 'z' && !e.shiftKey) {
        e.preventDefault();
        this.undo.undo();
      } else if (k === 'y' || (k === 'z' && e.shiftKey)) {
        e.preventDefault();
        this.undo.redo();
      } else if (k === 'a') {
        e.preventDefault();
        this.anchor = { r: 0, c: 0 };
        this.active = { r: this.rows - 1, c: this.cols - 1 };
        this.drawSelection();
      }
      return;
    }
    if (e.key.length === 1 && !e.altKey) {
      e.preventDefault();
      this.startEdit(e.key);
    }
  }

  onEditKey(e) {
    switch (e.key) {
      case 'Enter':
        if (e.altKey) {
          // Line break inside the cell.
          e.preventDefault();
          const el = e.target, p = el.selectionStart;
          el.value = el.value.slice(0, p) + '\n' + el.value.slice(el.selectionEnd);
          el.setSelectionRange(p + 1, p + 1);
          return;
        }
        e.preventDefault();
        return this.commit(e.shiftKey ? -1 : 1, 0);
      case 'Tab':
        e.preventDefault();
        return this.commit(0, e.shiftKey ? -1 : 1);
      case 'Escape':
        e.preventDefault();
        return this.cancel();
      case 'ArrowUp':
      case 'ArrowDown':
        // Typing a value (not a formula) in the cell: arrows move on.
        if (this.editing === 'cell' && this.input.value[0] !== '=') {
          e.preventDefault();
          return this.commit(e.key === 'ArrowUp' ? -1 : 1, 0);
        }
    }
  }

  lastRow(c) {
    let m = 0;
    this.cells.forEach((v, k) => {
      const [r, cc] = unkey(k);
      if (cc === c && r > m) m = r;
    });
    return m;
  }

  lastCol(r) {
    let m = 0;
    this.cells.forEach((v, k) => {
      const [rr, c] = unkey(k);
      if (rr === r && c > m) m = c;
    });
    return m;
  }

  startResize(e) {
    if (!this.canWrite) return;
    e.preventDefault();
    const c = +e.target.dataset.c;
    const col = this.colgroup.children[c + 1];
    const startX = e.clientX, startW = parseInt(col.style.width, 10) || DEFAULT_W;
    let w = startW;
    const onMove = (ev) => {
      w = Math.max(30, Math.min(800, startW + ev.clientX - startX));
      col.style.width = w + 'px';
      this.drawSelection();
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
      if (w !== startW) this.doc.transact(() => this.meta.set('w' + c, w), LOCAL);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  }
}

function start() {
  const app = document.getElementById('ed-app');
  if (!app) return;
  const d = app.dataset;
  const user = { name: d.user, color: colorFor(d.user) };
  const statusEl = document.getElementById('ed-status');
  const banner = document.getElementById('ed-banner');
  const fnList = document.getElementById('sh-functions');
  if (fnList) for (const f of FUNCTIONS) fnList.append(new Option(f + '('));
  let grid;
  const collab = new Collab({
    api: d.api,
    file: +d.file,
    csrf: d.csrf,
    user,
    seed: csvToYDoc,
    serialize: (doc) => yDocToCSV(doc),
    onStatus: (s, detail) => {
      statusEl.textContent = statusText(s, detail);
      statusEl.dataset.state = s;
    },
    onPeers: (list) => renderPeers(document.getElementById('ed-peers'), list),
    onReset: (kind) => {
      banner.hidden = false;
      if (kind === 'deleted') {
        banner.textContent = 'This file was deleted.';
        if (grid) grid.canWrite = false;
        return;
      }
      banner.textContent = 'The file was changed elsewhere. Loading the new version…';
      setTimeout(() => location.reload(), 1200);
    },
    onReady: (init) => {
      grid = new Grid(app, collab, init.canWrite);
      app.classList.add('ready');
      if (!init.canWrite) app.classList.add('readonly');
    },
  });
  window.gonextSheet = collab;
}

if (typeof document !== 'undefined') start();
