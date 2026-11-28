// Whiteboards: a collaborative drawing board for .excalidraw files.
//
// The Yjs document holds the elements in the map "elements" (id → the
// element as Excalidraw stores it, plus _z for the stacking order) and the
// rest of the file (appState, files, …) in meta.rest. Changes replace whole
// elements, so two people editing the same shape at once end with the last
// change; different shapes merge. Elements this editor cannot draw are kept
// unchanged and shown as dashed boxes.
import { Collab, colorFor, Y } from '../collab/client.js';
import { statusText, renderPeers } from '../collab/ui.js';

const LOCAL = 'local';
const SVGNS = 'http://www.w3.org/2000/svg';
const STROKES = ['#1e1e1e', '#e03131', '#2f9e44', '#1971c2', '#f08c00', '#9c36b5'];
const FILLS = ['transparent', '#ffc9c9', '#b2f2bb', '#a5d8ff', '#ffec99', '#eebefa'];
const STICKY = '#ffec99';
const DRAWN = new Set(['rectangle', 'ellipse', 'diamond', 'line', 'arrow', 'freedraw', 'text', 'image']);
const MAX_IMAGE = 3 << 20;

const ICON = {
  select: '<path d="M6 3l12 8-5.5 1.5L15.5 19l-2.5 1.2-2.6-6.3L6 18z"/>',
  hand: '<path d="M8 12V6.5a1.5 1.5 0 0 1 3 0V11M11 10.5V5a1.5 1.5 0 0 1 3 0v5.5M14 10.5V6.5a1.5 1.5 0 0 1 3 0V14a6 6 0 0 1-6 6h-.5a6 6 0 0 1-4.8-2.4L3.6 14.2a1.5 1.5 0 0 1 2.3-1.9L8 14.5"/>',
  pen: '<path d="M4 20l1-4L16 5l3 3L8 19z"/><path d="M14 7l3 3"/>',
  rectangle: '<rect x="4" y="6" width="16" height="12" rx="1.5"/>',
  ellipse: '<ellipse cx="12" cy="12" rx="8.5" ry="6.5"/>',
  arrow: '<path d="M5 19L19 5M10 5h9v9"/>',
  line: '<path d="M5 19L19 5"/>',
  text: '<path d="M5 6V4h14v2M12 4v16M9 20h6"/>',
  sticky: '<path d="M4 4h16v10l-6 6H4z"/><path d="M14 20v-6h6"/>',
  eraser: '<path d="M8 20h12M4.5 15.5l9-9a2 2 0 0 1 2.8 0l2.2 2.2a2 2 0 0 1 0 2.8L12 18H7z"/><path d="M9 11l5 5"/>',
  undo: '<path d="M9 14L4 9l5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-3"/>',
  redo: '<path d="M15 14l5-5-5-5"/><path d="M20 9H10a6 6 0 0 0 0 12h3"/>',
  trash: '<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/>',
  front: '<rect x="8" y="8" width="12" height="12" rx="1.5"/><path d="M4 16V5a1 1 0 0 1 1-1h11"/>',
};
const TOOLS = [
  ['select', 'Select and move (V)', 'v'], ['hand', 'Move the board (H)', 'h'], ['pen', 'Draw (P)', 'p'],
  ['rectangle', 'Rectangle (R)', 'r'], ['ellipse', 'Ellipse (O)', 'o'], ['arrow', 'Arrow (A)', 'a'], ['line', 'Line (L)', 'l'],
  ['text', 'Text (T)', 't'], ['sticky', 'Sticky note (S)', 's'], ['eraser', 'Eraser (E)', 'e'],
];

const icon = (n) => '<svg viewBox="0 0 24 24" aria-hidden="true">' + ICON[n] + '</svg>';

function el(tag, attrs = {}, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'class') e.className = v;
    else if (k === 'html') e.innerHTML = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (v !== undefined && v !== null && v !== false) e.setAttribute(k, v === true ? '' : v);
  }
  for (const c of children) if (c != null) e.append(c);
  return e;
}

function svgEl(tag, attrs = {}) {
  const e = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs)) if (v !== undefined && v !== null) e.setAttribute(k, v);
  return e;
}

const rnd = () => Math.floor(Math.random() * 2 ** 31);
const newID = () => {
  const a = new Uint8Array(15);
  crypto.getRandomValues(a);
  return btoa(String.fromCharCode(...a)).replace(/[+/=]/g, (c) => ({ '+': 'x', '/': 'y', '=': '' }[c])).slice(0, 20);
};

// --- file <-> document ---

export function seedBoard(content) {
  const doc = new Y.Doc();
  let data = {};
  try { data = JSON.parse(content || '{}'); } catch { data = {}; }
  const { elements = [], ...rest } = data;
  doc.transact(() => {
    doc.getMap('meta').set('rest', rest);
    const els = doc.getMap('elements');
    elements.forEach((e, i) => {
      if (e && typeof e.id === 'string') els.set(e.id, { ...e, _z: i });
    });
  });
  return doc;
}

export function serializeBoard(doc) {
  const rest = doc.getMap('meta').get('rest') || {};
  const elements = [...doc.getMap('elements').values()]
    .sort((a, b) => (a._z ?? 0) - (b._z ?? 0) || (a.id < b.id ? -1 : 1))
    .map(({ _z, ...e }) => e);
  // Excalidraw's order of the fields; others the file had follow.
  const { type: _t, version, source, appState, files, ...others } = rest;
  return JSON.stringify({
    type: 'excalidraw',
    version: version || 2,
    source: source || 'talanor',
    elements,
    appState: appState || { viewBackgroundColor: '#ffffff' },
    files: files || {},
    ...others,
  });
}

function baseElement(type, x, y, style) {
  return {
    id: newID(), type, x, y, width: 0, height: 0, angle: 0,
    strokeColor: style.stroke, backgroundColor: 'transparent', fillStyle: 'solid', strokeWidth: style.width,
    strokeStyle: 'solid', roughness: 1, opacity: 100, groupIds: [], frameId: null, roundness: null,
    seed: rnd(), version: 1, versionNonce: rnd(), isDeleted: false, boundElements: null, updated: Date.now(),
    link: null, locked: false,
  };
}

function bump(e) {
  return { ...e, version: (e.version || 0) + 1, versionNonce: rnd(), updated: Date.now() };
}

// --- geometry ---

function bounds(e) {
  if (e.points && e.points.length) {
    let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
    for (const [px, py] of e.points) {
      x0 = Math.min(x0, px); y0 = Math.min(y0, py); x1 = Math.max(x1, px); y1 = Math.max(y1, py);
    }
    return { x: e.x + x0, y: e.y + y0, w: x1 - x0, h: y1 - y0 };
  }
  const w = e.width || 0, h = e.height || 0;
  return { x: Math.min(e.x, e.x + w), y: Math.min(e.y, e.y + h), w: Math.abs(w), h: Math.abs(h) };
}

function segDist(px, py, ax, ay, bx, by) {
  const dx = bx - ax, dy = by - ay;
  const l = dx * dx + dy * dy;
  let t = l ? ((px - ax) * dx + (py - ay) * dy) / l : 0;
  t = Math.max(0, Math.min(1, t));
  return Math.hypot(px - (ax + t * dx), py - (ay + t * dy));
}

function hits(e, x, y, tol) {
  if (e.points && e.points.length > 1) {
    for (let i = 1; i < e.points.length; i++) {
      const [ax, ay] = e.points[i - 1], [bx, by] = e.points[i];
      if (segDist(x, y, e.x + ax, e.y + ay, e.x + bx, e.y + by) <= tol + (e.strokeWidth || 1)) return true;
    }
    return false;
  }
  const b = bounds(e);
  return x >= b.x - tol && x <= b.x + b.w + tol && y >= b.y - tol && y <= b.y + b.h + tol;
}

// --- text layout ---

let measureCanvas = null;
const measureCtx = () => (measureCanvas ||= document.createElement('canvas').getContext('2d'));

function fontFor(e) {
  const fam = e.fontFamily === 3 || e.fontFamily === 8 ? 'ui-monospace, Menlo, Consolas, monospace'
    : e.fontFamily === 2 || e.fontFamily === 6 ? 'system-ui, -apple-system, "Segoe UI", sans-serif'
      : '"Virgil", "Comic Sans MS", "Segoe Print", "Chalkboard SE", cursive';
  return fam;
}

function wrapLines(text, width, size, family) {
  const ctx = measureCtx();
  ctx.font = `${size}px ${family}`;
  const out = [];
  for (const para of String(text).split('\n')) {
    if (!width) { out.push(para); continue; }
    let line = '';
    for (const word of para.split(/(\s+)/)) {
      const tryLine = line + word;
      if (line && ctx.measureText(tryLine).width > width) {
        out.push(line.trimEnd());
        line = word.trimStart();
      } else {
        line = tryLine;
      }
    }
    out.push(line);
  }
  return out;
}

function textSize(text, size, family) {
  const ctx = measureCtx();
  ctx.font = `${size}px ${family}`;
  const lines = String(text).split('\n');
  const w = Math.max(10, ...lines.map((l) => ctx.measureText(l).width));
  return { w: Math.ceil(w), h: Math.ceil(lines.length * size * 1.25) };
}

// --- the editor ---

class Board {
  constructor(root, collab, init) {
    this.root = root;
    this.collab = collab;
    this.doc = collab.doc;
    this.els = this.doc.getMap('elements');
    this.meta = this.doc.getMap('meta');
    this.canWrite = init.canWrite;
    this.stage = root.querySelector('#bd-stage');
    this.svg = root.querySelector('#bd-svg');
    this.textarea = root.querySelector('#bd-text');
    this.peersEl = root.querySelector('#bd-peers');
    this.tool = this.canWrite ? 'select' : 'hand';
    this.style = { stroke: STROKES[0], fill: FILLS[0], width: 2 };
    this.view = { x: 0, y: 0, s: 1 };
    this.selected = null;
    this.drag = null;
    this.editing = null;
    this.peers = [];
    this.undo = new Y.UndoManager(this.els, { trackedOrigins: new Set([LOCAL]), captureTimeout: 400 });

    const defs = svgEl('defs');
    for (const c of STROKES.concat(['#888'])) {
      const m = svgEl('marker', { id: 'ah' + c.slice(1), viewBox: '0 0 10 10', refX: '8', refY: '5', markerWidth: '7', markerHeight: '7', orient: 'auto-start-reverse' });
      m.append(svgEl('path', { d: 'M0 0 L10 5 L0 10 z', fill: c }));
      defs.append(m);
    }
    this.world = svgEl('g');
    this.overlay = svgEl('g');
    this.svg.append(defs, this.world, this.overlay);

    this.buildTools();
    this.bind();
    this.els.observe(() => this.render());
    this.meta.observe(() => this.render());
    this.fit();
    this.render();
  }

  // --- toolbar ---

  buildTools() {
    const bar = this.root.querySelector('#bd-tools');
    bar.replaceChildren();
    const group = (...kids) => el('div', { class: 'bd-group' }, ...kids);
    if (this.canWrite) {
      this.toolBtns = {};
      bar.append(group(...TOOLS.map(([id, title]) => {
        const b = el('button', { type: 'button', class: 'bd-btn', title, 'aria-label': title, html: icon(id === 'select' ? 'select' : id), onclick: () => this.setTool(id) });
        this.toolBtns[id] = b;
        return b;
      })));
      const swatch = (c, kind) => el('button', {
        type: 'button', class: 'bd-sw' + (c === 'transparent' ? ' none' : ''), title: kind === 'stroke' ? 'Line colour' : c === 'transparent' ? 'No fill' : 'Fill',
        'aria-label': (kind === 'stroke' ? 'Line colour ' : 'Fill ') + c, style: `--c:${c}`,
        onclick: () => this.setStyle(kind, c),
      });
      this.strokeBtns = STROKES.map((c) => swatch(c, 'stroke'));
      this.fillBtns = FILLS.map((c) => swatch(c, 'fill'));
      this.widthBtns = [1, 2, 4].map((w) => el('button', {
        type: 'button', class: 'bd-btn bd-w', title: ['Thin', 'Medium', 'Bold'][[1, 2, 4].indexOf(w)], 'aria-label': 'Line width ' + w,
        html: `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12h14" style="stroke-width:${w + 0.5}"/></svg>`,
        onclick: () => this.setStyle('width', w),
      }));
      bar.append(group(...this.strokeBtns), group(...this.fillBtns), group(...this.widthBtns));
      bar.append(group(
        el('button', { type: 'button', class: 'bd-btn', title: 'Undo (Ctrl+Z)', 'aria-label': 'Undo', html: icon('undo'), onclick: () => this.undo.undo() }),
        el('button', { type: 'button', class: 'bd-btn', title: 'Redo (Ctrl+Shift+Z)', 'aria-label': 'Redo', html: icon('redo'), onclick: () => this.undo.redo() }),
        el('button', { type: 'button', class: 'bd-btn', title: 'Bring to front', 'aria-label': 'Bring to front', html: icon('front'), onclick: () => this.toFront() }),
        el('button', { type: 'button', class: 'bd-btn', title: 'Delete (Del)', 'aria-label': 'Delete', html: icon('trash'), onclick: () => this.deleteSelected() }),
      ));
    } else {
      bar.append(el('span', { class: 'bd-ro' }, 'Read only'));
    }
    const zoom = this.root.querySelector('#bd-zoom');
    this.zoomLabel = el('button', { type: 'button', class: 'bd-btn bd-pct', title: 'Fit the board', onclick: () => { this.fit(); this.render(); } });
    zoom.replaceChildren(
      el('button', { type: 'button', class: 'bd-btn', title: 'Zoom out', 'aria-label': 'Zoom out', onclick: () => this.zoomBy(1 / 1.25) }, '−'),
      this.zoomLabel,
      el('button', { type: 'button', class: 'bd-btn', title: 'Zoom in', 'aria-label': 'Zoom in', onclick: () => this.zoomBy(1.25) }, '+'));
    this.updateTools();
  }

  updateTools() {
    if (this.toolBtns) for (const [id, b] of Object.entries(this.toolBtns)) b.classList.toggle('on', id === this.tool);
    if (this.strokeBtns) this.strokeBtns.forEach((b, i) => b.classList.toggle('on', STROKES[i] === this.style.stroke));
    if (this.fillBtns) this.fillBtns.forEach((b, i) => b.classList.toggle('on', FILLS[i] === this.style.fill));
    if (this.widthBtns) this.widthBtns.forEach((b, i) => b.classList.toggle('on', [1, 2, 4][i] === this.style.width));
    this.stage.dataset.tool = this.tool;
    if (this.zoomLabel) this.zoomLabel.textContent = Math.round(this.view.s * 100) + '%';
  }

  setTool(t) {
    this.commitText();
    this.tool = t;
    if (t !== 'select') this.selected = null;
    this.updateTools();
    this.render();
  }

  setStyle(kind, v) {
    this.style[kind === 'stroke' ? 'stroke' : kind === 'fill' ? 'fill' : 'width'] = v;
    const e = this.selected && this.els.get(this.selected);
    if (e && this.canWrite) {
      const patch = kind === 'stroke' ? { strokeColor: v } : kind === 'fill' ? { backgroundColor: v } : { strokeWidth: v };
      this.put(bump({ ...e, ...patch }));
    }
    this.updateTools();
  }

  // --- document changes ---

  put(...list) {
    this.doc.transact(() => { for (const e of list) this.els.set(e.id, e); }, LOCAL);
  }

  topZ() {
    let z = 0;
    for (const e of this.els.values()) z = Math.max(z, e._z ?? 0);
    return z + 1;
  }

  boundText(e) {
    const t = (e.boundElements || []).find((b) => b.type === 'text');
    return t ? this.els.get(t.id) : null;
  }

  deleteSelected() {
    if (!this.selected || !this.canWrite) return;
    const e = this.els.get(this.selected);
    this.doc.transact(() => {
      if (e) {
        const t = this.boundText(e);
        if (t) this.els.delete(t.id);
        if (e.containerId) {
          const c = this.els.get(e.containerId);
          if (c) this.els.set(c.id, bump({ ...c, boundElements: (c.boundElements || []).filter((b) => b.id !== e.id) }));
        }
      }
      this.els.delete(this.selected);
    }, LOCAL);
    this.selected = null;
    this.render();
  }

  toFront() {
    const e = this.selected && this.els.get(this.selected);
    if (!e) return;
    const z = this.topZ();
    const list = [bump({ ...e, _z: z })];
    const t = this.boundText(e);
    if (t) list.push(bump({ ...t, _z: z + 1 }));
    this.put(...list);
  }

  // --- view ---

  toWorld(cx, cy) {
    const r = this.stage.getBoundingClientRect();
    return [(cx - r.left - this.view.x) / this.view.s, (cy - r.top - this.view.y) / this.view.s];
  }

  fit() {
    const r = this.stage.getBoundingClientRect();
    const list = [...this.els.values()].filter((e) => !e.isDeleted);
    if (!list.length) {
      this.view = { x: r.width / 2 - 300, y: 80, s: 1 };
      this.updateTools();
      return;
    }
    let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
    for (const e of list) {
      const b = bounds(e);
      x0 = Math.min(x0, b.x); y0 = Math.min(y0, b.y); x1 = Math.max(x1, b.x + b.w); y1 = Math.max(y1, b.y + b.h);
    }
    const s = Math.min(2, Math.max(0.1, Math.min((r.width - 80) / Math.max(1, x1 - x0), (r.height - 80) / Math.max(1, y1 - y0))));
    this.view = { s, x: (r.width - (x1 - x0) * s) / 2 - x0 * s, y: (r.height - (y1 - y0) * s) / 2 - y0 * s };
    this.updateTools();
  }

  zoomBy(f, cx, cy) {
    const r = this.stage.getBoundingClientRect();
    cx ??= r.left + r.width / 2;
    cy ??= r.top + r.height / 2;
    const [wx, wy] = this.toWorld(cx, cy);
    const s = Math.min(8, Math.max(0.05, this.view.s * f));
    this.view = { s, x: cx - r.left - wx * s, y: cy - r.top - wy * s };
    this.updateTools();
    this.render();
  }

  // --- rendering ---

  render() {
    const v = this.view;
    this.world.setAttribute('transform', `translate(${v.x} ${v.y}) scale(${v.s})`);
    this.overlay.setAttribute('transform', `translate(${v.x} ${v.y}) scale(${v.s})`);
    const bg = (this.meta.get('rest') || {}).appState?.viewBackgroundColor || '#ffffff';
    this.stage.style.background = bg;
    const list = [...this.els.values()].filter((e) => !e.isDeleted).sort((a, b) => (a._z ?? 0) - (b._z ?? 0));
    const frag = document.createDocumentFragment();
    for (const e of list) {
      const node = this.draw(e);
      if (node) frag.append(node);
    }
    if (this.preview) frag.append(this.draw(this.preview));
    this.world.replaceChildren(frag);
    this.overlay.replaceChildren();
    const sel = this.selected && this.els.get(this.selected);
    if (sel) {
      const b = bounds(sel), pad = 6 / v.s;
      this.overlay.append(svgEl('rect', { x: b.x - pad, y: b.y - pad, width: b.w + 2 * pad, height: b.h + 2 * pad, class: 'bd-selbox', 'stroke-width': 1.5 / v.s }));
      if (['rectangle', 'ellipse', 'diamond', 'image'].includes(sel.type)) {
        const hs = 10 / v.s;
        this.overlay.append(svgEl('rect', { x: b.x + b.w + pad - hs / 2, y: b.y + b.h + pad - hs / 2, width: hs, height: hs, class: 'bd-handle', 'stroke-width': 1.5 / v.s }));
      }
    } else if (this.selected) {
      this.selected = null;
    }
    this.renderPointers();
  }

  draw(e) {
    const common = {
      stroke: e.strokeColor || '#1e1e1e', 'stroke-width': e.strokeWidth || 1, fill: !e.backgroundColor || e.backgroundColor === 'transparent' ? 'none' : e.backgroundColor,
      opacity: (e.opacity ?? 100) / 100, 'stroke-linecap': 'round', 'stroke-linejoin': 'round',
      'stroke-dasharray': e.strokeStyle === 'dashed' ? '12 8' : e.strokeStyle === 'dotted' ? '2 6' : null,
    };
    let node;
    const b = bounds(e);
    switch (e.type) {
      case 'rectangle': {
        const r = e.roundness ? Math.min(16, b.w / 4, b.h / 4) : 0;
        node = svgEl('rect', { x: b.x, y: b.y, width: b.w, height: b.h, rx: r, ...common });
        break;
      }
      case 'ellipse':
        node = svgEl('ellipse', { cx: b.x + b.w / 2, cy: b.y + b.h / 2, rx: b.w / 2, ry: b.h / 2, ...common });
        break;
      case 'diamond':
        node = svgEl('polygon', { points: `${b.x + b.w / 2},${b.y} ${b.x + b.w},${b.y + b.h / 2} ${b.x + b.w / 2},${b.y + b.h} ${b.x},${b.y + b.h / 2}`, ...common });
        break;
      case 'line':
      case 'arrow': {
        const pts = (e.points || []).map(([px, py]) => `${e.x + px},${e.y + py}`).join(' ');
        const marker = (STROKES.includes(e.strokeColor) ? e.strokeColor : '#888').slice(1);
        node = svgEl('polyline', { points: pts, ...common, fill: 'none',
          'marker-end': e.type === 'arrow' && e.endArrowhead !== null ? `url(#ah${marker})` : null,
          'marker-start': e.startArrowhead ? `url(#ah${marker})` : null });
        break;
      }
      case 'freedraw': {
        const p = e.points || [];
        let d = '';
        if (p.length) {
          d = `M${e.x + p[0][0]} ${e.y + p[0][1]}`;
          for (let i = 1; i < p.length - 1; i++) {
            const mx = (p[i][0] + p[i + 1][0]) / 2, my = (p[i][1] + p[i + 1][1]) / 2;
            d += ` Q${e.x + p[i][0]} ${e.y + p[i][1]} ${e.x + mx} ${e.y + my}`;
          }
          if (p.length > 1) d += ` L${e.x + p[p.length - 1][0]} ${e.y + p[p.length - 1][1]}`;
          else d += ' l0.01 0';
        }
        node = svgEl('path', { d, ...common, fill: 'none', 'stroke-width': (e.strokeWidth || 1) * 1.6 });
        break;
      }
      case 'text': {
        node = this.drawText(e);
        break;
      }
      case 'image': {
        const files = (this.meta.get('rest') || {}).files || {};
        const f = files[e.fileId];
        if (f && typeof f.dataURL === 'string' && f.dataURL.startsWith('data:image/')) {
          node = svgEl('image', { x: b.x, y: b.y, width: b.w, height: b.h, href: f.dataURL, preserveAspectRatio: 'none', opacity: common.opacity });
        } else {
          node = this.placeholder(e, 'picture missing');
        }
        break;
      }
      default:
        node = this.placeholder(e, e.type);
    }
    if (node && e.angle) {
      node.setAttribute('transform', `rotate(${(e.angle * 180) / Math.PI} ${b.x + b.w / 2} ${b.y + b.h / 2})`);
    }
    if (node) node.dataset.id = e.id;
    return node;
  }

  drawText(e) {
    if (this.editing === e.id) return null;
    const family = fontFor(e);
    const size = e.fontSize || 20;
    let x = e.x, y = e.y, width = e.width || 0, align = e.textAlign || 'left', lines;
    const c = e.containerId && this.els.get(e.containerId);
    if (c) {
      const b = bounds(c), pad = 10;
      width = Math.max(10, b.w - 2 * pad);
      lines = wrapLines(e.text || '', width, size, family);
      const h = lines.length * size * 1.25;
      x = b.x + pad;
      y = e.verticalAlign === 'top' ? b.y + pad : b.y + (b.h - h) / 2;
      align = e.textAlign || 'center';
    } else {
      lines = String(e.text || '').split('\n');
    }
    const ax = align === 'center' ? x + width / 2 : align === 'right' ? x + width : x;
    const t = svgEl('text', {
      x: ax, y: y + size * 0.95, fill: e.strokeColor || '#1e1e1e', 'font-size': size, 'font-family': family,
      'text-anchor': align === 'center' ? 'middle' : align === 'right' ? 'end' : 'start', opacity: (e.opacity ?? 100) / 100,
    });
    lines.forEach((line, i) => {
      const span = svgEl('tspan', { x: ax, dy: i === 0 ? 0 : size * 1.25 });
      span.textContent = line || ' ';
      t.append(span);
    });
    return t;
  }

  placeholder(e, label) {
    const b = bounds(e);
    const g = svgEl('g');
    g.append(svgEl('rect', { x: b.x, y: b.y, width: Math.max(b.w, 40), height: Math.max(b.h, 24), fill: 'none', stroke: '#888', 'stroke-dasharray': '6 4' }));
    const t = svgEl('text', { x: b.x + 6, y: b.y + 16, fill: '#888', 'font-size': 12, 'font-family': 'system-ui, sans-serif' });
    t.textContent = label + ' (kept, not editable here)';
    g.append(t);
    return g;
  }

  renderPointers() {
    const r = this.stage.getBoundingClientRect();
    const out = [];
    for (const p of this.peers) {
      if (!p.pointer) continue;
      const x = p.pointer.x * this.view.s + this.view.x, y = p.pointer.y * this.view.s + this.view.y;
      if (x < 0 || y < 0 || x > r.width || y > r.height) continue;
      const c = (p.user && p.user.color) || '#888';
      out.push(el('div', { class: 'bd-ptr', style: `left:${x}px;top:${y}px;--c:${c}` }, el('span', {}, (p.user && p.user.name) || '')));
    }
    this.peersEl.replaceChildren(...out);
  }

  setPeers(list) {
    this.peers = list;
    this.renderPointers();
  }

  // --- input ---

  hitAt(x, y) {
    const tol = 6 / this.view.s;
    const list = [...this.els.values()].filter((e) => !e.isDeleted).sort((a, b) => (b._z ?? 0) - (a._z ?? 0));
    for (const e of list) {
      if (e.type === 'text' && e.containerId && this.els.get(e.containerId)) continue; // part of its container
      if (hits(e, x, y, tol)) return e;
    }
    return null;
  }

  bind() {
    const st = this.stage;
    const pointers = new Map();
    let pinch = null;
    st.addEventListener('pointerdown', (ev) => {
      if (ev.target === this.textarea) return;
      ev.preventDefault(); // no focus change by the browser (it would end text editing)
      st.focus({ preventScroll: true });
      st.setPointerCapture(ev.pointerId);
      pointers.set(ev.pointerId, [ev.clientX, ev.clientY]);
      if (pointers.size === 2) {
        this.drag = null;
        this.preview = null;
        const [a, b] = [...pointers.values()];
        pinch = { d: Math.hypot(a[0] - b[0], a[1] - b[1]), cx: (a[0] + b[0]) / 2, cy: (a[1] + b[1]) / 2 };
        return;
      }
      this.commitText();
      this.down(ev);
    });
    st.addEventListener('pointermove', (ev) => {
      if (pointers.has(ev.pointerId)) pointers.set(ev.pointerId, [ev.clientX, ev.clientY]);
      if (pinch && pointers.size === 2) {
        const [a, b] = [...pointers.values()];
        const d = Math.hypot(a[0] - b[0], a[1] - b[1]);
        const cx = (a[0] + b[0]) / 2, cy = (a[1] + b[1]) / 2;
        this.view.x += cx - pinch.cx;
        this.view.y += cy - pinch.cy;
        this.zoomBy(d / pinch.d, cx, cy);
        pinch = { d, cx, cy };
        return;
      }
      this.move(ev);
      this.sendPointer(ev);
    });
    const up = (ev) => {
      pointers.delete(ev.pointerId);
      if (pointers.size < 2) pinch = null;
      this.up(ev);
    };
    st.addEventListener('pointerup', up);
    st.addEventListener('pointercancel', up);
    st.addEventListener('pointerleave', () => this.collab.awareness.setLocalStateField('pointer', null));
    st.addEventListener('wheel', (ev) => {
      ev.preventDefault();
      if (ev.ctrlKey || ev.metaKey) {
        this.zoomBy(Math.exp(-ev.deltaY / 300), ev.clientX, ev.clientY);
      } else {
        this.view.x -= ev.deltaX;
        this.view.y -= ev.deltaY;
        this.render();
      }
    }, { passive: false });
    st.addEventListener('dblclick', (ev) => {
      if (!this.canWrite) return;
      const [x, y] = this.toWorld(ev.clientX, ev.clientY);
      const e = this.hitAt(x, y);
      if (e && e.type === 'text') this.editText(e);
      else if (e && ['rectangle', 'ellipse', 'diamond'].includes(e.type)) this.editText(this.boundText(e) || this.newBoundText(e));
      else if (!e) this.editText(this.newText(x, y));
    });
    st.addEventListener('keydown', (ev) => {
      if (ev.target === this.textarea) return;
      const mod = ev.ctrlKey || ev.metaKey;
      if (mod && ev.key.toLowerCase() === 'z') {
        ev.preventDefault();
        if (ev.shiftKey) this.undo.redo(); else this.undo.undo();
      } else if (mod && ev.key.toLowerCase() === 'y') {
        ev.preventDefault();
        this.undo.redo();
      } else if ((ev.key === 'Delete' || ev.key === 'Backspace') && this.selected) {
        ev.preventDefault();
        this.deleteSelected();
      } else if (ev.key === 'Escape') {
        this.selected = null;
        this.render();
      } else if (!mod && !ev.altKey && this.canWrite) {
        const t = TOOLS.find((x) => x[2] === ev.key.toLowerCase());
        if (t) this.setTool(t[0]);
      }
    });
    this.textarea.addEventListener('blur', () => this.commitText());
    this.textarea.addEventListener('keydown', (ev) => {
      if (ev.key === 'Escape' || (ev.key === 'Enter' && (ev.ctrlKey || ev.metaKey))) {
        ev.preventDefault();
        this.commitText();
      }
    });
    this.textarea.addEventListener('input', () => this.sizeTextarea());
    document.addEventListener('paste', (ev) => this.paste(ev));
    window.addEventListener('resize', () => this.render());
  }

  sendPointer(ev) {
    const now = performance.now();
    if (now - (this.lastPtr || 0) < 50) return;
    this.lastPtr = now;
    const [x, y] = this.toWorld(ev.clientX, ev.clientY);
    this.collab.awareness.setLocalStateField('pointer', { x: Math.round(x), y: Math.round(y) });
  }

  down(ev) {
    const [x, y] = this.toWorld(ev.clientX, ev.clientY);
    const t = ev.button === 1 || ev.button === 2 ? 'hand' : this.tool;
    if (t === 'hand' || !this.canWrite) {
      this.drag = { kind: 'pan', sx: ev.clientX, sy: ev.clientY, vx: this.view.x, vy: this.view.y };
      return;
    }
    if (t === 'select') {
      const sel = this.selected && this.els.get(this.selected);
      if (sel && ['rectangle', 'ellipse', 'diamond', 'image'].includes(sel.type)) {
        const b = bounds(sel), pad = 6 / this.view.s, hs = 12 / this.view.s;
        if (Math.abs(x - (b.x + b.w + pad)) < hs && Math.abs(y - (b.y + b.h + pad)) < hs) {
          this.drag = { kind: 'resize', id: sel.id, x0: b.x, y0: b.y, ratio: b.h / Math.max(1, b.w) };
          return;
        }
      }
      const e = this.hitAt(x, y);
      this.selected = e ? e.id : null;
      if (e) {
        this.style = { stroke: e.strokeColor || this.style.stroke, fill: e.backgroundColor || 'transparent', width: e.strokeWidth || this.style.width };
        this.updateTools();
        this.drag = { kind: 'move', id: e.id, sx: x, sy: y, ox: e.x, oy: e.y, moved: false };
      } else {
        this.drag = { kind: 'pan', sx: ev.clientX, sy: ev.clientY, vx: this.view.x, vy: this.view.y };
      }
      this.render();
      return;
    }
    if (t === 'eraser') {
      this.drag = { kind: 'erase' };
      this.erase(x, y);
      return;
    }
    if (t === 'text') {
      const e = this.hitAt(x, y);
      this.editText(e && e.type === 'text' ? e : this.newText(x, y));
      return;
    }
    if (t === 'sticky') {
      const note = { ...baseElement('rectangle', x - 100, y - 80, { stroke: '#e8b100', width: 1 }), width: 200, height: 160, backgroundColor: STICKY, roundness: { type: 3 }, _z: this.topZ() };
      const text = this.newBoundText(note, true);
      this.put(note, text);
      this.selected = note.id;
      this.setTool('select');
      this.editText(this.els.get(text.id));
      return;
    }
    const type = t === 'pen' ? 'freedraw' : t;
    const e = { ...baseElement(type, x, y, this.style), _z: this.topZ() };
    if (type === 'rectangle' || type === 'ellipse') e.backgroundColor = this.style.fill;
    if (type === 'freedraw') Object.assign(e, { points: [[0, 0]], pressures: [], simulatePressure: true, lastCommittedPoint: null });
    if (type === 'line' || type === 'arrow') {
      Object.assign(e, { points: [[0, 0], [0, 0]], lastCommittedPoint: null, startBinding: null, endBinding: null, startArrowhead: null, endArrowhead: type === 'arrow' ? 'arrow' : null });
      if (type === 'arrow') e.roundness = { type: 2 };
    }
    if (type === 'rectangle') e.roundness = { type: 3 };
    this.preview = e;
    this.drag = { kind: 'create', sx: x, sy: y };
  }

  move(ev) {
    const d = this.drag;
    if (!d) return;
    if (d.kind === 'pan') {
      this.view.x = d.vx + ev.clientX - d.sx;
      this.view.y = d.vy + ev.clientY - d.sy;
      this.render();
      return;
    }
    const [x, y] = this.toWorld(ev.clientX, ev.clientY);
    if (d.kind === 'erase') {
      this.erase(x, y);
      return;
    }
    if (d.kind === 'move') {
      const e = this.els.get(d.id);
      if (!e) return;
      const nx = d.ox + x - d.sx, ny = d.oy + y - d.sy;
      if (!d.moved && Math.hypot(x - d.sx, y - d.sy) * this.view.s < 3) return;
      d.moved = true;
      this.schedule(() => {
        const cur = this.els.get(d.id);
        if (!cur) return;
        const dx = nx - cur.x, dy = ny - cur.y;
        const list = [bump({ ...cur, x: nx, y: ny })];
        const t = this.boundText(cur);
        if (t) list.push(bump({ ...t, x: t.x + dx, y: t.y + dy }));
        this.put(...list);
      });
      return;
    }
    if (d.kind === 'resize') {
      const e = this.els.get(d.id);
      if (!e) return;
      const w = Math.max(10, x - d.x0);
      let h = Math.max(10, y - d.y0);
      if (e.type === 'image' || ev.shiftKey) h = w * d.ratio;
      this.schedule(() => {
        const cur = this.els.get(d.id);
        if (cur) this.put(bump({ ...cur, x: d.x0, y: d.y0, width: w, height: h }));
      });
      return;
    }
    if (d.kind === 'create' && this.preview) {
      const p = this.preview;
      if (p.type === 'freedraw') {
        const last = p.points[p.points.length - 1];
        const px = x - p.x, py = y - p.y;
        if (Math.hypot(px - last[0], py - last[1]) * this.view.s >= 2) p.points.push([px, py]);
      } else if (p.type === 'line' || p.type === 'arrow') {
        let px = x - p.x, py = y - p.y;
        if (ev.shiftKey) { // 45° steps
          const a = Math.round(Math.atan2(py, px) / (Math.PI / 4)) * (Math.PI / 4), l = Math.hypot(px, py);
          px = Math.cos(a) * l; py = Math.sin(a) * l;
        }
        p.points = [[0, 0], [px, py]];
      } else {
        let w = x - d.sx, h = y - d.sy;
        if (ev.shiftKey) { const m = Math.max(Math.abs(w), Math.abs(h)); w = Math.sign(w || 1) * m; h = Math.sign(h || 1) * m; }
        p.x = Math.min(d.sx, d.sx + w);
        p.y = Math.min(d.sy, d.sy + h);
        p.width = Math.abs(w);
        p.height = Math.abs(h);
      }
      this.schedule(() => this.render());
    }
  }

  up() {
    const d = this.drag;
    this.drag = null;
    if (!d || d.kind !== 'create' || !this.preview) return;
    const p = this.preview;
    this.preview = null;
    if (p.points) {
      const b = bounds(p);
      p.width = b.w;
      p.height = b.h;
      if (p.type !== 'freedraw' && b.w < 3 && b.h < 3) { this.render(); return; }
      if (p.type === 'freedraw') p.lastCommittedPoint = p.points[p.points.length - 1];
    } else if (p.width < 3 && p.height < 3) {
      // A click: a shape of the default size.
      p.width = 120;
      p.height = 80;
    }
    this.put(p);
    if (p.type !== 'freedraw') {
      this.selected = p.id;
      this.setTool('select');
    }
    this.render();
  }

  schedule(fn) {
    this.pending = fn;
    if (this.raf) return;
    this.raf = requestAnimationFrame(() => {
      this.raf = 0;
      const f = this.pending;
      this.pending = null;
      if (f) f();
    });
  }

  erase(x, y) {
    const e = this.hitAt(x, y);
    if (!e) return;
    this.selected = e.id;
    this.deleteSelected();
  }

  // --- text ---

  newText(x, y) {
    const e = {
      ...baseElement('text', x, y - 12, this.style), _z: this.topZ(), text: '', originalText: '', fontSize: 20, fontFamily: 5,
      textAlign: 'left', verticalAlign: 'top', containerId: null, lineHeight: 1.25, autoResize: true,
    };
    return e;
  }

  newBoundText(container, keep) {
    const t = {
      ...baseElement('text', container.x + 10, container.y + 10, { stroke: '#1e1e1e', width: 1 }), _z: (container._z ?? 0) + 0.5,
      text: '', originalText: '', fontSize: 20, fontFamily: 5, textAlign: 'center', verticalAlign: 'middle',
      containerId: container.id, lineHeight: 1.25, autoResize: true,
    };
    container.boundElements = [...(container.boundElements || []).filter((b) => b.type !== 'text'), { type: 'text', id: t.id }];
    if (!keep) this.put(bump(container));
    return t;
  }

  editText(e) {
    if (!e || !this.canWrite) return;
    this.commitText();
    this.editing = e.id;
    this.editingEl = e;
    const ta = this.textarea;
    ta.value = e.text || '';
    ta.hidden = false;
    ta.style.fontFamily = fontFor(e);
    ta.style.color = e.strokeColor || '#1e1e1e';
    this.placeTextarea();
    this.render();
    setTimeout(() => { if (this.editing === e.id) { ta.focus(); ta.select(); } });
  }

  placeTextarea() {
    const e = this.editingEl, ta = this.textarea, v = this.view;
    const size = (e.fontSize || 20) * v.s;
    const c = e.containerId && this.els.get(e.containerId);
    const b = c ? bounds(c) : { x: e.x, y: e.y, w: Math.max(e.width || 0, 160), h: 0 };
    ta.style.left = b.x * v.s + v.x + 'px';
    ta.style.top = b.y * v.s + v.y + 'px';
    ta.style.width = Math.max(120, b.w * v.s) + 'px';
    ta.style.fontSize = size + 'px';
    ta.style.textAlign = c ? 'center' : 'left';
    if (c) ta.style.height = Math.max(size * 1.4, b.h * v.s) + 'px';
    else this.sizeTextarea();
  }

  sizeTextarea() {
    const ta = this.textarea;
    if (this.editingEl && this.editingEl.containerId) return;
    ta.style.height = 'auto';
    ta.style.height = ta.scrollHeight + 'px';
  }

  commitText() {
    if (!this.editing) return;
    const id = this.editing;
    const base = this.els.get(id) || this.editingEl;
    this.editing = null;
    this.editingEl = null;
    const text = this.textarea.value.replace(/\s+$/, '');
    this.textarea.hidden = true;
    if (!base) return;
    if (!text) {
      if (this.els.has(id)) {
        this.selected = id;
        this.deleteSelected();
      } else if (base.containerId) {
        const c = this.els.get(base.containerId);
        if (c) this.put(bump({ ...c, boundElements: (c.boundElements || []).filter((b) => b.id !== id) }));
      }
      this.render();
      return;
    }
    const size = textSize(text, base.fontSize || 20, fontFor(base));
    const e = bump({ ...base, text, originalText: text, width: size.w, height: size.h });
    if (base.containerId) {
      const c = this.els.get(base.containerId);
      if (c) {
        const b = bounds(c);
        e.x = b.x + 10;
        e.y = b.y + (b.h - size.h) / 2;
        e.width = Math.max(10, b.w - 20);
      }
    }
    this.put(e);
    this.render();
  }

  // --- pictures ---

  paste(ev) {
    if (!this.canWrite || ev.target === this.textarea) return;
    const item = [...(ev.clipboardData?.items || [])].find((i) => i.type.startsWith('image/'));
    if (!item) return;
    const file = item.getAsFile();
    if (!file) return;
    ev.preventDefault();
    if (file.size > MAX_IMAGE) {
      alert('The picture is too large for a whiteboard (at most 3 MB).');
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      const img = new Image();
      img.onload = () => {
        const r = this.stage.getBoundingClientRect();
        const [cx, cy] = this.toWorld(r.left + r.width / 2, r.top + r.height / 2);
        const scale = Math.min(1, 480 / img.width);
        const fileId = newID();
        const e = { ...baseElement('image', cx - (img.width * scale) / 2, cy - (img.height * scale) / 2, this.style),
          width: img.width * scale, height: img.height * scale, fileId, status: 'saved', scale: [1, 1], _z: this.topZ() };
        this.doc.transact(() => {
          const rest = { ...(this.meta.get('rest') || {}) };
          rest.files = { ...(rest.files || {}), [fileId]: { mimeType: file.type, id: fileId, dataURL: reader.result, created: Date.now() } };
          this.meta.set('rest', rest);
          this.els.set(e.id, e);
        }, LOCAL);
        this.selected = e.id;
        this.render();
      };
      img.src = reader.result;
    };
    reader.readAsDataURL(file);
  }
}

export function mountBoards() {
  const root = document.getElementById('ed-app');
  if (!root) return null;
  const d = root.dataset;
  const user = { name: d.user, color: colorFor(d.user) };
  const statusEl = document.getElementById('ed-status');
  const banner = document.getElementById('ed-banner');
  let board = null;
  const collab = new Collab({
    api: d.api,
    file: +d.file,
    csrf: d.csrf,
    user,
    seed: (content) => seedBoard(content),
    serialize: (doc) => serializeBoard(doc),
    onStatus: (s, detail) => {
      statusEl.textContent = statusText(s, detail);
      statusEl.dataset.state = s;
    },
    onPeers: (list) => {
      renderPeers(document.getElementById('ed-peers'), list);
      if (board) board.setPeers(list);
    },
    onReset: (kind) => {
      banner.hidden = false;
      if (kind === 'deleted') {
        banner.textContent = 'This file was deleted.';
        if (board) board.canWrite = false;
        return;
      }
      banner.textContent = 'The file was changed elsewhere. Loading the new version…';
      setTimeout(() => location.reload(), 1200);
    },
    onReady: (init) => {
      board = new Board(root, collab, init);
      root.classList.add('ready');
      if (!init.canWrite) root.classList.add('readonly');
    },
  });
  window.talanorBoard = collab;
  return collab;
}
