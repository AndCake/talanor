// Slides: a collaborative presentation editor for .pptx files. Text boxes
// and pictures are placed freely on the slide (drag to move, handles to
// resize and rotate); text inside a box is edited together like a
// document. Present full screen, with a presenter window, or print to PDF.
import { EditorState, TextSelection } from 'prosemirror-state';
import { EditorView } from 'prosemirror-view';
import { DOMSerializer } from 'prosemirror-model';
import { keymap } from 'prosemirror-keymap';
import { baseKeymap, toggleMark } from 'prosemirror-commands';
import { ySyncPlugin, yUndoPlugin, undoCommand, redoCommand, initProseMirrorDoc } from 'y-prosemirror';
import { Collab, colorFor, Y } from '../collab/client.js';
import { statusText, renderPeers } from '../collab/ui.js';
import { cropDialog, imageLayout, filePicker } from '../docs/editor.js';
import { schema } from './schema.js';
import {
  presentationToYDoc, yDocToPresentation, slideIds, slideMap, notesText, elementsMap, presMap, elements,
  textNode, addElement, addSlide, deleteSlide, moveSlide, duplicateSlide, slideToJSON,
} from './model.js';

export { presentationToYDoc, yDocToPresentation };

const LOCAL = 'local';
const serializer = DOMSerializer.fromSchema(schema);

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

const ICONS = {
  undo: '<path d="M9 14L4 9l5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-3"/>',
  redo: '<path d="M15 14l5-5-5-5"/><path d="M20 9H10a6 6 0 0 0 0 12h3"/>',
  slide: '<rect x="3" y="5" width="18" height="13" rx="1"/><path d="M12 9v5M9.5 11.5h5"/>',
  dup: '<rect x="8" y="8" width="12" height="12" rx="1"/><path d="M16 8V4H4v12h4"/>',
  trash: '<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/>',
  text: '<path d="M5 6V4h14v2M12 4v16M9 20h6"/>',
  image: '<rect x="3" y="5" width="18" height="14" rx="2"/><circle cx="8.5" cy="10" r="1.5"/><path d="M21 16l-5-5-8 8"/>',
  bg: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 15l5-5 4 4 3-3 6 6"/>',
  front: '<rect x="8" y="8" width="12" height="12" rx="1"/><path d="M4 16V4h12"/>',
  back: '<rect x="4" y="4" width="12" height="12" rx="1"/><path d="M20 8v12H8"/>',
  bold: '<path d="M7 5h6a3.5 3.5 0 0 1 0 7H7zM7 12h7a3.5 3.5 0 0 1 0 7H7z"/>',
  italic: '<path d="M11 5h6M7 19h6M14 5l-4 14"/>',
  underline: '<path d="M7 4v7a5 5 0 0 0 10 0V4M5 20h14"/>',
  strike: '<path d="M4 12h16M16 7a4 3 0 0 0-8 0c0 4 8 3 8 7a4 3 0 0 1-8 0"/>',
  left: '<path d="M4 6h16M4 10h10M4 14h16M4 18h10"/>',
  center: '<path d="M4 6h16M7 10h10M4 14h16M7 18h10"/>',
  right: '<path d="M4 6h16M10 10h10M4 14h16M10 18h10"/>',
  justify: '<path d="M4 6h16M4 10h16M4 14h16M4 18h16"/>',
  ul: '<path d="M9 6h11M9 12h11M9 18h11"/><circle cx="4.5" cy="6" r="1"/><circle cx="4.5" cy="12" r="1"/><circle cx="4.5" cy="18" r="1"/>',
  ol: '<path d="M10 6h10M10 12h10M10 18h10M4 5l1.5-1v5M3.5 14.5a1.5 1.5 0 0 1 3 .5c0 1-3 2.5-3 4h3"/>',
  indent: '<path d="M10 6h10M10 12h10M10 18h10M4 9l3 3-3 3"/>',
  outdent: '<path d="M10 6h10M10 12h10M10 18h10M7 9l-3 3 3 3"/>',
  vtop: '<path d="M4 4h16M12 20V8M8 12l4-4 4 4"/>',
  vmid: '<path d="M4 12h16M12 3v5M12 21v-5M9 6l3 2 3-2M9 18l3-2 3 2"/>',
  vbot: '<path d="M4 20h16M12 4v12M8 12l4 4 4-4"/>',
  crop: '<path d="M6 2v14a2 2 0 0 0 2 2h14M2 6h14a2 2 0 0 1 2 2v14"/>',
  alt: '<path d="M4 7V5h16v2M9 19h6M12 5v14"/>',
  play: '<path d="M7 4l13 8-13 8z"/>',
  presenter: '<rect x="2" y="4" width="13" height="10" rx="1"/><path d="M18 8h4v10h-9v-2M8 14v4M5 18h6"/>',
  print: '<path d="M7 9V3h10v6M7 17H4v-7h16v7h-3M7 14h10v7H7z"/>',
};
const icon = (n) => '<svg viewBox="0 0 24 24" aria-hidden="true">' + ICONS[n] + '</svg>';

// --- static rendering (canvas, thumbnails, presenting, printing) ---

export function boxStyle(m) {
  const rot = m.get('rot') || 0;
  return {
    left: (m.get('x') || 0) + 'px', top: (m.get('y') || 0) + 'px',
    width: Math.max(1, m.get('w') || 0) + 'px', height: Math.max(1, m.get('h') || 0) + 'px',
    transform: rot ? 'rotate(' + rot + 'deg)' : '',
  };
}

/** Renders one element into div (static). */
export function renderElement(div, m, ctx) {
  Object.assign(div.style, boxStyle(m));
  div.className = 'sl-el sl-' + (m.get('type') || 'text');
  if (m.get('type') === 'image') {
    let clip = div.firstChild;
    if (!clip || !clip.classList || !clip.classList.contains('sl-clip')) {
      div.textContent = '';
      clip = el('span', { class: 'sl-clip' }, el('img', { draggable: 'false', alt: '' }));
      div.append(clip);
    }
    const img = clip.firstChild;
    const url = ctx.imageURL(m.get('src'));
    if (img.getAttribute('src') !== url) img.setAttribute('src', url);
    img.alt = m.get('alt') || '';
    const lay = imageLayout({ width: m.get('w'), height: m.get('h'), crop: m.get('crop') }, null);
    Object.assign(img.style, { width: lay.iw + 'px', height: lay.ih + 'px', left: lay.left + 'px', top: lay.top + 'px' });
    return;
  }
  div.style.background = m.get('fill') || '';
  div.style.border = m.get('line') ? Math.max(0.5, m.get('lineWidth') || 1) + 'px solid ' + m.get('line') : '';
  div.style.justifyContent = { middle: 'center', bottom: 'flex-end' }[m.get('valign')] || 'flex-start';
  if (div.dataset.editing) return;
  let t = div.querySelector(':scope > .sl-text');
  if (!t) {
    div.textContent = '';
    t = el('div', { class: 'sl-text' });
    div.append(t);
  }
  t.textContent = '';
  t.append(serializer.serializeFragment(textNode(m.get('text')).content, { document }));
}

function renderBackground(container, doc, id, ctx) {
  const bg = slideMap(doc, id).get('bg') || {};
  container.style.backgroundColor = bg.color || '#ffffff';
  container.style.backgroundImage = bg.image ? 'url("' + ctx.imageURL(bg.image) + '")' : '';
  container.style.backgroundSize = '100% 100%';
}

/** A complete static slide, W×H, for thumbnails, presenting and printing. */
export function renderSlide(doc, id, ctx) {
  const p = presMap(doc);
  const s = el('div', { class: 'sl-slide' });
  s.style.width = p.get('width') + 'px';
  s.style.height = p.get('height') + 'px';
  s.style.fontFamily = "'" + String(p.get('font') || 'Calibri').replace(/['";]/g, '') + "', system-ui, sans-serif";
  renderBackground(s, doc, id, ctx);
  for (const { id: eid, map } of elements(doc, id)) {
    const d = el('div', { 'data-id': eid });
    renderElement(d, map, ctx);
    s.append(d);
  }
  return s;
}

function scaledSlide(doc, id, ctx, width) {
  const p = presMap(doc);
  const scale = width / p.get('width');
  const box = el('div', { class: 'sl-scaled' });
  box.style.width = width + 'px';
  box.style.height = p.get('height') * scale + 'px';
  const s = renderSlide(doc, id, ctx);
  s.style.transform = 'scale(' + scale + ')';
  box.append(s);
  return box;
}

// --- text editing commands ---

function setMark(type, attrs) {
  return (state, dispatch) => {
    const { from, to, empty } = state.selection;
    if (dispatch) {
      let tr = empty ? state.tr.removeStoredMark(type) : state.tr.removeMark(from, to, type);
      if (attrs) tr = empty ? tr.addStoredMark(type.create(attrs)) : tr.addMark(from, to, type.create(attrs));
      dispatch(tr);
    }
    return true;
  };
}

function markActive(state, type) {
  const { from, $from, to, empty } = state.selection;
  if (empty) return !!type.isInSet(state.storedMarks || $from.marks());
  return state.doc.rangeHasMark(from, to, type);
}

function markAttr(state, type, attr) {
  const { $from, from, to, empty } = state.selection;
  if (empty) {
    const m = type.isInSet(state.storedMarks || $from.marks());
    return m ? m.attrs[attr] : null;
  }
  let v = null;
  state.doc.nodesBetween(from, to, (n) => {
    const m = type.isInSet(n.marks);
    if (m && v == null) v = m.attrs[attr];
  });
  return v;
}

function paraAttrs(fn) {
  return (state, dispatch) => {
    const { from, to } = state.selection;
    const tr = state.tr;
    state.doc.nodesBetween(from, to, (n, pos) => {
      if (n.type === schema.nodes.paragraph) tr.setNodeMarkup(pos, null, Object.assign({}, n.attrs, fn(n.attrs)));
    });
    if (dispatch) dispatch(tr);
    return true;
  };
}

function paraActive(state, key, val) {
  const n = state.selection.$from.parent;
  return n.type === schema.nodes.paragraph && n.attrs[key] === val;
}

const topZ = (doc, slide) => Math.max(0, ...elements(doc, slide).map((e) => e.map.get('z') || 0)) + 1;

// --- the app ---

export class App {
  constructor(root, collab, init, ctx) {
    this.root = root;
    this.collab = collab;
    this.doc = collab.doc;
    this.init = init;
    this.canWrite = init.canWrite;
    this.ctx = ctx; // {imageURL(src), upload(file), fromFiles(cb)}
    this.current = null;
    this.sel = null;
    this.editing = null;
    this.scale = 1;
    this.scoped = new Set();
    this.undo = new Y.UndoManager([this.doc.getArray('order'), presMap(this.doc)], { trackedOrigins: new Set([LOCAL]) });
    this.stage = root.querySelector('#sl-stage');
    this.canvas = root.querySelector('#sl-canvas');
    this.sorter = root.querySelector('#sl-sorter');
    this.tools = root.querySelector('#sl-toolbar');
    this.notes = root.querySelector('#sl-notes');
    this.selBox = el('div', { class: 'sl-selbox', hidden: true });
    this.peerLayer = el('div', { class: 'sl-peers' });

    this.buildToolbar();
    this.bindCanvas();
    this.bindNotes();
    this.bindKeys();
    this.doc.getArray('order').observe(() => this.orderChanged());
    this.doc.on('afterTransaction', () => this.scheduleThumbs());
    collab.awareness.on('change', () => {
      this.drawPeers();
      this.scheduleThumbs();
    });
    if (typeof ResizeObserver !== 'undefined') new ResizeObserver(() => this.fit()).observe(this.stage);
    else addEventListener('resize', () => this.fit());
    this.show(slideIds(this.doc)[0]);
    if (init.notice) this.showNotice();
  }

  t(fn) {
    if (!this.canWrite) return;
    this.doc.transact(fn, LOCAL);
  }

  pres() {
    const p = presMap(this.doc);
    return { w: p.get('width') || 1280, h: p.get('height') || 720 };
  }

  // --- slides ---

  orderChanged() {
    const ids = slideIds(this.doc);
    if (!ids.includes(this.current)) this.show(ids[Math.min(this.currentIndex || 0, ids.length - 1)] || null);
    else this.renderSorter();
  }

  scope(id) {
    if (!id || this.scoped.has(id)) return;
    this.scoped.add(id);
    this.undo.addToScope([slideMap(this.doc, id), elementsMap(this.doc, id), notesText(this.doc, id)]);
  }

  show(id) {
    if (!id) {
      if (!this.canWrite) return;
      this.t(() => (id = addSlide(this.doc, { elements: [] })));
    }
    this.stopEdit();
    if (this.observed) for (const [m, f, deep] of this.observed) (deep ? m.unobserveDeep(f) : m.unobserve(f));
    this.current = id;
    this.currentIndex = slideIds(this.doc).indexOf(id);
    this.sel = null;
    this.scope(id);
    const els = elementsMap(this.doc, id), sm = slideMap(this.doc, id), notes = notesText(this.doc, id);
    const onEls = () => this.scheduleCanvas();
    const onBg = () => renderBackground(this.canvas, this.doc, id, this.ctx);
    const onNotes = () => this.syncNotes();
    els.observeDeep(onEls);
    sm.observe(onBg);
    notes.observe(onNotes);
    this.observed = [[els, onEls, true], [sm, onBg, false], [notes, onNotes, false]];
    const { w, h } = this.pres();
    this.canvas.style.width = w + 'px';
    this.canvas.style.height = h + 'px';
    this.canvas.style.fontFamily = "'" + String(presMap(this.doc).get('font') || 'Calibri').replace(/['";]/g, '') + "', system-ui, sans-serif";
    this.canvas.textContent = '';
    onBg();
    this.renderCanvas();
    this.syncNotes(true);
    this.renderSorter();
    this.fit();
    this.updateToolbar();
    this.collab.awareness.setLocalStateField('sel', { slide: id, el: null });
  }

  addSlide(kind) {
    const { w, h } = this.pres();
    const text = (t, size, align, box) => ({
      type: 'text', ...box,
      text: { type: 'doc', content: [{ type: 'paragraph', attrs: { align, level: 0, list: box.list || null }, content: [{ type: 'text', text: t, marks: [{ type: 'font_size', attrs: { size } }] }] }] },
    });
    const r = Math.round;
    const layouts = {
      title: [text('Title', 54, 'center', { x: r(w * 0.1), y: r(h * 0.28), w: r(w * 0.8), h: r(h * 0.22), valign: 'bottom' }),
        text('Subtitle', 24, 'center', { x: r(w * 0.1), y: r(h * 0.54), w: r(w * 0.8), h: r(h * 0.12) })],
      content: [text('Title', 40, null, { x: r(w * 0.06), y: r(h * 0.06), w: r(w * 0.88), h: r(h * 0.16), valign: 'middle' }),
        text('Point', 24, null, { x: r(w * 0.06), y: r(h * 0.26), w: r(w * 0.88), h: r(h * 0.64), list: 'bullet' })],
      blank: [],
    };
    let id;
    const at = slideIds(this.doc).indexOf(this.current) + 1;
    this.t(() => (id = addSlide(this.doc, { elements: layouts[kind] || [] }, at)));
    this.show(id);
  }

  duplicate() {
    let id;
    this.t(() => (id = duplicateSlide(this.doc, this.current)));
    if (id) this.show(id);
  }

  removeSlide() {
    if (slideIds(this.doc).length <= 1) {
      if (confirm('Remove everything from this slide?')) this.t(() => elementsMap(this.doc, this.current).clear());
      return;
    }
    if (!confirm('Delete this slide?')) return;
    const i = slideIds(this.doc).indexOf(this.current);
    this.currentIndex = Math.max(0, i - 1);
    this.t(() => deleteSlide(this.doc, this.current));
  }

  // --- sorter ---

  scheduleThumbs() {
    clearTimeout(this.thumbTimer);
    this.thumbTimer = setTimeout(() => this.renderSorter(), 250);
  }

  renderSorter() {
    const ids = slideIds(this.doc);
    const peers = new Map();
    this.collab.awareness.getStates().forEach((st, cid) => {
      if (cid !== this.doc.clientID && st.sel && st.user) peers.set(st.sel.slide, st.user.color);
    });
    this.sorter.textContent = '';
    ids.forEach((id, i) => {
      const b = el('div', { class: 'sl-thumb' + (id === this.current ? ' on' : ''), draggable: this.canWrite ? 'true' : false, tabindex: '0', role: 'button', 'aria-label': 'Slide ' + (i + 1) });
      b.append(el('span', { class: 'sl-num' }, String(i + 1)), scaledSlide(this.doc, id, this.ctx, 168));
      if (peers.has(id)) {
        const dot = el('span', { class: 'sl-dot' });
        dot.style.background = peers.get(id);
        b.append(dot);
      }
      b.addEventListener('click', () => id !== this.current && this.show(id));
      b.addEventListener('keydown', (e) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault();
          this.show(id);
        }
      });
      b.addEventListener('dragstart', (e) => {
        e.dataTransfer.setData('text/x-slide', id);
        e.dataTransfer.effectAllowed = 'move';
      });
      b.addEventListener('dragover', (e) => {
        if ([...e.dataTransfer.types].includes('text/x-slide')) e.preventDefault();
      });
      b.addEventListener('drop', (e) => {
        const from = e.dataTransfer.getData('text/x-slide');
        if (!from) return;
        e.preventDefault();
        const r = b.getBoundingClientRect();
        let to = i + (e.clientY > r.top + r.height / 2 ? 1 : 0);
        if (slideIds(this.doc).indexOf(from) < to) to--;
        this.t(() => moveSlide(this.doc, from, to));
      });
      b.addEventListener('contextmenu', (e) => {
        if (!this.canWrite) return;
        e.preventDefault();
        if (id !== this.current) this.show(id);
        this.menu(e.clientX, e.clientY, [
          ['Duplicate slide', () => this.duplicate()],
          ['Move up', () => this.t(() => moveSlide(this.doc, id, i - 1)), i > 0],
          ['Move down', () => this.t(() => moveSlide(this.doc, id, i + 1)), i < ids.length - 1],
          ['Delete slide', () => this.removeSlide()],
        ]);
      });
      this.sorter.append(b);
    });
    if (this.canWrite) {
      const add = el('button', { type: 'button', class: 'sl-add', title: 'New slide' }, '+ New slide');
      add.addEventListener('click', () => this.slideMenu(add));
      this.sorter.append(add);
    }
    const on = this.sorter.querySelector('.sl-thumb.on');
    if (on && on.scrollIntoView) on.scrollIntoView({ block: 'nearest' });
  }

  slideMenu(anchor) {
    const r = anchor.getBoundingClientRect();
    this.menu(r.left, r.bottom + 4, [
      ['Title slide', () => this.addSlide('title')],
      ['Title and text', () => this.addSlide('content')],
      ['Blank', () => this.addSlide('blank')],
    ]);
  }

  // --- canvas ---

  fit() {
    const { w, h } = this.pres();
    const sw = this.stage.clientWidth - 32, sh = this.stage.clientHeight - 32;
    this.scale = sw > 0 && sh > 0 ? Math.max(0.05, Math.min(sw / w, sh / h)) : 1;
    this.canvas.style.transform = 'scale(' + this.scale + ')';
    this.stage.style.setProperty('--sl-w', w * this.scale + 'px');
    this.stage.style.setProperty('--sl-h', h * this.scale + 'px');
    this.canvas.style.setProperty('--inv', String(1 / this.scale));
    this.drawSelection();
  }

  scheduleCanvas() {
    if (this.canvasPending) return;
    this.canvasPending = true;
    requestAnimationFrame(() => {
      this.canvasPending = false;
      this.renderCanvas();
    });
  }

  renderCanvas() {
    if (!this.current) return;
    const list = elements(this.doc, this.current);
    const keep = new Map();
    for (const d of this.canvas.querySelectorAll(':scope > .sl-el')) keep.set(d.dataset.id, d);
    const ids = new Set(list.map((e) => e.id));
    for (const [id, d] of keep) if (!ids.has(id)) d.remove();
    for (const { id, map } of list) {
      const d = keep.get(id) || el('div', { 'data-id': id });
      renderElement(d, map, this.ctx);
      this.canvas.append(d); // keeps the z order
    }
    if (this.editing && !ids.has(this.editing.id)) this.stopEdit();
    if (this.sel && !ids.has(this.sel)) this.select(null);
    this.canvas.append(this.selBox, this.peerLayer);
    this.drawSelection();
    this.drawPeers();
  }

  elMap(id) {
    return id ? elementsMap(this.doc, this.current).get(id) : null;
  }

  select(id) {
    if (this.editing && this.editing.id !== id) this.stopEdit();
    this.sel = id;
    this.drawSelection();
    this.updateToolbar();
    this.collab.awareness.setLocalStateField('sel', { slide: this.current, el: id });
  }

  drawSelection() {
    const m = this.elMap(this.sel);
    if (!m) {
      this.selBox.hidden = true;
      return;
    }
    this.selBox.hidden = false;
    Object.assign(this.selBox.style, boxStyle(m));
    this.selBox.classList.toggle('editing', !!this.editing);
    if (!this.selBox.firstChild && this.canWrite) {
      for (const h of ['nw', 'n', 'ne', 'e', 'se', 's', 'sw', 'w', 'rot']) this.selBox.append(el('span', { class: 'sl-h sl-h-' + h, 'data-h': h }));
    }
  }

  drawPeers() {
    this.peerLayer.textContent = '';
    this.collab.awareness.getStates().forEach((st, cid) => {
      if (cid === this.doc.clientID || !st.sel || st.sel.slide !== this.current || !st.user) return;
      const m = this.elMap(st.sel.el);
      if (!m) return;
      const box = el('div', { class: 'sl-peer' }, el('span', {}, st.user.name));
      Object.assign(box.style, boxStyle(m));
      box.style.borderColor = st.user.color;
      box.firstChild.style.background = st.user.color;
      this.peerLayer.append(box);
    });
  }

  toCanvas(e) {
    const r = this.canvas.getBoundingClientRect();
    return { x: (e.clientX - r.left) / this.scale, y: (e.clientY - r.top) / this.scale };
  }

  bindCanvas() {
    this.stage.addEventListener('pointerdown', (e) => {
      if (e.button !== 0) return;
      const handle = e.target.closest('.sl-h');
      const elDiv = e.target.closest('.sl-el');
      if (this.editing && elDiv && elDiv.dataset.id === this.editing.id) return; // typing or selecting text
      if (handle && this.canWrite) return this.startTransform(e, handle.dataset.h);
      if (!elDiv) {
        this.stopEdit();
        this.select(null);
        return;
      }
      this.select(elDiv.dataset.id);
      if (this.canWrite) this.startTransform(e, 'move');
    });
    this.stage.addEventListener('dblclick', (e) => {
      const elDiv = e.target.closest('.sl-el');
      if (!elDiv || !this.canWrite) return;
      const m = this.elMap(elDiv.dataset.id);
      if (m && m.get('type') === 'text') this.startEdit(elDiv.dataset.id, e);
      else if (m && m.get('type') === 'image') this.cropSelected();
    });
    this.stage.addEventListener('dragover', (e) => {
      if (this.canWrite && [...e.dataTransfer.types].includes('Files')) e.preventDefault();
    });
    this.stage.addEventListener('drop', (e) => {
      const files = [...e.dataTransfer.files].filter((f) => /^image\//.test(f.type));
      if (!files.length || !this.canWrite) return;
      e.preventDefault();
      const at = this.toCanvas(e);
      files.forEach((f, i) => this.uploadPicture(f, { x: at.x + i * 20, y: at.y + i * 20 }));
    });
  }

  /** Moving, resizing (handles n/e/s/w and corners) and rotating. */
  startTransform(e, kind) {
    const m = this.elMap(this.sel);
    if (!m) return;
    e.preventDefault();
    const start = this.toCanvas(e);
    const o = { x: m.get('x') || 0, y: m.get('y') || 0, w: m.get('w') || 10, h: m.get('h') || 10, rot: m.get('rot') || 0 };
    const div = this.canvas.querySelector(`.sl-el[data-id="${this.sel}"]`);
    const ratio = o.w / o.h;
    let cur = { ...o }, moved = false;
    const keepRatio = (ev) => (m.get('type') === 'image') !== ev.shiftKey;
    const onMove = (ev) => {
      const p = this.toCanvas(ev);
      const dx = p.x - start.x, dy = p.y - start.y;
      if (!moved && Math.abs(dx) + Math.abs(dy) < 3 / this.scale) return;
      moved = true;
      cur = { ...o };
      if (kind === 'move') {
        cur.x = Math.round(o.x + dx);
        cur.y = Math.round(o.y + dy);
      } else if (kind === 'rot') {
        const cx = o.x + o.w / 2, cy = o.y + o.h / 2;
        let a = Math.atan2(p.y - cy, p.x - cx) * 180 / Math.PI + 90;
        if (ev.shiftKey) a = Math.round(a / 15) * 15;
        cur.rot = Math.round((((a % 360) + 360) % 360) * 10) / 10;
      } else {
        if (kind.includes('e')) cur.w = Math.max(8, o.w + dx);
        if (kind.includes('s')) cur.h = Math.max(8, o.h + dy);
        if (kind.includes('w')) {
          cur.w = Math.max(8, o.w - dx);
          cur.x = o.x + o.w - cur.w;
        }
        if (kind.includes('n')) {
          cur.h = Math.max(8, o.h - dy);
          cur.y = o.y + o.h - cur.h;
        }
        if (keepRatio(ev) && kind.length === 2) {
          if (cur.w / cur.h > ratio) cur.w = cur.h * ratio;
          else cur.h = cur.w / ratio;
          if (kind.includes('w')) cur.x = o.x + o.w - cur.w;
          if (kind.includes('n')) cur.y = o.y + o.h - cur.h;
        }
        for (const k of ['x', 'y', 'w', 'h']) cur[k] = Math.round(cur[k]);
      }
      const style = { left: cur.x + 'px', top: cur.y + 'px', width: cur.w + 'px', height: cur.h + 'px', transform: cur.rot ? 'rotate(' + cur.rot + 'deg)' : '' };
      if (div) Object.assign(div.style, style);
      Object.assign(this.selBox.style, style);
      if (div && m.get('type') === 'image') {
        const lay = imageLayout({ width: cur.w, height: cur.h, crop: m.get('crop') }, null);
        Object.assign(div.querySelector('img').style, { width: lay.iw + 'px', height: lay.ih + 'px', left: lay.left + 'px', top: lay.top + 'px' });
      }
    };
    const onUp = () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      if (!moved) return;
      this.t(() => {
        for (const k of ['x', 'y', 'w', 'h', 'rot']) if (cur[k] !== o[k]) m.set(k, cur[k]);
      });
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
  }

  // --- text editing inside a box ---

  startEdit(id, clickEvent, selectAll) {
    if (this.editing && this.editing.id === id) return this.editing.view;
    this.stopEdit();
    const m = this.elMap(id);
    if (!m || m.get('type') !== 'text' || !this.canWrite) return null;
    this.sel = id;
    const div = this.canvas.querySelector(`.sl-el[data-id="${id}"]`);
    div.dataset.editing = '1';
    div.textContent = '';
    const host = el('div', { class: 'sl-text' });
    div.append(host);
    const frag = m.get('text');
    const { doc, mapping } = initProseMirrorDoc(frag, schema);
    const self = this;
    const view = new EditorView(host, {
      state: EditorState.create({
        schema, doc,
        plugins: [
          ySyncPlugin(frag, { mapping }), yUndoPlugin(),
          keymap({
            'Mod-z': undoCommand, 'Mod-y': redoCommand, 'Shift-Mod-z': redoCommand,
            'Mod-b': toggleMark(schema.marks.strong), 'Mod-i': toggleMark(schema.marks.em), 'Mod-u': toggleMark(schema.marks.underline),
            Tab: paraAttrs((a) => ({ level: Math.min(8, (a.level || 0) + 1) })),
            'Shift-Tab': paraAttrs((a) => ({ level: Math.max(0, (a.level || 0) - 1) })),
            Escape: () => (self.stopEdit(), true),
          }),
          keymap(baseKeymap),
        ],
      }),
      dispatchTransaction(tr) {
        this.updateState(this.state.apply(tr));
        self.updateToolbar();
      },
    });
    this.editing = { id, view, div };
    if (selectAll) {
      // Select the text inside the paragraphs (not the whole document), so
      // typing over it keeps its formatting.
      const d = view.state.doc;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(d, 1, Math.max(1, d.content.size - 1))));
    }
    else if (clickEvent) {
      const pos = view.posAtCoords({ left: clickEvent.clientX, top: clickEvent.clientY });
      if (pos) view.dispatch(view.state.tr.setSelection(TextSelection.near(view.state.doc.resolve(pos.pos))));
    } else view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
    view.focus();
    this.drawSelection();
    this.updateToolbar();
    this.collab.awareness.setLocalStateField('sel', { slide: this.current, el: id });
    return view;
  }

  stopEdit() {
    if (!this.editing) return;
    const { view, div, id } = this.editing;
    this.editing = null;
    view.destroy();
    delete div.dataset.editing;
    const m = this.elMap(id);
    if (m) renderElement(div, m, this.ctx);
    this.drawSelection();
    this.updateToolbar();
  }

  /** Runs a text command on the box being edited, or on all text of the selected box. */
  textCommand(cmd) {
    let view = this.editing && this.editing.view;
    if (!view) {
      const m = this.elMap(this.sel);
      if (!m || m.get('type') !== 'text') return;
      view = this.startEdit(this.sel, null, true);
      if (!view) return;
    }
    cmd(view.state, view.dispatch, view);
    view.focus();
  }

  // --- elements ---

  addTextBox() {
    const { w, h } = this.pres();
    let id;
    this.t(() => {
      id = addElement(this.doc, this.current, {
        type: 'text', x: Math.round(w * 0.25), y: Math.round(h * 0.4), w: Math.round(w * 0.5), h: Math.round(h * 0.15),
        text: { type: 'doc', content: [{ type: 'paragraph', attrs: { align: null, level: 0, list: null }, content: [{ type: 'text', text: 'Text', marks: [{ type: 'font_size', attrs: { size: 24 } }] }] }] },
      }, topZ(this.doc, this.current));
    });
    this.renderCanvas();
    this.startEdit(id, null, true);
  }

  async uploadPicture(file, at) {
    try {
      this.placePicture(await this.ctx.upload(file), file.name, at);
    } catch (err) {
      alert(err.message);
    }
  }

  placePicture(info, name, at) {
    const { w, h } = this.pres();
    const s = Math.min(1, (w * 0.6) / info.width, (h * 0.6) / info.height);
    const pw = Math.round(info.width * s), ph = Math.round(info.height * s);
    let id;
    this.t(() => {
      id = addElement(this.doc, this.current, {
        type: 'image', src: info.src, alt: (name || '').replace(/\.[^.]+$/, ''),
        x: Math.round(at ? at.x - pw / 2 : (w - pw) / 2), y: Math.round(at ? at.y - ph / 2 : (h - ph) / 2), w: pw, h: ph,
      }, topZ(this.doc, this.current));
    });
    this.renderCanvas();
    this.select(id);
  }

  deleteSelected() {
    if (!this.sel) return;
    const id = this.sel;
    this.stopEdit();
    this.select(null);
    this.t(() => elementsMap(this.doc, this.current).delete(id));
  }

  duplicateSelected() {
    const json = slideToJSON(this.doc, this.current).elements.find((e) => e.id === this.sel);
    if (!json) return;
    delete json.id;
    json.x += 20;
    json.y += 20;
    let id;
    this.t(() => (id = addElement(this.doc, this.current, json, topZ(this.doc, this.current))));
    this.renderCanvas();
    this.select(id);
  }

  order(front) {
    const m = this.elMap(this.sel);
    if (!m) return;
    const zs = elements(this.doc, this.current).map((e) => e.map.get('z') || 0);
    this.t(() => m.set('z', front ? Math.max(...zs) + 1 : Math.min(...zs) - 1));
  }

  setProp(k, v) {
    const m = this.elMap(this.sel);
    if (!m) return;
    this.t(() => (v === null || v === '' ? m.delete(k) : m.set(k, v)));
    this.updateToolbar();
  }

  cropSelected() {
    const m = this.elMap(this.sel);
    if (!m || m.get('type') !== 'image' || !this.canWrite) return;
    const img = this.canvas.querySelector(`.sl-el[data-id="${this.sel}"] img`);
    const go = () => cropDialog(img.src, img.naturalWidth, img.naturalHeight, m.get('crop'), (crop) => {
      const lay = imageLayout({ width: m.get('w'), height: m.get('h'), crop: m.get('crop') }, null);
      const none = !crop.l && !crop.t && !crop.r && !crop.b;
      const w = Math.max(8, Math.round(lay.iw * (1 - crop.l - crop.r))), h = Math.max(8, Math.round(lay.ih * (1 - crop.t - crop.b)));
      // Keep the visible part where it is on the slide.
      const old = m.get('crop') || {};
      const x = Math.round((m.get('x') || 0) + (crop.l - (old.l || 0)) * lay.iw), y = Math.round((m.get('y') || 0) + (crop.t - (old.t || 0)) * lay.ih);
      this.t(() => {
        if (none) m.delete('crop');
        else m.set('crop', crop);
        m.set('w', w);
        m.set('h', h);
        m.set('x', x);
        m.set('y', y);
      });
    });
    if (img.complete && img.naturalWidth) go();
    else img.onload = go;
  }

  setBackground(bg) {
    this.t(() => slideMap(this.doc, this.current).set('bg', bg));
  }

  // --- notes ---

  bindNotes() {
    this.notes.addEventListener('input', () => {
      if (!this.canWrite) return;
      const t = notesText(this.doc, this.current);
      const old = t.toString(), now = this.notes.value;
      let a = 0;
      while (a < old.length && a < now.length && old[a] === now[a]) a++;
      let b = 0;
      while (b < old.length - a && b < now.length - a && old[old.length - 1 - b] === now[now.length - 1 - b]) b++;
      this.notesLocal = true;
      this.t(() => {
        if (old.length - a - b > 0) t.delete(a, old.length - a - b);
        if (now.length - a - b > 0) t.insert(a, now.slice(a, now.length - b));
      });
      this.notesLocal = false;
    });
  }

  syncNotes(force) {
    if (this.notesLocal && !force) return;
    const v = notesText(this.doc, this.current).toString();
    if (this.notes.value === v) return;
    const { selectionStart: s, selectionEnd: e } = this.notes;
    this.notes.value = v;
    if (document.activeElement === this.notes) this.notes.setSelectionRange(Math.min(s, v.length), Math.min(e, v.length));
  }

  // --- keyboard and clipboard ---

  bindKeys() {
    document.addEventListener('keydown', (e) => {
      const tag = (document.activeElement && document.activeElement.tagName) || '';
      if (this.editing || tag === 'TEXTAREA' || tag === 'INPUT' || tag === 'SELECT' || document.querySelector('.dc-modal-back, .sl-present')) return;
      const mod = e.ctrlKey || e.metaKey;
      const m = this.elMap(this.sel);
      if (mod && e.key.toLowerCase() === 'z' && this.canWrite) {
        e.preventDefault();
        return e.shiftKey ? this.undo.redo() : this.undo.undo();
      }
      if (mod && e.key.toLowerCase() === 'y' && this.canWrite) {
        e.preventDefault();
        return this.undo.redo();
      }
      if (!m) {
        const ids = slideIds(this.doc), i = ids.indexOf(this.current);
        if (e.key === 'PageDown' || e.key === 'ArrowDown') {
          e.preventDefault();
          if (i < ids.length - 1) this.show(ids[i + 1]);
        } else if (e.key === 'PageUp' || e.key === 'ArrowUp') {
          e.preventDefault();
          if (i > 0) this.show(ids[i - 1]);
        }
        return;
      }
      if (!this.canWrite) return;
      const step = e.shiftKey ? 10 : 1;
      const nudge = { ArrowLeft: ['x', -step], ArrowRight: ['x', step], ArrowUp: ['y', -step], ArrowDown: ['y', step] }[e.key];
      if (nudge) {
        e.preventDefault();
        this.t(() => m.set(nudge[0], (m.get(nudge[0]) || 0) + nudge[1]));
      } else if (e.key === 'Delete' || e.key === 'Backspace') {
        e.preventDefault();
        this.deleteSelected();
      } else if (e.key === 'Escape') {
        this.select(null);
      } else if (e.key === 'Enter' && m.get('type') === 'text') {
        e.preventDefault();
        this.startEdit(this.sel, null, true);
      } else if (mod && e.key.toLowerCase() === 'd') {
        e.preventDefault();
        this.duplicateSelected();
      }
    });
    const typing = () => this.editing || /TEXTAREA|INPUT/.test((document.activeElement || {}).tagName || '');
    document.addEventListener('copy', (e) => {
      if (typing() || !this.sel) return;
      const json = slideToJSON(this.doc, this.current).elements.find((x) => x.id === this.sel);
      if (!json) return;
      this.clipboard = json;
      e.clipboardData.setData('text/plain', json.type === 'text' ? textNode(this.elMap(this.sel).get('text')).textContent : json.alt || '');
      e.preventDefault();
    });
    document.addEventListener('paste', (e) => {
      if (typing() || !this.canWrite) return;
      const files = [...(e.clipboardData.files || [])].filter((f) => /^image\//.test(f.type));
      if (files.length) {
        e.preventDefault();
        files.forEach((f) => this.uploadPicture(f));
        return;
      }
      if (this.clipboard) {
        e.preventDefault();
        const json = JSON.parse(JSON.stringify(this.clipboard));
        json.x += 20;
        json.y += 20;
        this.clipboard = json;
        const copy = { ...json };
        delete copy.id;
        let id;
        this.t(() => (id = addElement(this.doc, this.current, copy, topZ(this.doc, this.current))));
        this.renderCanvas();
        this.select(id);
      }
    });
  }

  // --- toolbar ---

  menu(x, y, items) {
    document.querySelectorAll('.dc-menu').forEach((m) => m.remove());
    const menu = el('div', { class: 'dc-menu', role: 'menu' });
    for (const [label, fn, enabled = true] of items) {
      menu.append(el('button', { type: 'button', role: 'menuitem', disabled: !enabled, onclick: () => (menu.remove(), fn()) }, label));
    }
    menu.style.left = Math.min(x, innerWidth - 240) + 'px';
    menu.style.top = Math.min(y, innerHeight - 40 * items.length) + 'px';
    document.body.append(menu);
    const off = (e) => {
      if (!menu.contains(e.target)) {
        menu.remove();
        document.removeEventListener('pointerdown', off, true);
      }
    };
    setTimeout(() => document.addEventListener('pointerdown', off, true));
  }

  buildToolbar() {
    const t = this.tools;
    this.ui = {};
    const group = (name) => {
      const g = el('div', { class: 'sl-group', 'data-group': name });
      t.append(g);
      return g;
    };
    const btn = (g, name, title, fn, key) => {
      const b = el('button', { type: 'button', title, 'aria-label': title });
      b.innerHTML = icon(name);
      b.addEventListener('pointerdown', (e) => e.preventDefault());
      b.addEventListener('click', (e) => fn(e, b));
      g.append(b);
      if (key) this.ui[key] = b;
      return b;
    };
    const color = (g, title, letter, fn, key) => {
      const wrap = el('label', { class: 'dc-color', title });
      const sw = el('span', { class: 'dc-swatch' }, letter);
      const input = el('input', { type: 'color', value: '#c00000', 'aria-label': title });
      input.addEventListener('input', () => fn(input.value));
      const x = el('button', { type: 'button', class: 'dc-x', title: 'None', 'aria-label': 'No ' + title.toLowerCase() }, '×');
      x.addEventListener('pointerdown', (e) => e.preventDefault());
      x.addEventListener('click', () => fn(null));
      wrap.append(sw, input);
      g.append(wrap, x);
      this.ui[key] = sw;
    };
    const select = (g, title, options, fn, key) => {
      const s = el('select', { title, 'aria-label': title, class: 'dc-select' });
      for (const [v, l] of options) s.append(el('option', { value: v }, l));
      s.addEventListener('change', () => fn(s.value));
      g.append(s);
      this.ui[key] = s;
    };
    if (this.canWrite) {
      const g = group('edit');
      btn(g, 'undo', 'Undo (Ctrl+Z)', () => this.undo.undo());
      btn(g, 'redo', 'Redo (Ctrl+Y)', () => this.undo.redo());
      const s = group('slide');
      btn(s, 'slide', 'New slide', (e, b) => this.slideMenu(b));
      btn(s, 'dup', 'Duplicate slide', () => this.duplicate());
      btn(s, 'trash', 'Delete slide', () => this.removeSlide());
      btn(s, 'bg', 'Background', (e, b) => {
        const r = b.getBoundingClientRect();
        const input = el('input', { type: 'color' });
        input.addEventListener('input', () => this.setBackground({ color: input.value }));
        const file = el('input', { type: 'file', accept: 'image/*' });
        file.addEventListener('change', async () => {
          try {
            const info = await this.ctx.upload(file.files[0]);
            this.setBackground({ image: info.src });
          } catch (err) {
            alert(err.message);
          }
        });
        this.menu(r.left, r.bottom + 4, [
          ['Colour…', () => input.click()],
          ['Picture from this device…', () => file.click()],
          ['Picture from Files…', () => this.ctx.fromFiles((info) => this.setBackground({ image: info.src }))],
          ['No background', () => this.setBackground(null)],
        ]);
      });
      const ins = group('insert');
      btn(ins, 'text', 'Text box', () => this.addTextBox());
      btn(ins, 'image', 'Picture', (e, b) => {
        const r = b.getBoundingClientRect();
        const input = el('input', { type: 'file', accept: 'image/*', multiple: true });
        input.addEventListener('change', () => [...input.files].forEach((f, i) => this.uploadPicture(f, i ? { x: this.pres().w / 2 + i * 20, y: this.pres().h / 2 + i * 20 } : null)));
        this.menu(r.left, r.bottom + 4, [
          ['Upload from this device…', () => input.click()],
          ['Choose from Files…', () => this.ctx.fromFiles((info) => this.placePicture(info, info.name))],
        ]);
      });
      const te = group('text');
      select(te, 'Font', [['', 'Font'], ...['Calibri', 'Aptos', 'Arial', 'Georgia', 'Helvetica', 'Segoe UI', 'Times New Roman', 'Verdana', 'Courier New'].map((f) => [f, f])],
        (v) => this.textCommand(setMark(schema.marks.font, v ? { family: v } : null)), 'font');
      select(te, 'Font size', [['', 'Size'], ...[10, 12, 14, 16, 18, 20, 24, 28, 32, 36, 40, 44, 54, 60, 72, 96].map((n) => [String(n), String(n)])],
        (v) => this.textCommand(setMark(schema.marks.font_size, v ? { size: +v } : null)), 'size');
      btn(te, 'bold', 'Bold (Ctrl+B)', () => this.textCommand(toggleMark(schema.marks.strong)), 'b');
      btn(te, 'italic', 'Italic (Ctrl+I)', () => this.textCommand(toggleMark(schema.marks.em)), 'i');
      btn(te, 'underline', 'Underline (Ctrl+U)', () => this.textCommand(toggleMark(schema.marks.underline)), 'u');
      btn(te, 'strike', 'Strikethrough', () => this.textCommand(toggleMark(schema.marks.strike)), 's');
      color(te, 'Text colour', 'A', (v) => this.textCommand(setMark(schema.marks.color, v ? { color: v } : null)), 'color');
      for (const a of ['left', 'center', 'right', 'justify']) {
        btn(te, a, 'Align ' + a, () => this.textCommand(paraAttrs(() => ({ align: a === 'left' ? null : a }))), 'a-' + a);
      }
      btn(te, 'ul', 'Bullets', () => this.textCommand(paraAttrs((at) => ({ list: at.list === 'bullet' ? null : 'bullet' }))), 'ul');
      btn(te, 'ol', 'Numbering', () => this.textCommand(paraAttrs((at) => ({ list: at.list === 'number' ? null : 'number' }))), 'ol');
      btn(te, 'outdent', 'Decrease indent', () => this.textCommand(paraAttrs((a) => ({ level: Math.max(0, (a.level || 0) - 1) }))));
      btn(te, 'indent', 'Increase indent', () => this.textCommand(paraAttrs((a) => ({ level: Math.min(8, (a.level || 0) + 1) }))));
      const box = group('box');
      color(box, 'Fill', '', (v) => this.setProp('fill', v), 'fill');
      color(box, 'Border', '▢', (v) => this.setProp('line', v), 'line');
      btn(box, 'vtop', 'Text at the top', () => this.setProp('valign', null), 'vtop');
      btn(box, 'vmid', 'Text in the middle', () => this.setProp('valign', 'middle'), 'vmid');
      btn(box, 'vbot', 'Text at the bottom', () => this.setProp('valign', 'bottom'), 'vbot');
      const pic = group('picture');
      btn(pic, 'crop', 'Crop', () => this.cropSelected());
      btn(pic, 'alt', 'Description (alt text)', () => {
        const m = this.elMap(this.sel);
        const v = prompt('Describe the picture', (m && m.get('alt')) || '');
        if (v != null) this.setProp('alt', v.trim());
      });
      const arr = group('arrange');
      btn(arr, 'front', 'Bring to front', () => this.order(true));
      btn(arr, 'back', 'Send to back', () => this.order(false));
      btn(arr, 'dup', 'Duplicate (Ctrl+D)', () => this.duplicateSelected());
      btn(arr, 'trash', 'Delete (Del)', () => this.deleteSelected());
    }
    const present = group('present');
    btn(present, 'play', 'Present (F5)', () => this.present(false));
    btn(present, 'presenter', 'Presenter view (notes, next slide, timer)', () => this.present(true));
    btn(present, 'print', 'Print or save as PDF', () => this.print());
    document.addEventListener('keydown', (e) => {
      if (e.key === 'F5' && !document.querySelector('.sl-present')) {
        e.preventDefault();
        this.present(false);
      }
    });
  }

  updateToolbar() {
    const m = this.elMap(this.sel);
    const type = m && m.get('type');
    for (const g of this.tools.querySelectorAll('.sl-group')) {
      const name = g.dataset.group;
      g.hidden = ((name === 'text' || name === 'box') && type !== 'text') || (name === 'picture' && type !== 'image') || (name === 'arrange' && !m);
    }
    if (!this.ui.b) return;
    const view = this.editing && this.editing.view;
    const st = view && view.state;
    const on = (k, v) => this.ui[k] && this.ui[k].classList.toggle('on', !!v);
    on('b', st && markActive(st, schema.marks.strong));
    on('i', st && markActive(st, schema.marks.em));
    on('u', st && markActive(st, schema.marks.underline));
    on('s', st && markActive(st, schema.marks.strike));
    for (const a of ['center', 'right', 'justify']) on('a-' + a, st && paraActive(st, 'align', a));
    on('a-left', st && paraActive(st, 'align', null));
    on('ul', st && paraActive(st, 'list', 'bullet'));
    on('ol', st && paraActive(st, 'list', 'number'));
    on('vtop', m && !m.get('valign'));
    on('vmid', m && m.get('valign') === 'middle');
    on('vbot', m && m.get('valign') === 'bottom');
    this.ui.size.value = st ? String(markAttr(st, schema.marks.font_size, 'size') || '') : '';
    this.ui.font.value = st ? markAttr(st, schema.marks.font, 'family') || '' : '';
    this.ui.color.style.borderBottomColor = (st && markAttr(st, schema.marks.color, 'color')) || 'var(--fg)';
    this.ui.fill.style.background = (m && m.get('fill')) || 'transparent';
    this.ui.line.style.color = (m && m.get('line')) || '';
  }

  showNotice() {
    const box = this.root.querySelector('#sl-notice');
    box.hidden = false;
    box.append(el('span', {}, this.init.notice + ' '), el('button', {
      type: 'button', class: 'btn small', onclick: async () => {
        const name = this.init.name.replace(/\.pptx$/i, '') + ' (editable).pptx';
        const res = await this.collab.post('saveas', { name, content: JSON.stringify(yDocToPresentation(this.doc)) });
        if (res.ok && res.data.url) location.href = res.data.url;
        else alert(res.error || 'Could not create the file.');
      },
    }, 'Make an editable copy'));
  }

  // --- presenting ---

  present(withPresenter) {
    this.stopEdit();
    const ids = slideIds(this.doc);
    let i = Math.max(0, ids.indexOf(this.current));
    const overlay = el('div', { class: 'sl-present', tabindex: '0' });
    document.body.append(overlay);
    let presenter = null;
    const t0 = Date.now();
    const fitInto = (box, id, maxW, maxH) => {
      const { w, h } = this.pres();
      box.textContent = '';
      if (id) box.append(scaledSlide(this.doc, id, this.ctx, w * Math.min(maxW / w, maxH / h)));
    };
    const draw = () => {
      i = Math.max(0, Math.min(i, ids.length - 1));
      fitInto(overlay, ids[i], innerWidth, innerHeight);
      if (presenter && !presenter.closed) drawPresenter();
    };
    const go = (d) => {
      i += d;
      draw();
    };
    let timer = null;
    const end = () => {
      clearInterval(timer);
      removeEventListener('keydown', onKey, true);
      removeEventListener('resize', draw);
      if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
      overlay.remove();
      if (presenter && !presenter.closed) presenter.close();
      this.show(ids[i]);
    };
    const onKey = (e) => {
      const k = e.key;
      if (['ArrowRight', 'ArrowDown', 'PageDown', ' ', 'Enter', 'n'].includes(k)) go(1);
      else if (['ArrowLeft', 'ArrowUp', 'PageUp', 'Backspace', 'p'].includes(k)) go(-1);
      else if (k === 'Home') go(-i);
      else if (k === 'End') go(ids.length);
      else if (k === 'Escape') end();
      else if (k === 's') openPresenter();
      else return;
      e.preventDefault();
      e.stopPropagation();
    };
    const drawPresenter = () => {
      const d = presenter.document;
      const side = Math.min(360, presenter.innerWidth * 0.34);
      fitInto(d.querySelector('.sl-pv-main'), ids[i], presenter.innerWidth - side - 48, presenter.innerHeight - 40);
      const next = d.querySelector('.sl-pv-next');
      if (ids[i + 1]) fitInto(next, ids[i + 1], side - 8, 400);
      else next.textContent = 'End of the presentation';
      d.querySelector('.sl-pv-notes').textContent = notesText(this.doc, ids[i]).toString() || 'No notes.';
      d.querySelector('.sl-pv-n').textContent = 'Slide ' + (i + 1) + ' / ' + ids.length;
    };
    const openPresenter = () => {
      if (presenter && !presenter.closed) return presenter.focus();
      presenter = window.open('', 'talanor-presenter', 'width=1100,height=720');
      if (!presenter) return;
      const d = presenter.document;
      d.title = 'Presenter view';
      for (const link of document.querySelectorAll('link[rel=stylesheet]')) d.head.append(Object.assign(d.createElement('link'), { rel: 'stylesheet', href: link.href }));
      d.body.className = 'sl-pv-body';
      d.body.innerHTML = '<div class="sl-pv"><div class="sl-pv-main"></div><div class="sl-pv-side"><div class="sl-pv-bar"><b class="sl-pv-time">0:00</b><span class="sl-pv-n"></span></div>' +
        '<div class="sl-pv-label">Next</div><div class="sl-pv-next"></div><div class="sl-pv-label">Notes</div><div class="sl-pv-notes"></div>' +
        '<div class="sl-pv-btns"><button type="button" data-d="-1">Previous</button><button type="button" data-d="1">Next</button></div></div></div>';
      presenter.addEventListener('keydown', onKey, true);
      d.querySelectorAll('[data-d]').forEach((b) => b.addEventListener('click', () => go(+b.dataset.d)));
      presenter.addEventListener('resize', drawPresenter);
      drawPresenter();
    };
    timer = setInterval(() => {
      if (!presenter || presenter.closed) return;
      const s = Math.floor((Date.now() - t0) / 1000);
      const e = presenter.document.querySelector('.sl-pv-time');
      if (e) e.textContent = Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
    }, 1000);
    overlay.addEventListener('click', (e) => go(e.clientX < innerWidth / 4 ? -1 : 1));
    addEventListener('keydown', onKey, true);
    addEventListener('resize', draw);
    if (overlay.requestFullscreen) overlay.requestFullscreen().catch(() => {});
    document.addEventListener('fullscreenchange', function f() {
      if (!document.fullscreenElement && overlay.isConnected) {
        document.removeEventListener('fullscreenchange', f);
        end();
      }
    });
    overlay.focus();
    draw();
    if (withPresenter) openPresenter();
  }

  print() {
    this.stopEdit();
    const { w, h } = this.pres();
    const box = el('div', { class: 'sl-print' });
    for (const id of slideIds(this.doc)) box.append(el('div', { class: 'sl-print-page' }, renderSlide(this.doc, id, this.ctx)));
    const st = el('style', {}, `@page{size:${w}px ${h}px;margin:0}`);
    document.head.append(st);
    document.body.append(box);
    document.body.classList.add('sl-printing');
    const done = () => {
      box.remove();
      st.remove();
      document.body.classList.remove('sl-printing');
      removeEventListener('afterprint', done);
    };
    addEventListener('afterprint', done);
    setTimeout(() => window.print(), 300); // let pictures load first
  }
}

// --- page ---

export function mountSlides() {
  const root = document.getElementById('ed-app');
  if (!root) return null;
  const d = root.dataset;
  const user = { name: d.user, color: colorFor(d.user) };
  const statusEl = document.getElementById('ed-status');
  const banner = document.getElementById('ed-banner');
  let app = null;
  const ctx = {
    imageURL: (src) => (src && src.startsWith('media:') ? d.api + 'media?file=' + d.file + '&id=' + encodeURIComponent(src.slice(6)) : src || ''),
    upload: async (file) => {
      const res = await fetch(d.api + 'media?file=' + d.file, {
        method: 'POST', credentials: 'same-origin', body: file,
        headers: { 'Content-Type': file.type || 'application/octet-stream', requesttoken: d.csrf },
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || 'The upload failed.');
      return data;
    },
  };
  const collab = new Collab({
    api: d.api, file: +d.file, csrf: d.csrf, user,
    seed: (content) => presentationToYDoc(content),
    serialize: (doc) => JSON.stringify(yDocToPresentation(doc)),
    onStatus: (s, detail) => {
      statusEl.textContent = statusText(s, detail);
      statusEl.dataset.state = s;
    },
    onPeers: (list) => renderPeers(document.getElementById('ed-peers'), list),
    onReset: (kind) => {
      banner.hidden = false;
      if (kind === 'deleted') {
        banner.textContent = 'This file was deleted.';
        if (app) app.canWrite = false;
        return;
      }
      banner.textContent = 'The file was changed elsewhere. Loading the new version…';
      setTimeout(() => location.reload(), 1200);
    },
    onReady: (init) => {
      ctx.fromFiles = (insert) => filePicker(d.api, d.file, async (path) => {
        const res = await collab.post('media?file=' + d.file, { path });
        if (!res.ok) return alert(res.error || 'The picture could not be added.');
        insert(Object.assign(res.data, { name: path.split('/').pop() }));
      });
      app = new App(root, collab, init, ctx);
      root.classList.add('ready');
      if (!init.canWrite) root.classList.add('readonly');
    },
  });
  window.talanorSlides = collab;
  return collab;
}
