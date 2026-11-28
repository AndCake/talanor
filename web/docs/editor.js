// The collaborative rich text editor: Word documents (.docx) and Markdown
// files (.md). Used by Documents (and Slides for Markdown presentations).
import { EditorState, TextSelection, NodeSelection } from 'prosemirror-state';
import { EditorView } from 'prosemirror-view';
import { Node as PMNode } from 'prosemirror-model';
import { keymap } from 'prosemirror-keymap';
import { baseKeymap, toggleMark, setBlockType, wrapIn, lift, chainCommands, exitCode } from 'prosemirror-commands';
import { wrapInList, splitListItem, liftListItem, sinkListItem } from 'prosemirror-schema-list';
import { inputRules, wrappingInputRule, textblockTypeInputRule, smartQuotes, emDash, ellipsis, InputRule } from 'prosemirror-inputrules';
import { dropCursor } from 'prosemirror-dropcursor';
import { gapCursor } from 'prosemirror-gapcursor';
import {
  tableEditing, columnResizing, goToNextCell, addRowAfter, addRowBefore, addColumnAfter, addColumnBefore,
  deleteRow, deleteColumn, deleteTable, mergeCells, splitCell, toggleHeaderRow, isInTable,
} from 'prosemirror-tables';
import { ySyncPlugin, yCursorPlugin, yUndoPlugin, undoCommand as undo, redoCommand as redo, prosemirrorToYDoc, yDocToProsemirror, initProseMirrorDoc } from 'y-prosemirror';
import { Collab, colorFor } from '../collab/client.js';
import { statusText, renderPeers } from '../collab/ui.js';
import { schema } from './schema.js';
import { parseMarkdown, serializeMarkdown } from './markdown.js';

export { schema, parseMarkdown, serializeMarkdown };

const FRAGMENT = 'prosemirror';

// Note: y-prosemirror's plain `undo`/`redo` ignore the dispatch argument and
// always act; the toolbar probes every command with dispatch = null after
// each change, so only the *Command variants (imported as undo/redo) are safe.

// --- conversion between files and the shared document ---

export function markdownToYDoc(text) {
  return prosemirrorToYDoc(parseMarkdown(text), FRAGMENT);
}

export function yDocToMarkdown(ydoc) {
  return serializeMarkdown(yDocToProsemirror(schema, ydoc));
}

const DEFAULT_PAGE = { width: 11906, height: 16838, margins: [1418, 1418, 1134, 1418], font: 'Calibri', fontSize: 11 };

/** Seeds from the server's JSON for .docx files ({doc, page}). */
export function docxToYDoc(content) {
  const data = content ? JSON.parse(content) : {};
  let node;
  try {
    node = PMNode.fromJSON(schema, data.doc);
    node.check();
  } catch (e) {
    console.warn('document did not match the schema, repairing', e);
    node = repair(data.doc);
  }
  const ydoc = prosemirrorToYDoc(node, FRAGMENT);
  const page = ydoc.getMap('page');
  for (const [k, v] of Object.entries(Object.assign({}, DEFAULT_PAGE, data.page || {}))) page.set(k, v);
  return ydoc;
}

// Keeps what fits the schema when a document is not quite valid.
function repair(json) {
  const blocks = [];
  for (const b of (json && json.content) || []) {
    try {
      const n = PMNode.fromJSON(schema, b);
      n.check();
      blocks.push(n);
    } catch {
      const text = JSON.stringify(b).match(/"text":"((?:[^"\\]|\\.)*)"/g) || [];
      const t = text.map((x) => JSON.parse('{' + x + '}').text).join('');
      blocks.push(schema.nodes.paragraph.create(null, t ? schema.text(t) : null));
    }
  }
  return schema.nodes.doc.create(null, blocks.length ? blocks : [schema.nodes.paragraph.create()]);
}

export function yDocToDocx(ydoc, doc) {
  return JSON.stringify({ doc: (doc || yDocToProsemirror(schema, ydoc)).toJSON(), page: ydoc.getMap('page').toJSON() });
}

// --- editing commands ---

const nodes = schema.nodes;
const marks = schema.marks;

function markActive(state, type) {
  const { from, $from, to, empty } = state.selection;
  if (empty) return !!type.isInSet(state.storedMarks || $from.marks());
  return state.doc.rangeHasMark(from, to, type);
}

function markAttr(state, type, attr) {
  const { $from, from, to, empty } = state.selection;
  let found = null;
  if (empty) {
    const m = type.isInSet(state.storedMarks || $from.marks());
    return m ? m.attrs[attr] : null;
  }
  state.doc.nodesBetween(from, to, (node) => {
    const m = type.isInSet(node.marks);
    if (m && found == null) found = m.attrs[attr];
  });
  return found;
}

function setMark(type, attrs) {
  return (state, dispatch) => {
    const { from, to, empty } = state.selection;
    if (dispatch) {
      if (empty) {
        const tr = state.tr.removeStoredMark(type);
        dispatch(attrs ? tr.addStoredMark(type.create(attrs)) : tr);
      } else {
        const tr = state.tr.removeMark(from, to, type);
        dispatch(attrs ? tr.addMark(from, to, type.create(attrs)) : tr);
      }
    }
    return true;
  };
}

function blockActive(state, type, attrs) {
  const { $from, to } = state.selection;
  const node = $from.parent;
  if (to > $from.end()) return false;
  if (node.type !== type) return false;
  if (!attrs) return true;
  return Object.keys(attrs).every((k) => node.attrs[k] === attrs[k]);
}

function inside(state, type) {
  const { $from } = state.selection;
  for (let d = $from.depth; d > 0; d--) if ($from.node(d).type === type) return true;
  return false;
}

function toggleList(type) {
  return (state, dispatch) => {
    if (inside(state, type)) return liftListItem(nodes.list_item)(state, dispatch);
    return wrapInList(type)(state, dispatch);
  };
}

function toggleQuote(state, dispatch) {
  if (inside(state, nodes.blockquote)) return lift(state, dispatch);
  return wrapIn(nodes.blockquote)(state, dispatch);
}

function toggleBlock(type, attrs) {
  return (state, dispatch) => {
    if (blockActive(state, type, attrs)) return setBlockType(nodes.paragraph)(state, dispatch);
    return setBlockType(type, attrs)(state, dispatch);
  };
}

function insertBlock(type) {
  return (state, dispatch) => {
    if (dispatch) dispatch(state.tr.replaceSelectionWith(type.create()).scrollIntoView());
    return true;
  };
}

function setAlign(align) {
  return (state, dispatch) => {
    const { from, to } = state.selection;
    let ok = false;
    const tr = state.tr;
    state.doc.nodesBetween(from, to, (node, pos) => {
      if (node.type === nodes.paragraph || node.type === nodes.heading) {
        ok = true;
        tr.setNodeMarkup(pos, null, Object.assign({}, node.attrs, { align: node.attrs.align === align ? null : align }));
      }
    });
    if (ok && dispatch) dispatch(tr);
    return ok;
  };
}

function alignActive(state, align) {
  const node = state.selection.$from.parent;
  return (node.type === nodes.paragraph || node.type === nodes.heading) && node.attrs.align === align;
}

function editLink(state, dispatch) {
  const type = marks.link;
  if (markActive(state, type)) {
    if (dispatch) {
      const { from, to, empty, $from } = state.selection;
      let start = from, end = to;
      if (empty) {
        const parent = $from.parent, off = $from.parentOffset, pos = $from.start();
        parent.forEach((child, offset) => {
          if (type.isInSet(child.marks) && offset <= off && off <= offset + child.nodeSize) {
            start = pos + offset;
            end = pos + offset + child.nodeSize;
          }
        });
      }
      dispatch(state.tr.removeMark(start, end, type));
    }
    return true;
  }
  if (state.selection.empty) return false;
  if (dispatch) {
    const href = prompt('Link address', 'https://');
    if (!href || href === 'https://') return true;
    dispatch(state.tr.addMark(state.selection.from, state.selection.to, type.create({ href: href.trim() })));
  }
  return true;
}

function insertTable(rows, cols) {
  return (state, dispatch) => {
    if (dispatch) {
      const cell = () => nodes.table_cell.createAndFill();
      const head = () => nodes.table_header.createAndFill();
      const table = nodes.table.create(null, Array.from({ length: rows }, (_, r) =>
        nodes.table_row.create(null, Array.from({ length: cols }, () => (r === 0 ? head() : cell())))));
      dispatch(state.tr.replaceSelectionWith(table).scrollIntoView());
    }
    return true;
  };
}

const hardBreak = chainCommands(exitCode, (state, dispatch) => {
  if (dispatch) dispatch(state.tr.replaceSelectionWith(nodes.hard_break.create()).scrollIntoView());
  return true;
});

function buildKeymap(rich) {
  const keys = {
    'Mod-z': undo, 'Mod-y': redo, 'Shift-Mod-z': redo,
    'Mod-b': toggleMark(marks.strong), 'Mod-i': toggleMark(marks.em), 'Mod-`': toggleMark(marks.code),
    'Mod-k': editLink, 'Shift-Enter': hardBreak, 'Mod-Enter': hardBreak,
    Enter: splitListItem(nodes.list_item),
    'Mod-[': liftListItem(nodes.list_item), 'Mod-]': sinkListItem(nodes.list_item),
    Tab: chainCommands(goToNextCell(1), sinkListItem(nodes.list_item)),
    'Shift-Tab': chainCommands(goToNextCell(-1), liftListItem(nodes.list_item)),
    'Shift-Ctrl-0': setBlockType(nodes.paragraph), 'Shift-Ctrl-\\': setBlockType(nodes.code_block),
  };
  if (rich) {
    keys['Mod-u'] = toggleMark(marks.underline);
    keys['Mod-e'] = setAlign('center');
    keys['Mod-l'] = setAlign('left');
    keys['Mod-r'] = setAlign('right');
    keys['Mod-j'] = setAlign('justify');
  }
  for (let i = 1; i <= 6; i++) keys['Shift-Ctrl-' + i] = setBlockType(nodes.heading, { level: i });
  return keys;
}

function buildInputRules() {
  const rules = smartQuotes.concat(ellipsis, emDash);
  rules.push(wrappingInputRule(/^\s*>\s$/, nodes.blockquote));
  rules.push(wrappingInputRule(/^(\d+)\.\s$/, nodes.ordered_list, (m) => ({ order: +m[1] }),
    (m, node) => node.childCount + node.attrs.order === +m[1]));
  rules.push(wrappingInputRule(/^\s*([-+*])\s$/, nodes.bullet_list));
  rules.push(textblockTypeInputRule(/^```$/, nodes.code_block));
  rules.push(textblockTypeInputRule(/^(#{1,6})\s$/, nodes.heading, (m) => ({ level: m[1].length })));
  rules.push(new InputRule(/^(?:---|\*\*\*|___)$/, (state, match, start, end) =>
    state.tr.replaceWith(start - 1, end, nodes.horizontal_rule.create())));
  const markRule = (re, type) => new InputRule(re, (state, m, start, end) => {
    const text = m[1];
    const tr = state.tr.insertText(text, start, end);
    tr.addMark(start, start + text.length, type.create());
    tr.removeStoredMark(type);
    return tr;
  });
  rules.push(markRule(/\*\*([^*]+)\*\*$/, marks.strong));
  rules.push(markRule(/(?:^|[^*])\*([^*]+)\*$/, marks.em));
  rules.push(markRule(/`([^`]+)`$/, marks.code));
  return inputRules({ rules });
}

// --- small DOM helpers ---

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
  bold: '<path d="M7 5h6a3.5 3.5 0 0 1 0 7H7zM7 12h7a3.5 3.5 0 0 1 0 7H7z"/>',
  italic: '<path d="M11 5h6M7 19h6M14 5l-4 14"/>',
  underline: '<path d="M7 4v7a5 5 0 0 0 10 0V4M5 20h14"/>',
  strike: '<path d="M4 12h16M16 7a4 3 0 0 0-8 0c0 4 8 3 8 7a4 3 0 0 1-8 0"/>',
  code: '<path d="M9 8l-4 4 4 4M15 8l4 4-4 4"/>',
  link: '<path d="M10 14a4 4 0 0 0 5.66 0l3-3a4 4 0 0 0-5.66-5.66l-1 1"/><path d="M14 10a4 4 0 0 0-5.66 0l-3 3a4 4 0 0 0 5.66 5.66l1-1"/>',
  ul: '<path d="M9 6h11M9 12h11M9 18h11"/><circle cx="4.5" cy="6" r="1"/><circle cx="4.5" cy="12" r="1"/><circle cx="4.5" cy="18" r="1"/>',
  ol: '<path d="M10 6h10M10 12h10M10 18h10M4 5l1.5-1v5M3.5 14.5a1.5 1.5 0 0 1 3 .5c0 1-3 2.5-3 4h3"/>',
  quote: '<path d="M7 7h4v4c0 3-1.5 5-4 6M14 7h4v4c0 3-1.5 5-4 6"/>',
  codeblock: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M10 10l-2 2 2 2M14 10l2 2-2 2"/>',
  hr: '<path d="M4 12h16"/>',
  left: '<path d="M4 6h16M4 10h10M4 14h16M4 18h10"/>',
  center: '<path d="M4 6h16M7 10h10M4 14h16M7 18h10"/>',
  right: '<path d="M4 6h16M10 10h10M4 14h16M10 18h10"/>',
  justify: '<path d="M4 6h16M4 10h16M4 14h16M4 18h16"/>',
  image: '<rect x="3" y="5" width="18" height="14" rx="2"/><circle cx="8.5" cy="10" r="1.5"/><path d="M21 16l-5-5-8 8"/>',
  table: '<rect x="3" y="5" width="18" height="14" rx="1"/><path d="M3 10h18M3 15h18M9 5v14M15 5v14"/>',
  pagebreak: '<path d="M6 3v5h12V3M6 21v-5h12v5M3 12h3M9 12h2M13 12h2M18 12h3"/>',
  print: '<path d="M7 9V3h10v6M7 17H4v-7h16v7h-3M7 14h10v7H7z"/>',
  crop: '<path d="M6 2v14a2 2 0 0 0 2 2h14M2 6h14a2 2 0 0 1 2 2v14"/>',
  alt: '<path d="M4 7V5h16v2M9 19h6M12 5v14"/>',
  reset: '<path d="M4 4v6h6M20 20v-6h-6M5 15a7 7 0 0 0 13 2M19 9A7 7 0 0 0 6 7"/>',
};

const icon = (name) => '<svg viewBox="0 0 24 24" aria-hidden="true">' + ICONS[name] + '</svg>';

// --- pictures ---

/** Box and image styles for a picture with size and crop. */
export function imageLayout(attrs, natural) {
  const crop = attrs.crop || { l: 0, t: 0, r: 0, b: 0 };
  let w = attrs.width, h = attrs.height;
  if (!w || !h) {
    w = natural ? natural.w : 200;
    h = natural ? natural.h : 150;
  }
  const fw = 1 - (crop.l || 0) - (crop.r || 0), fh = 1 - (crop.t || 0) - (crop.b || 0);
  const iw = w / (fw > 0.01 ? fw : 1), ih = h / (fh > 0.01 ? fh : 1);
  return { w, h, iw, ih, left: -(crop.l || 0) * iw, top: -(crop.t || 0) * ih };
}

class ImageView {
  constructor(node, view, getPos, ctx) {
    this.node = node;
    this.view = view;
    this.getPos = getPos;
    this.ctx = ctx;
    this.dom = el('span', { class: 'dc-img', contenteditable: 'false' });
    this.img = el('img', { draggable: 'false' });
    this.dom.append(el('span', { class: 'dc-img-clip' }, this.img));
    if (ctx.canWrite) {
      this.handle = el('span', { class: 'dc-img-handle', title: 'Drag to resize' });
      this.handle.addEventListener('mousedown', (e) => this.startResize(e));
      this.bar = el('span', { class: 'dc-img-bar' });
      const act = (name, title, fn) => {
        const b = el('button', { type: 'button', title, 'aria-label': title });
        b.innerHTML = icon(name);
        b.addEventListener('mousedown', (e) => e.preventDefault());
        b.addEventListener('click', (e) => {
          e.stopPropagation();
          fn();
        });
        this.bar.append(b);
      };
      if (ctx.format === 'docx') act('crop', 'Crop', () => this.crop());
      act('alt', 'Description (alt text)', () => this.alt());
      if (ctx.format === 'docx') act('reset', 'Original size', () => this.resetSize());
      this.dom.append(this.handle, this.bar);
    }
    this.render();
  }

  render() {
    const a = this.node.attrs;
    const url = this.ctx.imageURL(a.src);
    if (this.img.getAttribute('src') !== url) this.img.setAttribute('src', url);
    this.img.alt = a.alt || '';
    const lay = imageLayout(a, this.img.naturalWidth ? { w: this.img.naturalWidth, h: this.img.naturalHeight } : null);
    if (!a.width) this.img.onload = () => this.render();
    Object.assign(this.dom.style, { width: lay.w + 'px', height: lay.h + 'px' });
    Object.assign(this.img.style, { width: lay.iw + 'px', height: lay.ih + 'px', left: lay.left + 'px', top: lay.top + 'px' });
  }

  update(node) {
    if (node.type !== this.node.type) return false;
    this.node = node;
    this.render();
    return true;
  }

  selectNode() {
    this.dom.classList.add('sel');
  }

  deselectNode() {
    this.dom.classList.remove('sel');
  }

  stopEvent(e) {
    return !!(this.bar && this.bar.contains(e.target)) || e.target === this.handle;
  }

  ignoreMutation() {
    return true;
  }

  setAttrs(patch) {
    const pos = this.getPos();
    if (pos == null) return;
    const tr = this.view.state.tr.setNodeMarkup(pos, null, Object.assign({}, this.node.attrs, patch));
    this.view.dispatch(tr.setSelection(NodeSelection.create(tr.doc, pos)));
  }

  startResize(e) {
    e.preventDefault();
    e.stopPropagation();
    const lay = imageLayout(this.node.attrs, { w: this.img.naturalWidth || 200, h: this.img.naturalHeight || 150 });
    const ratio = lay.h / lay.w;
    const startX = e.clientX;
    const max = this.ctx.maxWidth();
    let w = lay.w;
    const move = (ev) => {
      w = Math.round(Math.max(24, Math.min(max, lay.w + ev.clientX - startX)));
      this.dom.style.width = w + 'px';
      this.dom.style.height = Math.round(w * ratio) + 'px';
      const l2 = imageLayout(Object.assign({}, this.node.attrs, { width: w, height: Math.round(w * ratio) }), null);
      Object.assign(this.img.style, { width: l2.iw + 'px', height: l2.ih + 'px', left: l2.left + 'px', top: l2.top + 'px' });
    };
    const up = () => {
      window.removeEventListener('mousemove', move);
      window.removeEventListener('mouseup', up);
      if (w !== lay.w) this.setAttrs({ width: w, height: Math.round(w * ratio) });
    };
    window.addEventListener('mousemove', move);
    window.addEventListener('mouseup', up);
  }

  alt() {
    const v = prompt('Describe the picture (for screen readers and when it cannot be shown)', this.node.attrs.alt || '');
    if (v != null) this.setAttrs({ alt: v.trim() || null });
  }

  resetSize() {
    const nw = this.img.naturalWidth, nh = this.img.naturalHeight;
    if (!nw) return;
    const max = this.ctx.maxWidth();
    const w = Math.min(nw, max);
    this.setAttrs({ width: w, height: Math.round(w * nh / nw), crop: null });
  }

  crop() {
    cropDialog(this.img.src, this.img.naturalWidth, this.img.naturalHeight, this.node.attrs.crop, (crop) => {
      // Keep the scale of the picture: the box shrinks or grows with the crop.
      const a = this.node.attrs;
      const lay = imageLayout(a, { w: this.img.naturalWidth, h: this.img.naturalHeight });
      const w = Math.max(16, Math.round(lay.iw * (1 - crop.l - crop.r)));
      const h = Math.max(16, Math.round(lay.ih * (1 - crop.t - crop.b)));
      const none = !crop.l && !crop.t && !crop.r && !crop.b;
      this.setAttrs({ crop: none ? null : crop, width: w, height: h });
    });
  }
}

function modal(title, body, buttons) {
  const back = el('div', { class: 'dc-modal-back' });
  const box = el('div', { class: 'dc-modal', role: 'dialog', 'aria-label': title }, el('h2', {}, title), body);
  const row = el('div', { class: 'row dc-modal-buttons' });
  const close = () => {
    back.remove();
    document.removeEventListener('keydown', onKey, true);
  };
  const onKey = (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      close();
    }
  };
  for (const [label, cls, fn] of buttons) {
    row.append(el('button', { type: 'button', class: 'btn ' + (cls || ''), onclick: () => (fn() === false ? null : close()) }, label));
  }
  box.append(row);
  back.append(box);
  back.addEventListener('mousedown', (e) => e.target === back && close());
  document.addEventListener('keydown', onKey, true);
  document.body.append(back);
  return { close, box };
}

/** Lets the user pick the visible part of a picture; calls done({l,t,r,b}). */
export function cropDialog(src, nw, nh, crop, done) {
  crop = Object.assign({ l: 0, t: 0, r: 0, b: 0 }, crop || {});
  const maxW = Math.min(innerWidth * 0.8, 900), maxH = innerHeight * 0.6;
  const scale = Math.min(maxW / nw, maxH / nh, 1);
  const W = Math.round(nw * scale), H = Math.round(nh * scale);
  const stage = el('div', { class: 'dc-crop' });
  stage.style.width = W + 'px';
  stage.style.height = H + 'px';
  const img = el('img', { src, draggable: 'false' });
  img.style.width = W + 'px';
  img.style.height = H + 'px';
  const rect = el('div', { class: 'dc-crop-rect' });
  for (const h of ['nw', 'ne', 'sw', 'se']) rect.append(el('span', { class: 'dc-crop-h ' + h, 'data-h': h }));
  stage.append(img, rect);
  const draw = () => {
    Object.assign(rect.style, { left: crop.l * W + 'px', top: crop.t * H + 'px', width: (1 - crop.l - crop.r) * W + 'px', height: (1 - crop.t - crop.b) * H + 'px' });
  };
  draw();
  rect.addEventListener('mousedown', (e) => {
    e.preventDefault();
    const h = e.target.dataset.h;
    const sx = e.clientX, sy = e.clientY, c0 = { ...crop };
    const min = 0.05;
    const move = (ev) => {
      const dx = (ev.clientX - sx) / W, dy = (ev.clientY - sy) / H;
      const c = { ...c0 };
      if (!h) {
        const ddx = Math.max(-c0.l, Math.min(c0.r, dx)), ddy = Math.max(-c0.t, Math.min(c0.b, dy));
        c.l = c0.l + ddx; c.r = c0.r - ddx; c.t = c0.t + ddy; c.b = c0.b - ddy;
      } else {
        if (h.includes('w')) c.l = Math.max(0, Math.min(1 - c0.r - min, c0.l + dx));
        if (h.includes('e')) c.r = Math.max(0, Math.min(1 - c0.l - min, c0.r - dx));
        if (h.includes('n')) c.t = Math.max(0, Math.min(1 - c0.b - min, c0.t + dy));
        if (h.includes('s')) c.b = Math.max(0, Math.min(1 - c0.t - min, c0.b - dy));
      }
      crop = c;
      draw();
    };
    const up = () => {
      window.removeEventListener('mousemove', move);
      window.removeEventListener('mouseup', up);
    };
    window.addEventListener('mousemove', move);
    window.addEventListener('mouseup', up);
  });
  const round = (v) => Math.round(v * 10000) / 10000;
  modal('Crop picture', el('div', {}, el('p', { class: 'muted' }, 'Drag the corners, or drag the frame to move it.'), stage), [
    ['Apply', '', () => done({ l: round(crop.l), t: round(crop.t), r: round(crop.r), b: round(crop.b) })],
    ['No cropping', 'light', () => done({ l: 0, t: 0, r: 0, b: 0 })],
    ['Cancel', 'light', () => {}],
  ]);
}

/** A dialog to pick a picture from the user's files; calls pick(path). */
export function filePicker(api, file, pick) {
  const list = el('div', { class: 'dc-picker' });
  const crumbs = el('div', { class: 'dc-picker-crumbs' });
  const body = el('div', {}, crumbs, list);
  const dlg = modal('Insert a picture from Files', body, [['Cancel', 'light', () => {}]]);
  const show = async (dir) => {
    list.textContent = 'Loading…';
    const res = await fetch(api + 'browse?file=' + file + '&dir=' + encodeURIComponent(dir), { credentials: 'same-origin' });
    const data = await res.json().catch(() => ({}));
    list.textContent = '';
    crumbs.textContent = data.dir || dir;
    if (!res.ok) {
      list.append(el('p', { class: 'err' }, data.error || 'Could not open the folder.'));
      return;
    }
    if (data.parent) list.append(el('button', { type: 'button', class: 'dc-picker-item', onclick: () => show(data.parent) }, '⬑ Up'));
    for (const f of data.folders) list.append(el('button', { type: 'button', class: 'dc-picker-item folder', onclick: () => show(f.path) }, '📁 ' + f.name));
    for (const f of data.images) {
      const thumb = el('img', { loading: 'lazy', alt: '', src: (document.getElementById('ed-app').dataset.prefix || '') + '/index.php/core/preview?fileId=' + f.id + '&x=96&y=96&a=0' });
      list.append(el('button', { type: 'button', class: 'dc-picker-item image', title: f.name, onclick: () => (dlg.close(), pick(f.path)) }, thumb, el('span', {}, f.name)));
    }
    if (!data.folders.length && !data.images.length) list.append(el('p', { class: 'muted' }, 'No pictures here.'));
  };
  show('/');
}

// --- toolbar ---

function buildToolbar(bar, view, ctx) {
  const rich = ctx.format === 'docx';
  const items = [
    { title: 'Undo (Ctrl+Z)', icon: 'undo', run: undo },
    { title: 'Redo (Ctrl+Y)', icon: 'redo', run: redo },
    { sep: true },
    { select: 'style' },
  ];
  if (rich) items.push({ select: 'font' }, { select: 'size' });
  items.push({ sep: true },
    { title: 'Bold (Ctrl+B)', icon: 'bold', run: toggleMark(marks.strong), active: (s) => markActive(s, marks.strong) },
    { title: 'Italic (Ctrl+I)', icon: 'italic', run: toggleMark(marks.em), active: (s) => markActive(s, marks.em) });
  if (rich) {
    items.push(
      { title: 'Underline (Ctrl+U)', icon: 'underline', run: toggleMark(marks.underline), active: (s) => markActive(s, marks.underline) },
      { title: 'Strikethrough', icon: 'strike', run: toggleMark(marks.strike), active: (s) => markActive(s, marks.strike) },
      { color: 'color', title: 'Text colour', def: '#c00000' },
      { color: 'highlight', title: 'Highlight', def: '#fff2a8' });
  } else {
    items.push({ title: 'Code (Ctrl+`)', icon: 'code', run: toggleMark(marks.code), active: (s) => markActive(s, marks.code) });
  }
  items.push({ title: 'Link (Ctrl+K)', icon: 'link', run: editLink, active: (s) => markActive(s, marks.link) }, { sep: true });
  if (rich) {
    for (const a of ['left', 'center', 'right', 'justify']) {
      items.push({ title: 'Align ' + a, icon: a, run: setAlign(a), active: (s) => alignActive(s, a) });
    }
    items.push({ sep: true });
  }
  items.push(
    { title: 'Bulleted list', icon: 'ul', run: toggleList(nodes.bullet_list), active: (s) => inside(s, nodes.bullet_list) },
    { title: 'Numbered list', icon: 'ol', run: toggleList(nodes.ordered_list), active: (s) => inside(s, nodes.ordered_list) },
    { title: 'Quote', icon: 'quote', run: toggleQuote, active: (s) => inside(s, nodes.blockquote) },
    { title: 'Code block', icon: 'codeblock', run: toggleBlock(nodes.code_block), active: (s) => blockActive(s, nodes.code_block) },
    { title: 'Horizontal line', icon: 'hr', run: insertBlock(nodes.horizontal_rule) });
  if (rich) {
    items.push({ sep: true },
      { title: 'Insert picture', icon: 'image', menu: 'image' },
      { title: 'Table', icon: 'table', menu: 'table', active: (s) => isInTable(s) },
      { title: 'Page break', icon: 'pagebreak', run: insertBlock(nodes.page_break) });
  }
  const styles = [
    { label: 'Normal text', run: setBlockType(nodes.paragraph), active: (s) => blockActive(s, nodes.paragraph) },
    { label: 'Title', run: setBlockType(nodes.heading, { level: 1 }), active: (s) => blockActive(s, nodes.heading, { level: 1 }) },
    { label: 'Heading', run: setBlockType(nodes.heading, { level: 2 }), active: (s) => blockActive(s, nodes.heading, { level: 2 }) },
    { label: 'Subheading', run: setBlockType(nodes.heading, { level: 3 }), active: (s) => blockActive(s, nodes.heading, { level: 3 }) },
    { label: 'Heading 4', run: setBlockType(nodes.heading, { level: 4 }), active: (s) => blockActive(s, nodes.heading, { level: 4 }) },
    { label: 'Code', run: setBlockType(nodes.code_block), active: (s) => blockActive(s, nodes.code_block) },
  ];
  const fonts = ['Calibri', 'Arial', 'Aptos', 'Cambria', 'Georgia', 'Helvetica', 'Times New Roman', 'Verdana', 'Courier New'];
  const sizes = [8, 9, 10, 10.5, 11, 12, 14, 16, 18, 20, 24, 28, 36, 48];
  const option = (label, value) => {
    const o = document.createElement('option');
    o.textContent = label;
    o.value = value;
    return o;
  };
  const buttons = [];
  const selects = {};
  const colorInputs = [];
  const focus = () => view.focus();
  for (const it of items) {
    if (it.sep) {
      bar.append(el('span', { class: 'dc-sep' }));
      continue;
    }
    if (it.select) {
      const s = el('select', { class: 'dc-select dc-select-' + it.select });
      if (it.select === 'style') {
        s.title = 'Text style';
        styles.forEach((st, i) => s.append(option(st.label, String(i))));
        s.append(option('—', '-1'));
        s.lastChild.hidden = true;
        s.addEventListener('change', () => {
          const st = styles[+s.value];
          if (st) st.run(view.state, view.dispatch, view);
          focus();
        });
      } else if (it.select === 'font') {
        s.title = 'Font';
        s.append(option('Default font', ''));
        for (const f of fonts) s.append(option(f, f));
        s.addEventListener('change', () => {
          setMark(marks.font, s.value ? { family: s.value } : null)(view.state, view.dispatch);
          focus();
        });
      } else {
        s.title = 'Font size';
        s.append(option('Size', ''));
        for (const n of sizes) s.append(option(String(n), String(n)));
        s.addEventListener('change', () => {
          setMark(marks.font_size, s.value ? { size: +s.value } : null)(view.state, view.dispatch);
          focus();
        });
      }
      s.setAttribute('aria-label', s.title);
      selects[it.select] = s;
      bar.append(s);
      continue;
    }
    if (it.color) {
      const type = marks[it.color];
      const wrap = el('label', { class: 'dc-color', title: it.title });
      const sw = el('span', { class: 'dc-swatch dc-swatch-' + it.color }, it.color === 'color' ? 'A' : '');
      const input = el('input', { type: 'color', value: it.def, 'aria-label': it.title });
      input.addEventListener('input', () => setMark(type, { color: input.value })(view.state, view.dispatch));
      input.addEventListener('change', focus);
      const clear = el('button', { type: 'button', class: 'dc-x', title: 'No ' + it.title.toLowerCase(), 'aria-label': 'No ' + it.title.toLowerCase() }, '×');
      clear.addEventListener('mousedown', (e) => e.preventDefault());
      clear.addEventListener('click', () => {
        setMark(type, null)(view.state, view.dispatch);
        focus();
      });
      wrap.append(sw, input);
      bar.append(wrap, clear);
      colorInputs.push({ type, sw, kind: it.color });
      continue;
    }
    const b = el('button', { type: 'button', title: it.title, 'aria-label': it.title });
    b.innerHTML = icon(it.icon);
    b.addEventListener('mousedown', (e) => e.preventDefault());
    if (it.menu) {
      b.setAttribute('aria-haspopup', 'menu');
      b.addEventListener('click', () => ctx.openMenu(it.menu, b));
    } else {
      b.addEventListener('click', () => {
        it.run(view.state, view.dispatch, view);
        focus();
      });
    }
    bar.append(b);
    buttons.push({ b, it });
  }
  return (state) => {
    for (const { b, it } of buttons) {
      if (it.run) {
        const enabled = it.run(state, null, view);
        b.disabled = !enabled && !(it.active && it.active(state));
      }
      b.classList.toggle('on', !!(it.active && it.active(state)));
    }
    const idx = styles.findIndex((st) => st.active(state));
    selects.style.value = String(idx);
    if (selects.font) selects.font.value = markAttr(state, marks.font, 'family') || '';
    if (selects.size) {
      const size = markAttr(state, marks.font_size, 'size');
      selects.size.value = size ? String(size) : '';
    }
    for (const c of colorInputs) {
      const v = markAttr(state, c.type, 'color');
      if (c.kind === 'color') c.sw.style.borderBottomColor = v || 'var(--fg)';
      else c.sw.style.background = v || 'transparent';
    }
  };
}

function popupMenu(anchor, items) {
  document.querySelectorAll('.dc-menu').forEach((m) => m.remove());
  const menu = el('div', { class: 'dc-menu', role: 'menu' });
  for (const [label, fn, enabled = true] of items) {
    if (label === '-') {
      menu.append(el('hr'));
      continue;
    }
    menu.append(el('button', { type: 'button', role: 'menuitem', disabled: !enabled, onclick: () => (menu.remove(), fn()) }, label));
  }
  const r = anchor.getBoundingClientRect();
  menu.style.left = Math.min(r.left, innerWidth - 240) + 'px';
  menu.style.top = r.bottom + 4 + 'px';
  document.body.append(menu);
  const off = (e) => {
    if (!menu.contains(e.target) && e.target !== anchor) {
      menu.remove();
      document.removeEventListener('mousedown', off, true);
    }
  };
  setTimeout(() => document.addEventListener('mousedown', off, true));
  const first = menu.querySelector('button:not([disabled])');
  if (first) first.focus();
}

// --- the view ---

/**
 * Creates the editor view for the shared document in ydoc. opts:
 * canWrite, toolbar (element or null), onChange(view, tr), format
 * ("docx" | "md"), images: {url(src), upload(file) -> attrs, fromFiles(cb)},
 * maxWidth() (px).
 */
export function createView(host, ydoc, awareness, opts = {}) {
  const type = ydoc.getXmlFragment(FRAGMENT);
  const format = opts.format || 'md';
  const rich = format === 'docx';
  // Start from the shared document with its node mapping, so the sync
  // plugin does not have to re-render (and dispatch) while the view is
  // still being constructed.
  const { doc, mapping } = initProseMirrorDoc(type, schema);
  const plugins = [ySyncPlugin(type, { mapping })];
  if (awareness) plugins.push(yCursorPlugin(awareness));
  plugins.push(yUndoPlugin());
  if (rich) plugins.push(columnResizing(), tableEditing());
  plugins.push(buildInputRules(), keymap(buildKeymap(rich)), keymap(baseKeymap), dropCursor(), gapCursor());
  const images = opts.images || { url: (src) => src };
  const ctx = {
    format,
    canWrite: !!opts.canWrite,
    imageURL: (src) => images.url(src),
    maxWidth: opts.maxWidth || (() => 640),
  };
  let updateBar = () => {};
  let view;

  const insertImage = (attrs) => {
    const max = ctx.maxWidth();
    let { width, height } = attrs;
    if (width > max) {
      height = Math.round(height * max / width);
      width = max;
    }
    const node = nodes.image.create({ src: attrs.src, alt: attrs.alt || null, width, height });
    view.dispatch(view.state.tr.replaceSelectionWith(node).scrollIntoView());
    view.focus();
  };
  const uploadFiles = async (files) => {
    for (const f of files) {
      if (!/^image\//.test(f.type)) continue;
      try {
        insertImage(Object.assign(await images.upload(f), { alt: f.name.replace(/\.[^.]+$/, '') }));
      } catch (err) {
        alert(err.message);
      }
    }
  };
  ctx.openMenu = (name, anchor) => {
    const s = view.state;
    if (name === 'image') {
      const input = el('input', { type: 'file', accept: 'image/*', multiple: true });
      input.addEventListener('change', () => uploadFiles([...input.files]));
      popupMenu(anchor, [
        ['Upload from this device…', () => input.click()],
        ['Choose from Files…', () => images.fromFiles(insertImage)],
      ]);
    } else if (name === 'table') {
      const cmd = (c) => () => {
        c(view.state, view.dispatch);
        view.focus();
      };
      const can = (c) => c(s);
      popupMenu(anchor, [
        ['Insert table (3 × 3)', cmd(insertTable(3, 3)), !isInTable(s)],
        ['-'],
        ['Add row above', cmd(addRowBefore), can(addRowBefore)],
        ['Add row below', cmd(addRowAfter), can(addRowAfter)],
        ['Add column left', cmd(addColumnBefore), can(addColumnBefore)],
        ['Add column right', cmd(addColumnAfter), can(addColumnAfter)],
        ['-'],
        ['Merge cells', cmd(mergeCells), can(mergeCells)],
        ['Split cell', cmd(splitCell), can(splitCell)],
        ['Header row on/off', cmd(toggleHeaderRow), can(toggleHeaderRow)],
        ['-'],
        ['Delete row', cmd(deleteRow), can(deleteRow)],
        ['Delete column', cmd(deleteColumn), can(deleteColumn)],
        ['Delete table', cmd(deleteTable), can(deleteTable)],
      ]);
    }
  };

  view = new EditorView(host, {
    state: EditorState.create({ schema, doc, plugins }),
    editable: () => !!opts.canWrite,
    attributes: { class: 'dc-doc', spellcheck: 'true', 'aria-label': 'Document' },
    nodeViews: { image: (node, v, getPos) => new ImageView(node, v, getPos, ctx) },
    handlePaste: (v, e) => {
      const files = rich ? [...(e.clipboardData && e.clipboardData.files) || []].filter((f) => /^image\//.test(f.type)) : [];
      if (!files.length) return false;
      uploadFiles(files);
      return true;
    },
    handleDrop: (v, e) => {
      const files = rich ? [...(e.dataTransfer && e.dataTransfer.files) || []].filter((f) => /^image\//.test(f.type)) : [];
      if (!files.length) return false;
      const pos = v.posAtCoords({ left: e.clientX, top: e.clientY });
      if (pos) v.dispatch(v.state.tr.setSelection(TextSelection.near(v.state.doc.resolve(pos.pos))));
      uploadFiles(files);
      return true;
    },
    // Plugins may dispatch during construction, before `view` is
    // assigned: always use the view ProseMirror passes as `this`.
    dispatchTransaction(tr) {
      this.updateState(this.state.apply(tr));
      updateBar(this.state);
      if (opts.onChange) opts.onChange(this, tr);
    },
  });
  if (opts.toolbar) {
    updateBar = buildToolbar(opts.toolbar, view, ctx);
    updateBar(view.state);
  }
  view.talanor = { insertImage, uploadFiles, openMenu: ctx.openMenu };
  if (opts.onChange) opts.onChange(view, null);
  return view;
}

// --- the page ---

const twipsToPx = (t) => Math.round(t / 15);

function applyPage(page, editor) {
  const p = Object.assign({}, DEFAULT_PAGE, page || {});
  const [mt, mr, mb, ml] = p.margins;
  Object.assign(editor.style, {
    width: twipsToPx(p.width) + 'px',
    minHeight: twipsToPx(p.height) + 'px',
    fontFamily: `'${String(p.font).replace(/['";]/g, '')}', system-ui, sans-serif`,
    fontSize: Math.round(p.fontSize * 4 / 3 * 10) / 10 + 'px',
  });
  editor.style.setProperty('--dc-pad', `${twipsToPx(mt)}px ${twipsToPx(mr)}px ${twipsToPx(mb)}px ${twipsToPx(ml)}px`);
  // Printing uses the document's page size and margins.
  let st = document.getElementById('dc-page-style');
  if (!st) {
    st = el('style', { id: 'dc-page-style' });
    document.head.append(st);
  }
  const mm = (t) => (t / 1440 * 25.4).toFixed(1) + 'mm';
  st.textContent = `@page{size:${mm(p.width)} ${mm(p.height)};margin:${mm(mt)} ${mm(mr)} ${mm(mb)} ${mm(ml)}}`;
  return twipsToPx(p.width - mr - ml);
}

/**
 * Starts the collaborative editor on the page (#ed-app, #dc-editor,
 * #dc-toolbar). options.onChange(view) runs after every change and once
 * the editor is ready; it returns the Collab instance.
 */
export function mountEditor(options = {}) {
  const root = document.getElementById('ed-app');
  if (!root) return null;
  const d = root.dataset;
  const user = { name: d.user, color: colorFor(d.user) };
  const statusEl = document.getElementById('ed-status');
  const peersEl = document.getElementById('ed-peers');
  const host = document.getElementById('dc-editor');
  const bar = document.getElementById('dc-toolbar');
  const banner = document.getElementById('ed-banner');
  const notice = document.getElementById('dc-notice');
  let view = null, format = 'md', docPath = '/', textWidth = 640;

  const isDocx = (name) => /\.docx$/i.test(name);
  const collab = new Collab({
    api: d.api,
    file: +d.file,
    csrf: d.csrf,
    user,
    seed: (content, init) => (isDocx(init.name) ? docxToYDoc(content) : markdownToYDoc(content)),
    serialize: (ydoc) => (format === 'docx'
      ? yDocToDocx(ydoc, view ? view.state.doc : null)
      : serializeMarkdown(view ? view.state.doc : yDocToProsemirror(schema, ydoc))),
    onStatus: (s, detail) => {
      statusEl.textContent = statusText(s, detail);
      statusEl.dataset.state = s;
    },
    onPeers: (list) => renderPeers(peersEl, list),
    onReset: (kind) => {
      banner.hidden = false;
      if (kind === 'deleted') {
        banner.textContent = 'This file was deleted.';
        if (view) view.setProps({ editable: () => false });
        return;
      }
      banner.textContent = 'The file was changed elsewhere. Loading the new version…';
      setTimeout(() => location.reload(), 1200);
    },
    onReady: (init) => {
      format = isDocx(init.name) ? 'docx' : 'md';
      docPath = init.path || '/';
      root.classList.add('fmt-' + format);
      const davBase = (d.prefix || '') + '/remote.php/webdav';
      const images = {
        url: (src) => {
          if (!src) return '';
          if (src.startsWith('media:')) return d.api + 'media?file=' + d.file + '&id=' + encodeURIComponent(src.slice(6));
          if (/^(https?:|data:)/i.test(src)) return src;
          // Markdown: relative to the document's folder.
          const dir = docPath.replace(/\/[^/]*$/, '');
          const parts = (src.startsWith('/') ? src : dir + '/' + src).split('/');
          const out = [];
          for (const p of parts) {
            if (p === '..') out.pop();
            else if (p && p !== '.') out.push(p);
          }
          return davBase + '/' + out.map(encodeURIComponent).join('/');
        },
        upload: async (file) => {
          const res = await fetch(d.api + 'media?file=' + d.file, {
            method: 'POST', credentials: 'same-origin', body: file,
            headers: { 'Content-Type': file.type || 'application/octet-stream', requesttoken: d.csrf },
          });
          const data = await res.json().catch(() => ({}));
          if (!res.ok) throw new Error(data.error || 'The upload failed.');
          return data;
        },
        fromFiles: (insert) => filePicker(d.api, d.file, async (path) => {
          const res = await collab.post('media?file=' + d.file, { path });
          if (!res.ok) return alert(res.error || 'The picture could not be added.');
          insert(Object.assign(res.data, { alt: path.split('/').pop().replace(/\.[^.]+$/, '') }));
        }),
      };
      if (format === 'docx') {
        const page = collab.doc.getMap('page');
        textWidth = applyPage(page.toJSON(), host);
        page.observe(() => (textWidth = applyPage(page.toJSON(), host)));
      }
      view = createView(host, collab.doc, collab.awareness, {
        canWrite: init.canWrite, toolbar: init.canWrite ? bar : null, onChange: options.onChange,
        format, images, maxWidth: () => textWidth,
      });
      if (!init.canWrite && bar) bar.hidden = true;
      if (init.canWrite) view.focus();
      const base = init.name.replace(/\.(docx|md|markdown)$/i, '');
      const saveAs = async (name) => {
        const content = yDocToDocx(collab.doc, view.state.doc);
        const res = await collab.post('saveas', { name, content });
        if (res.ok && res.data.url) location.href = res.data.url;
        else alert(res.error || 'Could not create the file.');
      };
      if (init.notice) {
        notice.hidden = false;
        notice.append(el('span', {}, init.notice + ' '), el('button', { type: 'button', class: 'btn small', onclick: () => saveAs(base + ' (editable).docx') }, 'Make an editable copy'));
      } else if (format === 'md' && init.canWrite && !options.noConvert) {
        notice.hidden = false;
        notice.classList.add('subtle');
        notice.append(el('span', {}, 'Markdown keeps simple formatting. For pictures, tables, colours and page layout use a Word document. '),
          el('button', { type: 'button', class: 'btn small light', onclick: () => saveAs(base + '.docx') }, 'Convert to .docx'));
      }
      const top = root.querySelector('.cb-top');
      if (top && !options.noPrint) {
        const p = el('button', { type: 'button', class: 'btn small light', title: 'Print or save as PDF' });
        p.innerHTML = icon('print') + ' PDF';
        p.addEventListener('click', () => window.print());
        top.insertBefore(p, top.querySelector('a[download]'));
      }
      root.classList.add('ready');
    },
  });
  window.talanorDoc = collab; // for debugging
  return collab;
}
