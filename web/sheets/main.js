// Sheets: a collaborative spreadsheet editor for .xlsx (formatting, several
// sheets, merged cells, frozen panes) and .csv files (values only).
import { Collab, colorFor, Y } from '../collab/client.js';
import { statusText, renderPeers } from '../collab/ui.js';
import { display, shiftFormula, moveFormula, renameSheetRefs, colName, addr, parseAddr, FErr, FUNCTIONS } from './formula.js';
import { parseTSV, toTSV } from './csv.js';
import { formatValue, adjustDecimals, dateToSerial, FORMATS } from './numfmt.js';
import { Book, key, unkey, sheetMaps, sheetList, format, addSheet, seedFor, serializeFor, yDocToModel } from './book.js';
import { sortOrder, currentRegion, looksLikeHeader } from './sort.js';

export { csvToYDoc, yDocToCSV, modelToYDoc, yDocToModel } from './book.js';

const LOCAL = 'local';
const MIN_ROWS = 100, MIN_COLS = 26, DEFAULT_W = 100, DEFAULT_H = 24;
const BORDER_CSS = { thin: '1px solid', hair: '1px solid', medium: '2px solid', thick: '3px solid', dashed: '1px dashed', dotted: '1px dotted', double: '3px double' };

function el(tag, attrs = {}, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'class') e.className = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (v !== undefined && v !== null && v !== false) e.setAttribute(k, v === true ? '' : v);
  }
  for (const c of children) if (c != null) e.append(c);
  return e;
}

const ICON = {
  undo: '<path d="M9 14L4 9l5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-3"/>',
  redo: '<path d="M15 14l5-5-5-5"/><path d="M20 9H10a6 6 0 0 0 0 12h3"/>',
  bold: '<path d="M7 5h6a3.5 3.5 0 0 1 0 7H7zM7 12h7a3.5 3.5 0 0 1 0 7H7z"/>',
  italic: '<path d="M11 5h6M7 19h6M14 5l-4 14"/>',
  underline: '<path d="M7 4v7a5 5 0 0 0 10 0V4M5 20h14"/>',
  strike: '<path d="M4 12h16M16 7a4 3 0 0 0-8 0c0 4 8 3 8 7a4 3 0 0 1-8 0"/>',
  left: '<path d="M4 6h16M4 10h10M4 14h16M4 18h10"/>',
  center: '<path d="M4 6h16M7 10h10M4 14h16M7 18h10"/>',
  right: '<path d="M4 6h16M10 10h10M4 14h16M10 18h10"/>',
  wrap: '<path d="M4 6h16M4 12h13a3 3 0 0 1 0 6h-4M15 16l-2 2 2 2M4 18h6"/>',
  merge: '<rect x="3" y="5" width="18" height="14" rx="1"/><path d="M8 12h8M10 10l-2 2 2 2M14 10l2 2-2 2"/>',
  decMinus: '<path d="M3 17h2M9 7a3 3 0 0 1 3 3v4a3 3 0 0 1-6 0v-4a3 3 0 0 1 3-3zM15 12h6M18 9l-3 3 3 3"/>',
  decPlus: '<path d="M3 17h2M9 7a3 3 0 0 1 3 3v4a3 3 0 0 1-6 0v-4a3 3 0 0 1 3-3zM15 12h6M18 9l3 3-3 3"/>',
  clear: '<path d="M5 19h14M8 15l9-9 3 3-9 9H8z"/><path d="M4 4l16 16"/>',
  sortAsc: '<path d="M4 6h4M4 12h6M4 18h8M17 4v16M13 16l4 4 4-4"/>',
  sortDesc: '<path d="M4 6h8M4 12h6M4 18h4M17 4v16M13 16l4 4 4-4"/>',
  sortMulti: '<path d="M4 6h9M4 12h6M4 18h3M18 4v16M15 7l3-3 3 3M15 17l3 3 3-3"/>',
};
const icon = (n) => '<svg viewBox="0 0 24 24" aria-hidden="true">' + ICON[n] + '</svg>';

function styleCSS(st, value) {
  const css = [];
  const autoAlign = typeof value === 'number' ? 'right' : typeof value === 'boolean' || value instanceof FErr ? 'center' : '';
  if (!st) {
    if (autoAlign) css.push('text-align:' + autoAlign);
    return css.join(';');
  }
  if (st.b) css.push('font-weight:700');
  if (st.i) css.push('font-style:italic');
  const deco = [st.u && 'underline', st.s && 'line-through'].filter(Boolean).join(' ');
  if (deco) css.push('text-decoration:' + deco);
  if (st.fc) css.push('color:' + st.fc);
  else if (st.bg) css.push('color:#1f2328'); // readable on light fills in dark mode too
  if (st.bg) css.push('background:' + st.bg);
  const ha = st.ha || autoAlign;
  if (ha) css.push('text-align:' + ha);
  if (st.va) css.push('vertical-align:' + (st.va === 'center' ? 'middle' : st.va));
  if (st.wrap) css.push('white-space:pre-wrap;word-break:break-word;line-height:1.3');
  if (st.fs) css.push('font-size:' + Math.round(st.fs * 4 / 3) + 'px');
  if (st.fn) css.push("font-family:'" + String(st.fn).replace(/['";]/g, '') + "',system-ui,sans-serif");
  return css.join(';');
}

class Grid {
  constructor(app, ctx, sheetId) {
    this.app = app;
    this.ctx = ctx;
    this.collab = ctx.collab;
    this.doc = ctx.collab.doc;
    this.book = ctx.book;
    this.id = sheetId;
    Object.assign(this, sheetMaps(this.doc, sheetId));
    this.canWrite = ctx.canWrite;
    this.xlsx = ctx.format === 'xlsx';
    this.rows = 0;
    this.cols = 0;
    this.tds = [];
    this.touched = new Set(); // keys of cells with content, style or borders drawn
    this.mergedTds = [];
    this.stickyTds = [];
    this.active = { r: 0, c: 0 };
    this.anchor = { r: 0, c: 0 };
    this.editing = null;

    this.scroll = app.querySelector('.sh-scroll');
    this.table = app.querySelector('.sh-grid');
    this.table.innerHTML = '<colgroup></colgroup><thead><tr></tr></thead><tbody></tbody>';
    this.colgroup = this.table.querySelector('colgroup');
    this.thead = this.table.querySelector('thead tr');
    this.tbody = this.table.querySelector('tbody');
    this.selBox = app.querySelector('.sh-sel');
    this.activeBox = app.querySelector('.sh-active');
    this.input = app.querySelector('.sh-input');
    this.bar = app.querySelector('#sh-formula');
    this.nameBox = app.querySelector('#sh-addr');
    this.peerLayer = app.querySelector('.sh-peers');

    this.thead.append(el('th', { class: 'sh-corner' }));
    const c0 = el('col');
    c0.style.width = '46px';
    this.colgroup.append(c0);
    this.ensureSize(MIN_ROWS - 1, MIN_COLS - 1);
    this.fitData();

    this.observers = [
      [this.cells, () => this.scheduleRefresh()],
      [this.styles, () => this.scheduleRefresh()],
      [this.merges, () => this.scheduleRefresh()],
      [this.layout, () => {
        this.applyLayout();
        this.scheduleRefresh();
      }],
    ];
    for (const [m, f] of this.observers) m.observe(f);
    // Formulas may read other sheets: refresh when any sheet changes.
    this.anyChange = (_, tr) => tr.local || this.scheduleRefresh();
    this.doc.on('afterTransaction', this.anyChange);
    this.applyLayout();
    this.refresh();
    this.select(0, 0);
  }

  destroy() {
    for (const [m, f] of this.observers) m.unobserve(f);
    this.doc.off('afterTransaction', this.anyChange);
  }

  // --- layout ---

  fitData() {
    let maxR = 0, maxC = 0;
    const see = (k) => {
      const [r, c] = unkey(k);
      if (r > maxR) maxR = r;
      if (c > maxC) maxC = c;
    };
    this.cells.forEach((v, k) => see(k));
    this.styles.forEach((v, k) => see(k));
    this.merges.forEach((v) => see(v));
    this.ensureSize(maxR + 30, maxC + 5);
  }

  ensureSize(r, c) {
    while (this.cols <= c) {
      const ci = this.cols++;
      this.thead.append(el('th', { class: 'sh-ch', 'data-c': ci }, colName(ci), el('span', { class: 'sh-resize', 'data-c': ci })));
      const col = el('col');
      col.style.width = (this.layout.get('w' + ci) || DEFAULT_W) + 'px';
      this.colgroup.append(col);
      for (let ri = 0; ri < this.rows; ri++) this.addCell(ri, ci);
    }
    while (this.rows <= r) {
      const ri = this.rows++;
      const tr = el('tr');
      const h = this.layout.get('h' + ri);
      if (h) tr.style.height = h + 'px';
      tr.append(el('th', { class: 'sh-rh', 'data-r': ri }, String(ri + 1), el('span', { class: 'sh-rresize', 'data-r': ri })));
      this.tbody.append(tr);
      this.tds[ri] = [];
      for (let ci = 0; ci < this.cols; ci++) this.addCell(ri, ci);
    }
  }

  addCell(r, c) {
    const td = el('td', { 'data-r': r, 'data-c': c });
    this.tbody.children[r].append(td);
    this.tds[r][c] = td;
  }

  applyLayout() {
    const cols = this.colgroup.children;
    for (let c = 0; c < this.cols; c++) cols[c + 1].style.width = (this.layout.get('w' + c) || DEFAULT_W) + 'px';
    for (let r = 0; r < this.rows; r++) {
      const h = this.layout.get('h' + r);
      this.tbody.children[r].style.height = h ? h + 'px' : '';
    }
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
    this.book.invalidate();
    this.fitData();
    const now = new Set();
    this.cells.forEach((v, k) => v !== '' && now.add(k));
    this.styles.forEach((v, k) => now.add(k));
    // Borders: each cell draws its own right and bottom line; a top or left
    // border is drawn by the neighbour above / to the left.
    const lines = new Map();
    const line = (r, c, side, css) => {
      if (r < 0 || c < 0) return;
      const k = key(r, c);
      const l = lines.get(k) || {};
      l[side] = css;
      lines.set(k, l);
    };
    this.styles.forEach((st, k) => {
      const [r, c] = unkey(k);
      const color = /^#[0-9a-f]{6}$/i.test(st.bc || '') ? st.bc : '#000';
      if (BORDER_CSS[st.br]) line(r, c, 'right', BORDER_CSS[st.br] + ' ' + color);
      if (BORDER_CSS[st.bb]) line(r, c, 'bottom', BORDER_CSS[st.bb] + ' ' + color);
      if (BORDER_CSS[st.bl]) line(r, c - 1, 'right', BORDER_CSS[st.bl] + ' ' + color);
      if (BORDER_CSS[st.bt]) line(r - 1, c, 'bottom', BORDER_CSS[st.bt] + ' ' + color);
    });
    for (const k of lines.keys()) now.add(k);

    for (const k of this.touched) {
      if (now.has(k)) continue;
      const [r, c] = unkey(k);
      const td = this.tds[r] && this.tds[r][c];
      if (td) {
        td.textContent = '';
        td.style.cssText = '';
        td.title = '';
      }
    }
    for (const k of now) {
      const [r, c] = unkey(k);
      const td = this.tds[r] && this.tds[r][c];
      if (!td) continue;
      const raw = this.cells.get(k);
      const st = this.styles.get(k);
      const v = raw == null || raw === '' ? null : this.book.value(this.id, r, c);
      let text = display(v), color = '';
      if (st && st.nf && typeof v === 'number') {
        const f = formatValue(v, st.nf);
        if (f) {
          text = f.text;
          color = f.color;
        }
      }
      if (td.textContent !== text) td.textContent = text;
      let css = styleCSS(st, v);
      if (color) css += ';color:' + color;
      if (v instanceof FErr) css += ';color:var(--danger)';
      const l = lines.get(k);
      if (l && l.right) css += ';border-right:' + l.right;
      if (l && l.bottom) css += ';border-bottom:' + l.bottom;
      if (td.style.cssText !== css) td.style.cssText = css;
      td.title = v instanceof FErr ? v.code + ' in ' + raw : '';
    }
    this.touched = now;
    this.applyMerges();
    this.applyFreeze();
    if (!this.editing) this.showActive();
    this.drawSelection();
  }

  mergeList() {
    const list = [];
    this.merges.forEach((v, k) => {
      const [r1, c1] = unkey(k), [r2, c2] = unkey(v);
      list.push({ r1, c1, r2, c2 });
    });
    return list;
  }

  mergeAt(r, c) {
    return this.mergeList().find((m) => r >= m.r1 && r <= m.r2 && c >= m.c1 && c <= m.c2);
  }

  applyMerges() {
    for (const td of this.mergedTds) {
      td.hidden = false;
      td.colSpan = 1;
      td.rowSpan = 1;
    }
    this.mergedTds = [];
    for (const m of this.mergeList()) {
      this.ensureSize(m.r2, m.c2);
      for (let r = m.r1; r <= m.r2; r++) {
        for (let c = m.c1; c <= m.c2; c++) {
          const td = this.tds[r][c];
          this.mergedTds.push(td);
          if (r === m.r1 && c === m.c1) {
            td.colSpan = m.c2 - m.c1 + 1;
            td.rowSpan = m.r2 - m.r1 + 1;
          } else td.hidden = true;
        }
      }
    }
  }

  applyFreeze() {
    for (const td of this.stickyTds) {
      td.style.position = '';
      td.style.top = '';
      td.style.left = '';
      td.style.zIndex = '';
      td.classList.remove('sh-frozen');
    }
    this.stickyTds = [];
    const fr = Math.min(this.layout.get('fr') || 0, 50), fc = Math.min(this.layout.get('fc') || 0, 20);
    if (!fr && !fc) return;
    const headH = this.thead.offsetHeight || DEFAULT_H, headW = 46;
    let top = headH;
    const tops = [];
    for (let r = 0; r < fr && r < this.rows; r++) {
      tops[r] = top;
      top += this.tbody.children[r].offsetHeight || DEFAULT_H;
    }
    let left = headW;
    const lefts = [];
    for (let c = 0; c < fc && c < this.cols; c++) {
      lefts[c] = left;
      left += parseInt(this.colgroup.children[c + 1].style.width, 10) || DEFAULT_W;
    }
    const stick = (td, r, c) => {
      td.style.position = 'sticky';
      if (r < fr) td.style.top = tops[r] + 'px';
      if (c < fc) td.style.left = lefts[c] + 'px';
      td.style.zIndex = r < fr && c < fc ? 3 : 2;
      td.classList.add('sh-frozen');
      this.stickyTds.push(td);
    };
    for (let r = 0; r < this.rows; r++) {
      if (r >= fr && !fc) break;
      for (let c = 0; c < this.cols; c++) {
        if (r >= fr && c >= fc) break;
        stick(this.tds[r][c], r, c);
      }
    }
    for (let r = 0; r < fr; r++) {
      const th = this.tbody.children[r].firstChild;
      th.style.top = tops[r] + 'px';
      th.style.zIndex = 4;
      this.stickyTds.push(th);
    }
  }

  // --- selection ---

  range() {
    let r1 = Math.min(this.anchor.r, this.active.r), r2 = Math.max(this.anchor.r, this.active.r);
    let c1 = Math.min(this.anchor.c, this.active.c), c2 = Math.max(this.anchor.c, this.active.c);
    // Grow over merged cells that stick out.
    for (let changed = true; changed;) {
      changed = false;
      for (const m of this.mergeList()) {
        if (m.r2 < r1 || m.r1 > r2 || m.c2 < c1 || m.c1 > c2) continue;
        if (m.r1 < r1 || m.r2 > r2 || m.c1 < c1 || m.c2 > c2) {
          r1 = Math.min(r1, m.r1);
          r2 = Math.max(r2, m.r2);
          c1 = Math.min(c1, m.c1);
          c2 = Math.max(c2, m.c2);
          changed = true;
        }
      }
    }
    return { r1, r2, c1, c2 };
  }

  select(r, c, extend) {
    r = Math.max(0, r);
    c = Math.max(0, c);
    this.ensureSize(r + 10, c + 3);
    const m = !extend && this.mergeAt(r, c);
    if (m) {
      r = m.r1;
      c = m.c1;
    }
    this.active = { r, c };
    if (!extend) this.anchor = { r, c };
    this.showActive();
    this.drawSelection();
    this.scrollIntoView(r, c);
    this.collab.awareness.setLocalStateField('cell', { s: this.id, r, c });
    if (this.ctx.onSelect) this.ctx.onSelect(this);
  }

  showActive() {
    const { r, c } = this.active;
    this.nameBox.value = addr(r, c);
    if (this.editing !== 'bar') this.bar.value = this.cells.get(key(r, c)) || '';
  }

  // Box of a range in table coordinates (merged cells included).
  rect(r1, c1, r2, c2) {
    const box = (r, c) => {
      const m = this.mergeAt(r, c);
      const td = m ? this.tds[m.r1][m.c1] : this.tds[r][c];
      return { l: td.offsetLeft, t: td.offsetTop, r: td.offsetLeft + td.offsetWidth, b: td.offsetTop + td.offsetHeight };
    };
    const a = box(r1, c1), b = box(r2, c2);
    return { left: a.l, top: a.t, width: Math.max(a.r, b.r) - a.l, height: Math.max(a.b, b.b) - a.t };
  }

  place(e, rc) {
    e.style.left = rc.left + 'px';
    e.style.top = rc.top + 'px';
    e.style.width = rc.width + 'px';
    e.style.height = rc.height + 'px';
  }

  drawSelection() {
    if (!this.tds.length) return;
    const g = this.range();
    this.place(this.selBox, this.rect(g.r1, g.c1, g.r2, g.c2));
    const m = this.mergeAt(g.r1, g.c1);
    const oneMerged = m && m.r1 === g.r1 && m.c1 === g.c1 && m.r2 === g.r2 && m.c2 === g.c2;
    this.selBox.hidden = (g.r1 === g.r2 && g.c1 === g.c2) || oneMerged;
    this.place(this.activeBox, this.rect(this.active.r, this.active.c, this.active.r, this.active.c));
    for (const th of this.table.querySelectorAll('th.on')) th.classList.remove('on');
    for (let c = g.c1; c <= g.c2 && c < this.cols; c++) this.thead.children[c + 1].classList.add('on');
    for (let r = g.r1; r <= g.r2 && r < this.rows; r++) this.tbody.children[r].firstChild.classList.add('on');
    this.drawPeers();
  }

  drawPeers() {
    this.peerLayer.textContent = '';
    this.collab.awareness.getStates().forEach((st, id) => {
      if (id === this.doc.clientID || !st.cell || !st.user || st.cell.s !== this.id) return;
      const { r, c } = st.cell;
      if (!this.tds[r] || !this.tds[r][c]) return;
      const box = el('div', { class: 'sh-peer' }, el('span', {}, st.user.name));
      box.style.borderColor = st.user.color;
      box.firstChild.style.background = st.user.color;
      this.place(box, this.rect(r, c, r, c));
      this.peerLayer.append(box);
    });
  }

  scrollIntoView(r, c) {
    const td = this.tds[r][c];
    const s = this.scroll;
    const fr = this.layout.get('fr') || 0, fc = this.layout.get('fc') || 0;
    let headH = this.thead.offsetHeight, headW = 46;
    for (let i = 0; i < fr; i++) headH += this.tbody.children[i].offsetHeight;
    for (let i = 0; i < fc; i++) headW += parseInt(this.colgroup.children[i + 1].style.width, 10) || DEFAULT_W;
    if (r >= fr) {
      if (td.offsetTop - headH < s.scrollTop) s.scrollTop = td.offsetTop - headH;
      else if (td.offsetTop + td.offsetHeight > s.scrollTop + s.clientHeight) s.scrollTop = td.offsetTop + td.offsetHeight - s.clientHeight;
    }
    if (c >= fc) {
      if (td.offsetLeft - headW < s.scrollLeft) s.scrollLeft = td.offsetLeft - headW;
      else if (td.offsetLeft + td.offsetWidth > s.scrollLeft + s.clientWidth) s.scrollLeft = td.offsetLeft + td.offsetWidth - s.clientWidth;
    }
  }

  // --- changes ---

  transact(fn) {
    if (!this.canWrite) return;
    this.doc.transact(fn, LOCAL);
  }

  setCells(changes) {
    this.transact(() => {
      for (const [k, v] of changes) {
        if (this.cache.has(k)) this.cache.delete(k);
        if (v === '' || v == null) {
          if (this.cells.has(k)) this.cells.delete(k);
        } else if (this.cells.get(k) !== v) this.cells.set(k, v);
      }
    });
  }

  eachSelected(fn) {
    const g = this.range();
    for (let r = g.r1; r <= g.r2; r++) for (let c = g.c1; c <= g.c2; c++) fn(r, c, g);
  }

  putStyle(k, st) {
    for (const p of Object.keys(st)) if (st[p] === '' || st[p] === false || st[p] == null || st[p] === 0) delete st[p];
    if (Object.keys(st).length) this.styles.set(k, st);
    else if (this.styles.has(k)) this.styles.delete(k);
  }

  setStyle(patch) {
    this.transact(() => this.eachSelected((r, c) => {
      const k = key(r, c);
      this.putStyle(k, Object.assign({}, this.styles.get(k) || {}, patch));
    }));
  }

  activeStyle() {
    return this.styles.get(key(this.active.r, this.active.c)) || {};
  }

  toggleStyle(prop) {
    this.setStyle({ [prop]: !this.activeStyle()[prop] });
  }

  setBorders(kind) {
    this.transact(() => this.eachSelected((r, c, g) => {
      const k = key(r, c);
      const st = Object.assign({}, this.styles.get(k) || {});
      for (const p of ['bt', 'br', 'bb', 'bl', 'bc']) delete st[p];
      if (kind === 'all') Object.assign(st, { bt: 'thin', br: 'thin', bb: 'thin', bl: 'thin' });
      if (kind === 'outer' || kind === 'thick') {
        const w = kind === 'thick' ? 'medium' : 'thin';
        if (r === g.r1) st.bt = w;
        if (r === g.r2) st.bb = w;
        if (c === g.c1) st.bl = w;
        if (c === g.c2) st.br = w;
      }
      if (kind === 'bottom' && r === g.r2) st.bb = 'thin';
      this.putStyle(k, st);
    }));
  }

  clearFormat() {
    this.transact(() => this.eachSelected((r, c) => this.styles.delete(key(r, c))));
  }

  toggleMerge() {
    const g = this.range();
    const exact = this.merges.get(key(g.r1, g.c1)) === key(g.r2, g.c2);
    this.transact(() => {
      for (const m of this.mergeList()) {
        if (m.r2 >= g.r1 && m.r1 <= g.r2 && m.c2 >= g.c1 && m.c1 <= g.c2) this.merges.delete(key(m.r1, m.c1));
      }
      if (!exact && (g.r1 !== g.r2 || g.c1 !== g.c2)) this.merges.set(key(g.r1, g.c1), key(g.r2, g.c2));
    });
    this.anchor = { r: g.r1, c: g.c1 };
    this.active = { r: g.r1, c: g.c1 };
    this.scheduleRefresh();
  }

  setFreeze(kind) {
    const { r, c } = this.active;
    const fr = { none: 0, row: 1, col: 0, both: 1, here: r }[kind];
    const fc = { none: 0, row: 0, col: 1, both: 1, here: c }[kind];
    this.transact(() => {
      if (fr) this.layout.set('fr', fr);
      else this.layout.delete('fr');
      if (fc) this.layout.set('fc', fc);
      else this.layout.delete('fc');
    });
  }

  // --- editing ---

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
    let v = this.editing === 'bar' ? this.bar.value : this.input.value;
    this.editing = null;
    this.input.hidden = true;
    const { r, c } = this.active;
    const k = key(r, c);
    // Dates typed as 2026-11-15 or 15.11.2026 become date values.
    let m, nf = null;
    if (this.xlsx && (m = /^(\d{4})-(\d{1,2})-(\d{1,2})$/.exec(v.trim()))) {
      v = String(dateToSerial(+m[1], +m[2], +m[3]));
      nf = 'yyyy-mm-dd';
    } else if (this.xlsx && (m = /^(\d{1,2})\.(\d{1,2})\.(\d{4})$/.exec(v.trim()))) {
      v = String(dateToSerial(+m[3], +m[2], +m[1]));
      nf = 'dd.mm.yyyy';
    }
    this.transact(() => {
      this.setCells([[k, v]]);
      if (nf && !(this.styles.get(k) || {}).nf) this.styles.set(k, Object.assign({}, this.styles.get(k) || {}, { nf }));
    });
    this.scroll.focus({ preventScroll: true });
    const mm = this.mergeAt(r, c);
    this.select((moveR > 0 && mm ? mm.r2 : r) + (moveR || 0), (moveC > 0 && mm ? mm.c2 : c) + (moveC || 0));
  }

  cancel() {
    this.editing = null;
    this.input.hidden = true;
    this.showActive();
    this.scroll.focus({ preventScroll: true });
  }

  clearSelection() {
    const ch = [];
    this.eachSelected((r, c) => ch.push([key(r, c), '']));
    this.setCells(ch);
  }

  copy(e, cut) {
    const g = this.range(), rows = [], styles = [], shown = [];
    for (let r = g.r1; r <= g.r2; r++) {
      const row = [], srow = [], trow = [];
      for (let c = g.c1; c <= g.c2; c++) {
        row.push(this.cells.get(key(r, c)) || '');
        srow.push(this.styles.get(key(r, c)) || null);
        trow.push(this.tds[r][c].textContent);
      }
      rows.push(row);
      styles.push(srow);
      shown.push(trow);
    }
    e.clipboardData.setData('text/plain', toTSV(shown));
    try {
      e.clipboardData.setData('application/x-talanor-cells', JSON.stringify({ r: g.r1, c: g.c1, rows, styles }));
    } catch { /* not supported by every browser */ }
    e.preventDefault();
    if (cut) this.clearSelection();
  }

  paste(e) {
    if (!this.canWrite) return;
    e.preventDefault();
    let data = null;
    try {
      data = JSON.parse(e.clipboardData.getData('application/x-talanor-cells') || 'null');
    } catch { /* plain text */ }
    const { r, c } = this.active;
    let rows, styles = null, dr = 0, dc = 0;
    if (data && Array.isArray(data.rows)) {
      rows = data.rows;
      styles = this.xlsx ? data.styles : null;
      dr = r - data.r;
      dc = c - data.c;
    } else rows = parseTSV(e.clipboardData.getData('text/plain'));
    const width = Math.max(1, ...rows.map((x) => x.length));
    this.ensureSize(r + rows.length, c + width);
    this.transact(() => {
      rows.forEach((row, i) => row.forEach((v, j) => {
        if (v && v[0] === '=' && (dr || dc)) v = '=' + moveFormula(v.slice(1), dr, dc);
        const k = key(r + i, c + j);
        this.setCells([[k, v]]);
        if (styles) {
          const st = styles[i] && styles[i][j];
          if (st) this.styles.set(k, st);
          else if (this.styles.has(k)) this.styles.delete(k);
        }
      }));
    });
    this.anchor = { r, c };
    this.active = { r: r + rows.length - 1, c: c + width - 1 };
    this.showActive();
    this.drawSelection();
  }

  // Inserts (count > 0) or deletes (count < 0) rows or columns at index at.
  shift(axis, at, count) {
    if (!this.canWrite) return;
    const name = (sheetList(this.doc).find((s) => s.id === this.id) || {}).name;
    const move = (k) => {
      const [r, c] = unkey(k);
      let idx = axis === 'r' ? r : c;
      if (count < 0 && idx >= at && idx < at - count) return null;
      if (idx >= at) idx += count;
      return axis === 'r' ? key(idx, c) : key(r, idx);
    };
    const remap = (map, fn) => {
      const next = new Map();
      map.forEach((v, k) => {
        const nk = move(k);
        if (nk) next.set(nk, fn ? fn(v) : v);
      });
      for (const k of [...map.keys()]) if (!next.has(k)) map.delete(k);
      for (const [k, v] of next) if (JSON.stringify(map.get(k)) !== JSON.stringify(v)) map.set(k, v);
    };
    this.transact(() => {
      remap(this.cells, (v) => (v[0] === '=' ? '=' + shiftFormula(v.slice(1), axis, at, count, { sheet: name }) : v));
      remap(this.styles);
      remap(this.cache);
      // Formulas on other sheets that point here.
      for (const s of sheetList(this.doc)) {
        if (s.id === this.id) continue;
        const { cells } = sheetMaps(this.doc, s.id);
        cells.forEach((v, k) => {
          if (v[0] !== '=') return;
          const nv = '=' + shiftFormula(v.slice(1), axis, at, count, { sheet: name, same: false });
          if (nv !== v) cells.set(k, nv);
        });
      }
      const prefix = axis === 'r' ? 'h' : 'w';
      const sizes = new Map();
      this.layout.forEach((v, k) => {
        if (k[0] === prefix && /^\d+$/.test(k.slice(1))) sizes.set(+k.slice(1), v);
      });
      for (const i of sizes.keys()) this.layout.delete(prefix + i);
      for (const [i, v] of sizes) {
        if (count < 0 && i >= at && i < at - count) continue;
        this.layout.set(prefix + (i >= at ? i + count : i), v);
      }
      const merges = this.mergeList();
      this.merges.clear();
      for (const m of merges) {
        let [a, b] = axis === 'r' ? [m.r1, m.r2] : [m.c1, m.c2];
        if (count > 0) {
          if (a >= at) a += count;
          if (b >= at) b += count;
        } else {
          const del = -count;
          if (a >= at && b < at + del) continue; // deleted entirely
          a = a >= at + del ? a - del : a >= at ? at : a;
          b = b >= at + del ? b - del : b >= at ? at - 1 : b;
        }
        if (b < a) continue;
        const nm = axis === 'r' ? { ...m, r1: a, r2: b } : { ...m, c1: a, c2: b };
        if (nm.r1 !== nm.r2 || nm.c1 !== nm.c2) this.merges.set(key(nm.r1, nm.c1), key(nm.r2, nm.c2));
      }
    });
  }

  // Inserts as many rows / columns as are selected, before or after the selection.
  insertLines(axis, after) {
    const g = this.range();
    const [a, b] = axis === 'r' ? [g.r1, g.r2] : [g.c1, g.c2];
    this.shift(axis, after ? b + 1 : a, b - a + 1);
    if (after) {
      // Select the new lines.
      const n = b - a + 1;
      if (axis === 'r') {
        this.anchor = { r: b + 1, c: g.c1 };
        this.active = { r: b + n, c: g.c2 };
      } else {
        this.anchor = { r: g.r1, c: b + 1 };
        this.active = { r: g.r2, c: b + n };
      }
    }
    this.scheduleRefresh();
  }

  deleteLines(axis) {
    const g = this.range();
    const [a, b] = axis === 'r' ? [g.r1, g.r2] : [g.c1, g.c2];
    this.shift(axis, a, -(b - a + 1));
    this.anchor = { r: g.r1, c: g.c1 };
    this.active = { ...this.anchor };
    this.scheduleRefresh();
  }

  usedSize() {
    let maxR = -1, maxC = -1;
    this.cells.forEach((v, k) => {
      if (v === '') return;
      const [r, c] = unkey(k);
      if (r > maxR) maxR = r;
      if (c > maxC) maxC = c;
    });
    return { maxR, maxC };
  }

  /**
   * The range a sort applies to: the selection when it is wider than one
   * column (cut to the used rows), else the table around the active cell.
   */
  sortRange() {
    const { maxR, maxC } = this.usedSize();
    if (maxR < 0) return null;
    const g = this.range();
    if (g.c2 > g.c1) {
      const r2 = Math.min(g.r2, maxR), c2 = Math.min(g.c2, maxC);
      return r2 >= g.r1 && c2 >= g.c1 ? { r1: g.r1, r2, c1: g.c1, c2 } : null;
    }
    const filled = (r, c) => {
      const v = this.cells.get(key(r, c));
      return v != null && v !== '';
    };
    // Start at the active cell, or the first filled cell of a selected column.
    let { r, c } = this.active;
    if (!filled(r, c)) {
      r = -1;
      for (let y = g.r1; y <= Math.min(g.r2, maxR); y++) if (filled(y, c)) {
        r = y;
        break;
      }
      if (r < 0) return null;
    }
    return currentRegion(filled, r, c, maxR, maxC);
  }

  hasHeader(g) {
    return looksLikeHeader((r, c) => this.book.value(this.id, r, c), g, this.layout.get('fr') || 0);
  }

  /**
   * Sorts the rows of range g by keys [{col, desc}], leaving a header row in
   * place. Cell contents and formatting move with their rows; relative
   * references of moved formulas follow them like a copy. Returns an error
   * message or ''.
   */
  sort(g, keys, header) {
    if (!this.canWrite) return '';
    for (const m of this.mergeList()) {
      if (m.r2 >= g.r1 && m.r1 <= g.r2 && m.c2 >= g.c1 && m.c1 <= g.c2) return 'Ranges with merged cells cannot be sorted. Unmerge them first.';
    }
    const top = header ? g.r1 + 1 : g.r1;
    const n = g.r2 - top + 1;
    if (n < 2) return '';
    this.book.invalidate();
    const order = sortOrder(n, keys.map((k) => ({ desc: k.desc, get: (i) => this.book.value(this.id, top + i, k.col) })));
    if (order.every((src, i) => src === i)) return '';
    const old = [];
    for (let i = 0; i < n; i++) {
      const row = [];
      for (let c = g.c1; c <= g.c2; c++) {
        const k = key(top + i, c);
        row.push([this.cells.get(k), this.styles.get(k), this.cache.get(k)]);
      }
      old.push(row);
    }
    const put = (map, k, v) => {
      if (v === undefined || v === '') {
        if (map.has(k)) map.delete(k);
      } else if (JSON.stringify(map.get(k)) !== JSON.stringify(v)) map.set(k, v);
    };
    this.transact(() => {
      order.forEach((src, i) => {
        if (src === i) return;
        old[src].forEach(([raw, st, cached], j) => {
          const k = key(top + i, g.c1 + j);
          if (raw && raw[0] === '=') raw = '=' + moveFormula(raw.slice(1), i - src, 0);
          put(this.cells, k, raw);
          put(this.styles, k, st);
          put(this.cache, k, cached);
        });
      });
    });
    this.anchor = { r: g.r1, c: g.c1 };
    this.active = { r: g.r2, c: g.c2 };
    this.scheduleRefresh();
    return '';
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

  startResize(e, axis) {
    if (!this.canWrite) return;
    e.preventDefault();
    const i = +(axis === 'c' ? e.target.dataset.c : e.target.dataset.r);
    const target = axis === 'c' ? this.colgroup.children[i + 1] : this.tbody.children[i];
    const start = axis === 'c' ? e.clientX : e.clientY;
    const startSize = axis === 'c' ? parseInt(target.style.width, 10) || DEFAULT_W : target.offsetHeight || DEFAULT_H;
    let size = startSize;
    const onMove = (ev) => {
      size = Math.max(axis === 'c' ? 24 : 16, Math.min(axis === 'c' ? 1000 : 600, startSize + (axis === 'c' ? ev.clientX : ev.clientY) - start));
      if (axis === 'c') target.style.width = size + 'px';
      else target.style.height = size + 'px';
      this.drawSelection();
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
      if (size !== startSize) this.transact(() => this.layout.set((axis === 'c' ? 'w' : 'h') + i, size));
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  }
}

// --- the page: toolbar, sheet tabs, events ---

export class App {
  constructor(root, collab, init) {
    this.root = root;
    this.collab = collab;
    this.doc = collab.doc;
    this.init = init;
    this.format = format(this.doc);
    this.canWrite = init.canWrite;
    this.book = new Book(this.doc);
    this.undo = new Y.UndoManager([this.doc.getArray('sheets'), this.doc.getMap('book')], { trackedOrigins: new Set([LOCAL]) });
    this.scoped = new Set();
    this.ctx = { collab, book: this.book, canWrite: this.canWrite, format: this.format, onSelect: () => this.updateToolbar() };
    this.scroll = root.querySelector('.sh-scroll');
    this.menu = root.querySelector('.sh-menu');
    this.tabs = root.querySelector('#sh-tabs');
    this.tools = root.querySelector('#sh-tools');
    this.grid = null;

    this.buildToolbar();
    this.bindGridEvents();
    this.doc.getArray('sheets').observeDeep(() => this.renderTabs());
    collab.awareness.on('change', () => {
      if (this.grid) this.grid.drawPeers();
      this.renderTabs();
    });
    const first = sheetList(this.doc)[0];
    this.show(first ? first.id : null);
    if (init.notice) this.showNotice();
  }

  show(id) {
    if (!id) {
      if (!this.canWrite) return;
      this.doc.transact(() => (id = addSheet(this.doc, 'Sheet1')), LOCAL);
    }
    if (this.grid) this.grid.destroy();
    this.current = id;
    if (!this.scoped.has(id)) {
      const m = sheetMaps(this.doc, id);
      this.undo.addToScope([m.cells, m.styles, m.layout, m.merges, m.cache]);
      this.scoped.add(id);
    }
    this.grid = new Grid(this.root, this.ctx, id);
    this.renderTabs();
    this.updateToolbar();
    this.scroll.focus({ preventScroll: true });
  }

  showNotice() {
    const box = this.root.querySelector('#sh-notice');
    box.hidden = false;
    box.textContent = '';
    box.append(el('span', {}, this.init.notice + ' '),
      el('button', { class: 'btn small', type: 'button', onclick: () => this.saveAs(' (editable).xlsx') }, 'Make an editable copy'));
  }

  async saveAs(suffix) {
    const base = this.init.name.replace(/\.(xlsx|csv)$/i, '');
    const model = JSON.stringify(yDocToModel(this.doc, this.book));
    const res = await this.collab.post('saveas', { name: base + suffix, content: model });
    if (res.ok && res.data.url) location.href = res.data.url;
    else alert(res.error || 'Could not create the file.');
  }

  // --- toolbar ---

  buildToolbar() {
    const t = this.tools;
    const btn = (name, title, fn) => {
      const b = el('button', { type: 'button', class: 'sh-btn', title, 'aria-label': title });
      b.innerHTML = icon(name);
      b.addEventListener('mousedown', (e) => e.preventDefault());
      b.addEventListener('click', () => {
        fn();
        this.updateToolbar();
        this.scroll.focus({ preventScroll: true });
      });
      t.append(b);
      return b;
    };
    const sep = () => t.append(el('span', { class: 'sh-sep' }));
    const select = (title, options, fn) => {
      const s = el('select', { title, 'aria-label': title, class: 'sh-select' });
      for (const [v, label] of options) s.append(el('option', { value: v }, label));
      s.addEventListener('change', () => {
        fn(s.value);
        this.updateToolbar();
        this.scroll.focus({ preventScroll: true });
      });
      t.append(s);
      return s;
    };
    const g = () => this.grid;
    this.buttons = {};
    if (this.canWrite) {
      btn('undo', 'Undo (Ctrl+Z)', () => this.undo.undo());
      btn('redo', 'Redo (Ctrl+Y)', () => this.undo.redo());
      sep();
      this.linesSel = select('Rows and columns', [['', 'Rows & columns'], ...this.lineActions().map(([label, , v]) => [v, label])],
        (v) => {
          const a = this.lineActions().find((x) => x[2] === v);
          if (a) a[1]();
        });
      btn('sortAsc', 'Sort A → Z by the selected column', () => this.quickSort(false));
      btn('sortDesc', 'Sort Z → A by the selected column', () => this.quickSort(true));
      btn('sortMulti', 'Sort by several columns…', () => this.openSort());
      sep();
    }
    if (this.format !== 'xlsx') {
      if (this.canWrite) {
        t.append(el('span', { class: 'sh-csvnote' }, 'CSV files keep only values and formulas.'),
          el('button', { type: 'button', class: 'btn small', onclick: () => this.saveAs('.xlsx') }, 'Convert to .xlsx'));
      }
      return;
    }
    if (!this.canWrite) return;
    this.fmtSel = select('Number format', FORMATS.map((f) => [f.code, f.label]).concat([['__custom', 'Custom…']]), (v) => {
      if (v === '__custom') {
        const code = prompt('Number format code (as in Excel), e.g. #,##0.00 "kg"', g().activeStyle().nf || '');
        if (code != null) g().setStyle({ nf: code.trim() });
      } else g().setStyle({ nf: v });
    });
    btn('decMinus', 'Fewer decimals', () => g().setStyle({ nf: adjustDecimals(g().activeStyle().nf || '0.00', -1) }));
    btn('decPlus', 'More decimals', () => g().setStyle({ nf: adjustDecimals(g().activeStyle().nf || '0', 1) }));
    sep();
    this.sizeSel = select('Font size', [['', 'Size']].concat([8, 9, 10, 11, 12, 14, 16, 18, 20, 24, 28, 36].map((n) => [String(n), String(n)])),
      (v) => g().setStyle({ fs: v ? +v : 0 }));
    this.buttons.b = btn('bold', 'Bold (Ctrl+B)', () => g().toggleStyle('b'));
    this.buttons.i = btn('italic', 'Italic (Ctrl+I)', () => g().toggleStyle('i'));
    this.buttons.u = btn('underline', 'Underline (Ctrl+U)', () => g().toggleStyle('u'));
    this.buttons.s = btn('strike', 'Strikethrough', () => g().toggleStyle('s'));
    const color = (title, prop, def, letter) => {
      const wrap = el('label', { class: 'sh-color', title });
      const sw = el('span', { class: 'sh-swatch' }, letter);
      const input = el('input', { type: 'color', value: def, 'aria-label': title });
      input.addEventListener('change', () => {
        g().setStyle({ [prop]: input.value });
        this.updateToolbar();
      });
      const clear = el('button', { type: 'button', class: 'sh-x', title: 'No ' + title.toLowerCase(), 'aria-label': 'No ' + title.toLowerCase() }, '×');
      clear.addEventListener('mousedown', (e) => e.preventDefault());
      clear.addEventListener('click', () => {
        g().setStyle({ [prop]: '' });
        this.updateToolbar();
      });
      wrap.append(sw, input);
      t.append(wrap, clear);
      return sw;
    };
    this.fcSw = color('Text colour', 'fc', '#c00000', 'A');
    this.bgSw = color('Fill colour', 'bg', '#fff2cc', '');
    sep();
    for (const a of ['left', 'center', 'right']) {
      this.buttons[a] = btn(a, 'Align ' + a, () => g().setStyle({ ha: g().activeStyle().ha === a ? '' : a }));
    }
    this.buttons.wrap = btn('wrap', 'Wrap text', () => g().toggleStyle('wrap'));
    sep();
    this.borderSel = select('Borders', [['', 'Borders'], ['all', 'All borders'], ['outer', 'Outside border'], ['thick', 'Thick outside border'], ['bottom', 'Bottom border'], ['none', 'No borders']],
      (v) => v && g().setBorders(v));
    this.buttons.merge = btn('merge', 'Merge cells', () => g().toggleMerge());
    this.freezeSel = select('Freeze', [['', 'Freeze'], ['row', 'First row'], ['col', 'First column'], ['both', 'First row and column'], ['here', 'Rows and columns before the selected cell'], ['none', 'Nothing']],
      (v) => v && g().setFreeze(v));
    btn('clear', 'Clear formatting', () => g().clearFormat());
  }

  updateToolbar() {
    const g = this.grid;
    if (this.linesSel) {
      this.linesSel.value = '';
      const labels = new Map(this.lineActions().map(([label, , v]) => [v, label]));
      for (const o of this.linesSel.options) if (labels.has(o.value)) o.textContent = labels.get(o.value);
    }
    if (!g || this.format !== 'xlsx' || !this.canWrite || !this.fmtSel) return;
    const st = g.activeStyle();
    for (const p of ['b', 'i', 'u', 's', 'wrap']) this.buttons[p].classList.toggle('on', !!st[p]);
    for (const a of ['left', 'center', 'right']) this.buttons[a].classList.toggle('on', st.ha === a);
    this.buttons.merge.classList.toggle('on', !!g.mergeAt(g.active.r, g.active.c));
    this.fmtSel.value = FORMATS.some((f) => f.code === (st.nf || '')) ? st.nf || '' : '__custom';
    this.sizeSel.value = st.fs ? String(st.fs) : '';
    this.borderSel.value = '';
    this.freezeSel.value = '';
    this.fcSw.style.color = st.fc || '';
    this.fcSw.style.borderBottomColor = st.fc || 'var(--fg)';
    this.bgSw.style.background = st.bg || 'transparent';
  }

  // --- rows, columns, sorting ---

  /** [label, action, id] for inserting and deleting rows and columns around the selection. */
  lineActions() {
    const g = this.grid;
    const sel = g ? g.range() : { r1: 0, r2: 0, c1: 0, c2: 0 };
    const nr = sel.r2 - sel.r1 + 1, nc = sel.c2 - sel.c1 + 1;
    const rows = (n) => (n > 1 ? n + ' rows' : 'row'), cols = (n) => (n > 1 ? n + ' columns' : 'column');
    return [
      ['Insert ' + rows(nr) + ' above', () => this.grid.insertLines('r', false), 'row-above'],
      ['Insert ' + rows(nr) + ' below', () => this.grid.insertLines('r', true), 'row-below'],
      ['Insert ' + cols(nc) + ' left', () => this.grid.insertLines('c', false), 'col-left'],
      ['Insert ' + cols(nc) + ' right', () => this.grid.insertLines('c', true), 'col-right'],
      ['Delete ' + rows(nr), () => this.grid.deleteLines('r'), 'row-delete'],
      ['Delete ' + cols(nc), () => this.grid.deleteLines('c'), 'col-delete'],
    ];
  }

  /** Sorts the table around the selection by the active cell's column. */
  quickSort(desc) {
    const g = this.grid;
    const range = g.sortRange();
    if (!range) return;
    const col = Math.min(Math.max(g.active.c, range.c1), range.c2);
    const err = g.sort(range, [{ col, desc }], g.hasHeader(range));
    if (err) alert(err);
  }

  /** Sorts all used rows of the sheet by column c (from the column header's menu). */
  sortSheet(c, desc) {
    const g = this.grid;
    const { maxR, maxC } = g.usedSize();
    if (maxR < 1) return;
    const fr = Math.min(g.layout.get('fr') || 0, maxR);
    const range = { r1: fr, r2: maxR, c1: 0, c2: Math.max(maxC, c) };
    const header = !fr && g.hasHeader(range);
    const err = g.sort(range, [{ col: c, desc }], header);
    if (err) alert(err);
  }

  openSort() {
    const g = this.grid;
    const range = g.sortRange();
    if (!range) return alert('There is nothing to sort here. Select a cell inside a table first.');
    const dlg = el('dialog', { class: 'sh-dialog', 'aria-label': 'Sort range' });
    const headerBox = el('input', { type: 'checkbox' });
    headerBox.checked = g.hasHeader(range);
    const levels = el('div', { class: 'sh-levels' });
    const label = (c) => {
      const h = headerBox.checked ? display(this.book.value(g.id, range.r1, c)) : '';
      return 'Column ' + colName(c) + (h ? ' – ' + h : '');
    };
    const relabel = () => {
      for (const s of levels.querySelectorAll('select.sh-col')) {
        for (const o of s.options) o.textContent = label(+o.value);
      }
    };
    const addLevel = (col, desc) => {
      const colSel = el('select', { class: 'sh-select sh-col', 'aria-label': 'Column' });
      for (let c = range.c1; c <= range.c2; c++) colSel.append(el('option', { value: c }, label(c)));
      colSel.value = String(col);
      const dirSel = el('select', { class: 'sh-select', 'aria-label': 'Order' },
        el('option', { value: 'asc' }, 'A → Z, 1 → 9'), el('option', { value: 'desc' }, 'Z → A, 9 → 1'));
      dirSel.value = desc ? 'desc' : 'asc';
      const row = el('div', { class: 'sh-level' }, el('span', { class: 'sh-then' }), colSel, dirSel);
      row.append(el('button', { type: 'button', class: 'sh-x', title: 'Remove', 'aria-label': 'Remove this level', onclick: () => {
        row.remove();
        numberLevels();
      } }, '×'));
      levels.append(row);
      numberLevels();
    };
    const numberLevels = () => {
      [...levels.children].forEach((row, i) => {
        row.querySelector('.sh-then').textContent = i ? 'then by' : 'Sort by';
        row.querySelector('.sh-x').hidden = levels.children.length < 2;
      });
    };
    headerBox.addEventListener('change', relabel);
    const active = Math.min(Math.max(g.active.c, range.c1), range.c2);
    addLevel(active, false);
    const close = () => {
      dlg.close();
      dlg.remove();
      this.scroll.focus({ preventScroll: true });
    };
    const form = el('form', { method: 'dialog' },
      el('h2', {}, 'Sort ' + addr(range.r1, range.c1) + ':' + addr(range.r2, range.c2)),
      el('label', { class: 'sh-check' }, headerBox, ' The first row is a header'),
      levels,
      el('button', { type: 'button', class: 'btn light small sh-addlevel', onclick: () => {
        const used = new Set([...levels.querySelectorAll('select.sh-col')].map((s) => +s.value));
        let next = range.c1;
        while (used.has(next) && next < range.c2) next++;
        addLevel(next, false);
      } }, '+ Add another column'),
      el('div', { class: 'sh-dlgbtns' },
        el('button', { type: 'button', class: 'btn light', onclick: close }, 'Cancel'),
        el('button', { type: 'submit', class: 'btn' }, 'Sort')));
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      const seen = new Set(), keys = [];
      for (const row of levels.children) {
        const col = +row.querySelector('select.sh-col').value;
        if (seen.has(col)) continue;
        seen.add(col);
        keys.push({ col, desc: row.querySelectorAll('select')[1].value === 'desc' });
      }
      close();
      const err = g.sort(range, keys, headerBox.checked);
      if (err) alert(err);
    });
    dlg.addEventListener('cancel', (e) => {
      e.preventDefault();
      close();
    });
    dlg.append(form);
    this.root.append(dlg);
    dlg.showModal();
  }

  // --- sheet tabs ---

  renderTabs() {
    const list = sheetList(this.doc);
    if (this.current && !list.some((s) => s.id === this.current)) {
      if (list[0]) this.show(list[0].id);
      return;
    }
    this.tabs.textContent = '';
    if (this.format !== 'xlsx') {
      this.tabs.hidden = true;
      return;
    }
    const peersOn = new Map();
    this.collab.awareness.getStates().forEach((st, id) => {
      if (id !== this.doc.clientID && st.cell && st.user) peersOn.set(st.cell.s, st.user.color);
    });
    list.forEach((s, i) => {
      const tab = el('button', { type: 'button', class: 'sh-tab' + (s.id === this.current ? ' on' : ''), title: this.canWrite ? 'Double-click to rename, right-click for more' : s.name }, s.name);
      if (peersOn.has(s.id)) {
        const dot = el('span', { class: 'sh-tabdot' });
        dot.style.background = peersOn.get(s.id);
        tab.append(dot);
      }
      tab.addEventListener('click', () => s.id !== this.current && this.show(s.id));
      tab.addEventListener('dblclick', () => this.renameSheet(s));
      tab.addEventListener('contextmenu', (e) => {
        if (!this.canWrite) return;
        e.preventDefault();
        this.showMenu(e.clientX, e.clientY, [
          ['Rename…', () => this.renameSheet(s)],
          ['Move left', i > 0 && (() => this.moveSheet(i, i - 1))],
          ['Move right', i < list.length - 1 && (() => this.moveSheet(i, i + 1))],
          ['Delete sheet', list.length > 1 && (() => this.deleteSheet(s))],
        ]);
      });
      this.tabs.append(tab);
    });
    if (this.canWrite) {
      this.tabs.append(el('button', { type: 'button', class: 'sh-tab sh-addtab', title: 'Add a sheet', 'aria-label': 'Add a sheet', onclick: () => this.newSheet() }, '+'));
    }
  }

  uniqueName(base, except) {
    const names = new Set(sheetList(this.doc).filter((s) => s.id !== except).map((s) => s.name.toLowerCase()));
    if (!names.has(base.toLowerCase())) return base;
    for (let i = 2; ; i++) if (!names.has((base + ' ' + i).toLowerCase())) return base + ' ' + i;
  }

  newSheet() {
    let id;
    const n = sheetList(this.doc).length + 1;
    this.doc.transact(() => (id = addSheet(this.doc, this.uniqueName('Sheet' + n))), LOCAL);
    this.show(id);
  }

  renameSheet(s) {
    if (!this.canWrite) return;
    let name = prompt('Sheet name', s.name);
    if (name == null) return;
    name = name.replace(/[[\]:*?/\\]/g, '').trim().slice(0, 31);
    if (!name || name === s.name) return;
    name = this.uniqueName(name, s.id);
    this.doc.transact(() => {
      s.map.set('name', name);
      for (const x of sheetList(this.doc)) {
        const { cells } = sheetMaps(this.doc, x.id);
        cells.forEach((v, k) => {
          if (v[0] !== '=') return;
          const nv = '=' + renameSheetRefs(v.slice(1), s.name, name);
          if (nv !== v) cells.set(k, nv);
        });
      }
    }, LOCAL);
  }

  moveSheet(from, to) {
    const arr = this.doc.getArray('sheets');
    const s = arr.get(from);
    this.doc.transact(() => {
      const copy = new Y.Map();
      copy.set('id', s.get('id'));
      copy.set('name', s.get('name'));
      arr.delete(from, 1);
      arr.insert(to, [copy]);
    }, LOCAL);
  }

  deleteSheet(s) {
    if (!confirm('Delete the sheet "' + s.name + '" and everything on it?')) return;
    const i = sheetList(this.doc).findIndex((x) => x.id === s.id);
    this.doc.transact(() => {
      this.doc.getArray('sheets').delete(i, 1);
      for (const map of Object.values(sheetMaps(this.doc, s.id))) map.clear();
    }, LOCAL);
  }

  showMenu(x, y, items) {
    this.menu.textContent = '';
    for (const item of items) {
      if (!item) {
        this.menu.append(el('hr'));
        continue;
      }
      const [label, fn] = item;
      const b = el('button', { type: 'button', disabled: !fn }, label);
      if (fn) b.addEventListener('click', () => {
        this.menu.hidden = true;
        fn();
        this.scroll.focus({ preventScroll: true });
      });
      this.menu.append(b);
    }
    this.menu.hidden = false;
    this.menu.style.left = Math.min(x, innerWidth - 220) + 'px';
    this.menu.style.top = Math.max(0, Math.min(y, innerHeight - 37 * items.length)) + 'px';
    const first = this.menu.querySelector('button:not([disabled])');
    if (first) first.focus();
  }

  // --- grid events (bound once; they act on the current grid) ---

  cellAt(target) {
    const td = target.closest && target.closest('td');
    if (!td || !this.grid.tbody.contains(td)) return null;
    return { r: +td.dataset.r, c: +td.dataset.c };
  }

  bindGridEvents() {
    const s = this.scroll;
    const g = () => this.grid;
    let dragging = false;
    const selectLine = (axis, i, extend) => {
      const grid = g();
      if (axis === 'c') {
        if (!extend) grid.anchor = { r: 0, c: i };
        grid.anchor.r = 0;
        grid.active = { r: grid.rows - 1, c: i };
      } else {
        if (!extend) grid.anchor = { r: i, c: 0 };
        grid.anchor.c = 0;
        grid.active = { r: i, c: grid.cols - 1 };
      }
      grid.showActive();
      grid.drawSelection();
      this.updateToolbar();
    };
    s.addEventListener('mousedown', (e) => {
      if (e.button !== 0) return;
      if (e.target.classList.contains('sh-resize')) return g().startResize(e, 'c');
      if (e.target.classList.contains('sh-rresize')) return g().startResize(e, 'r');
      const th = e.target.closest('th');
      if (g().editing && e.target !== g().input) g().commit();
      if (th && (th.classList.contains('sh-ch') || th.classList.contains('sh-rh'))) {
        e.preventDefault();
        s.focus({ preventScroll: true });
        return th.classList.contains('sh-ch') ? selectLine('c', +th.dataset.c, e.shiftKey) : selectLine('r', +th.dataset.r, e.shiftKey);
      }
      const at = this.cellAt(e.target);
      if (!at) return;
      e.preventDefault();
      s.focus({ preventScroll: true });
      g().select(at.r, at.c, e.shiftKey);
      dragging = true;
    });
    s.addEventListener('mouseover', (e) => {
      if (!dragging) return;
      const at = this.cellAt(e.target);
      if (at) {
        g().active = at;
        g().showActive();
        g().drawSelection();
      }
    });
    window.addEventListener('mouseup', () => (dragging = false));
    s.addEventListener('dblclick', (e) => {
      if (this.cellAt(e.target)) g().startEdit();
    });
    s.addEventListener('contextmenu', (e) => {
      if (!this.canWrite) return;
      const cell = this.cellAt(e.target);
      if (cell) {
        e.preventDefault();
        if (g().editing) g().commit();
        const r = g().range();
        if (cell.r < r.r1 || cell.r > r.r2 || cell.c < r.c1 || cell.c > r.c2) g().select(cell.r, cell.c);
        const acts = this.lineActions();
        return this.showMenu(e.clientX, e.clientY, [
          ...acts.slice(0, 4).map(([l, f]) => [l, f]), null,
          ...acts.slice(4).map(([l, f]) => [l, f]), null,
          ['Sort A → Z by this column', () => this.quickSort(false)],
          ['Sort Z → A by this column', () => this.quickSort(true)],
          ['Sort by several columns…', () => this.openSort()],
        ]);
      }
      const th = e.target.closest('th');
      if (!th || !(th.classList.contains('sh-ch') || th.classList.contains('sh-rh'))) return;
      e.preventDefault();
      const axis = th.classList.contains('sh-rh') ? 'r' : 'c';
      const idx = axis === 'r' ? +th.dataset.r : +th.dataset.c;
      const r = g().range();
      if (!(axis === 'r' ? idx >= r.r1 && idx <= r.r2 : idx >= r.c1 && idx <= r.c2)) selectLine(axis, idx, false);
      const sel = g().range();
      const n = axis === 'r' ? sel.r2 - sel.r1 + 1 : sel.c2 - sel.c1 + 1;
      const first = axis === 'r' ? sel.r1 : sel.c1;
      this.showMenu(e.clientX, e.clientY, axis === 'r'
        ? [['Insert row above', () => g().shift('r', idx, 1)], ['Insert row below', () => g().shift('r', idx + 1, 1)],
           [n > 1 ? `Delete ${n} rows` : 'Delete row', () => g().shift('r', first, -n)]]
        : [['Insert column left', () => g().shift('c', idx, 1)], ['Insert column right', () => g().shift('c', idx + 1, 1)],
           [n > 1 ? `Delete ${n} columns` : 'Delete column', () => g().shift('c', first, -n)], null,
           ['Sort sheet A → Z by this column', () => this.sortSheet(idx, false)],
           ['Sort sheet Z → A by this column', () => this.sortSheet(idx, true)]]);
    });
    document.addEventListener('mousedown', (e) => {
      if (!this.menu.hidden && !this.menu.contains(e.target)) this.menu.hidden = true;
    });
    s.addEventListener('scroll', () => {
      if (g().rows - 20 < (s.scrollTop + s.clientHeight) / DEFAULT_H) g().ensureSize(g().rows + 50, 0);
    });
    s.addEventListener('keydown', (e) => this.onKey(e));
    const input = this.root.querySelector('.sh-input');
    const bar = this.root.querySelector('#sh-formula');
    const nameBox = this.root.querySelector('#sh-addr');
    input.addEventListener('keydown', (e) => this.onEditKey(e));
    input.addEventListener('input', () => (bar.value = input.value));
    bar.addEventListener('focus', () => {
      if (!this.canWrite) return;
      if (g().editing === 'cell') input.hidden = true;
      g().editing = 'bar';
    });
    bar.addEventListener('keydown', (e) => this.onEditKey(e));
    bar.addEventListener('blur', () => {
      if (g().editing === 'bar') g().commit();
    });
    nameBox.addEventListener('keydown', (e) => {
      if (e.key !== 'Enter') return;
      e.preventDefault();
      const [a, b] = nameBox.value.trim().split(':');
      const p = parseAddr(a), q = b ? parseAddr(b) : p;
      if (p && q) {
        g().select(p.r, p.c);
        if (b) {
          g().ensureSize(q.r, q.c);
          g().active = q;
          g().drawSelection();
        }
      }
      s.focus({ preventScroll: true });
    });
    document.addEventListener('copy', (e) => document.activeElement === s && g().copy(e, false));
    document.addEventListener('cut', (e) => document.activeElement === s && this.canWrite && g().copy(e, true));
    document.addEventListener('paste', (e) => document.activeElement === s && g().paste(e));
    window.addEventListener('resize', () => g().drawSelection());
  }

  onKey(e) {
    const g = this.grid;
    if (g.editing) return;
    const { r, c } = g.active;
    const mod = e.ctrlKey || e.metaKey;
    const page = Math.max(1, Math.floor(this.scroll.clientHeight / DEFAULT_H) - 1);
    const mm = g.mergeAt(r, c);
    const move = (dr, dc) => {
      e.preventDefault();
      if (e.shiftKey && e.key !== 'Tab' && e.key !== 'Enter') return g.select(g.active.r + dr, g.active.c + dc, true);
      // Leave a merged cell from its far side.
      g.select((mm && dr > 0 ? mm.r2 : r) + dr, (mm && dc > 0 ? mm.c2 : c) + dc);
    };
    switch (e.key) {
      case 'ArrowUp': return move(mod ? -r : -1, 0);
      case 'ArrowDown': return move(mod ? g.lastRow(c) - r : 1, 0);
      case 'ArrowLeft': return move(0, mod ? -c : -1);
      case 'ArrowRight': return move(0, mod ? g.lastCol(r) - c : 1);
      case 'PageUp': return move(-Math.min(r, page), 0);
      case 'PageDown': return move(page, 0);
      case 'Home': return move(mod ? -r : 0, -c);
      case 'Tab': return move(0, e.shiftKey ? (c ? -1 : 0) : 1);
      case 'Enter':
        e.preventDefault();
        if (e.shiftKey) return g.select(r - 1, c);
        return g.startEdit();
      case 'F2':
        e.preventDefault();
        return g.startEdit();
      case 'Delete':
      case 'Backspace':
        e.preventDefault();
        return g.clearSelection();
      case 'Escape':
        g.anchor = { ...g.active };
        return g.drawSelection();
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
        g.anchor = { r: 0, c: 0 };
        g.active = { r: g.rows - 1, c: g.cols - 1 };
        g.drawSelection();
      } else if ((k === 'b' || k === 'i' || k === 'u') && this.format === 'xlsx' && this.canWrite) {
        e.preventDefault();
        g.toggleStyle(k);
        this.updateToolbar();
      }
      return;
    }
    if (e.key.length === 1 && !e.altKey) {
      e.preventDefault();
      g.startEdit(e.key);
    }
  }

  onEditKey(e) {
    const g = this.grid;
    switch (e.key) {
      case 'Enter':
        if (e.altKey) {
          e.preventDefault();
          const t = e.target, p = t.selectionStart;
          t.value = t.value.slice(0, p) + '\n' + t.value.slice(t.selectionEnd);
          t.setSelectionRange(p + 1, p + 1);
          return;
        }
        e.preventDefault();
        return g.commit(e.shiftKey ? -1 : 1, 0);
      case 'Tab':
        e.preventDefault();
        return g.commit(0, e.shiftKey ? -1 : 1);
      case 'Escape':
        e.preventDefault();
        return g.cancel();
      case 'ArrowUp':
      case 'ArrowDown':
        if (g.editing === 'cell' && g.input.value[0] !== '=') {
          e.preventDefault();
          return g.commit(e.key === 'ArrowUp' ? -1 : 1, 0);
        }
    }
  }
}

export function mountSheets() {
  const root = document.getElementById('ed-app');
  if (!root) return null;
  const d = root.dataset;
  const user = { name: d.user, color: colorFor(d.user) };
  const statusEl = document.getElementById('ed-status');
  const banner = document.getElementById('ed-banner');
  const fnList = document.getElementById('sh-functions');
  if (fnList) for (const f of FUNCTIONS) fnList.append(el('option', { value: f + '(' }));
  let app = null, serialize = null;
  const collab = new Collab({
    api: d.api,
    file: +d.file,
    csrf: d.csrf,
    user,
    seed: (content, init) => seedFor(init.name)(content),
    serialize: (doc) => serialize(doc),
    onStatus: (s, detail) => {
      statusEl.textContent = statusText(s, detail);
      statusEl.dataset.state = s;
    },
    onPeers: (list) => renderPeers(document.getElementById('ed-peers'), list),
    onReset: (kind) => {
      banner.hidden = false;
      if (kind === 'deleted') {
        banner.textContent = 'This file was deleted.';
        if (app) app.canWrite = app.ctx.canWrite = false;
        return;
      }
      banner.textContent = 'The file was changed elsewhere. Loading the new version…';
      setTimeout(() => location.reload(), 1200);
    },
    onReady: (init) => {
      app = new App(root, collab, init);
      serialize = serializeFor(init.name, app.book);
      root.classList.add('ready');
      if (!init.canWrite) root.classList.add('readonly');
    },
  });
  window.talanorSheet = collab;
  return collab;
}
