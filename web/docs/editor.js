// The collaborative rich text editor for Markdown files (Documents, Slides).
import { EditorState } from 'prosemirror-state';
import { EditorView } from 'prosemirror-view';
import { keymap } from 'prosemirror-keymap';
import { baseKeymap, toggleMark, setBlockType, wrapIn, lift, chainCommands, exitCode } from 'prosemirror-commands';
import { wrapInList, splitListItem, liftListItem, sinkListItem } from 'prosemirror-schema-list';
import { inputRules, wrappingInputRule, textblockTypeInputRule, smartQuotes, emDash, ellipsis, InputRule } from 'prosemirror-inputrules';
import { dropCursor } from 'prosemirror-dropcursor';
import { gapCursor } from 'prosemirror-gapcursor';
import { schema, defaultMarkdownParser, defaultMarkdownSerializer } from 'prosemirror-markdown';
import { ySyncPlugin, yCursorPlugin, yUndoPlugin, undoCommand as undo, redoCommand as redo, prosemirrorToYDoc, yDocToProsemirror, initProseMirrorDoc } from 'y-prosemirror';
import { Collab, colorFor } from '../collab/client.js';
import { statusText, renderPeers } from '../collab/ui.js';

const FRAGMENT = 'prosemirror';

// Note: y-prosemirror's plain `undo`/`redo` ignore the dispatch argument and
// always act; the toolbar probes every command with dispatch = null after
// each change, so only the *Command variants (imported as undo/redo) are safe.

export function parseMarkdown(text) {
  return defaultMarkdownParser.parse(text) || schema.topNodeType.createAndFill();
}

export function serializeMarkdown(node) {
  const md = defaultMarkdownSerializer.serialize(node);
  return md.endsWith('\n') ? md : md + '\n';
}

export function markdownToYDoc(text) {
  return prosemirrorToYDoc(parseMarkdown(text), FRAGMENT);
}

export function yDocToMarkdown(ydoc) {
  return serializeMarkdown(yDocToProsemirror(schema, ydoc));
}

// --- editing commands ---

const nodes = schema.nodes;
const marks = schema.marks;

function markActive(state, type) {
  const { from, $from, to, empty } = state.selection;
  if (empty) return !!type.isInSet(state.storedMarks || $from.marks());
  return state.doc.rangeHasMark(from, to, type);
}

function blockActive(state, type, attrs) {
  const { $from, to } = state.selection;
  const node = $from.parent;
  if (to > $from.end()) return false;
  if (node.type !== type) return false;
  if (!attrs) return true;
  return Object.keys(attrs).every((k) => node.attrs[k] === attrs[k]);
}

function inList(state, type) {
  const { $from } = state.selection;
  for (let d = $from.depth; d > 0; d--) {
    if ($from.node(d).type === type) return true;
  }
  return false;
}

function toggleBlock(type, attrs) {
  return (state, dispatch) => {
    if (blockActive(state, type, attrs)) return setBlockType(nodes.paragraph)(state, dispatch);
    return setBlockType(type, attrs)(state, dispatch);
  };
}

function toggleList(type) {
  return (state, dispatch) => {
    if (inList(state, type)) return liftListItem(nodes.list_item)(state, dispatch);
    return wrapInList(type)(state, dispatch);
  };
}

function toggleQuote(state, dispatch) {
  if (inList(state, nodes.blockquote)) return lift(state, dispatch);
  return wrapIn(nodes.blockquote)(state, dispatch);
}

function insertRule(state, dispatch) {
  if (dispatch) dispatch(state.tr.replaceSelectionWith(nodes.horizontal_rule.create()).scrollIntoView());
  return true;
}

function editLink(state, dispatch) {
  const type = marks.link;
  if (markActive(state, type)) {
    if (dispatch) {
      const { from, to, empty, $from } = state.selection;
      let start = from, end = to;
      if (empty) {
        // Remove the whole link around the cursor.
        const parent = $from.parent;
        const off = $from.parentOffset;
        let pos = $from.start();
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

const hardBreak = chainCommands(exitCode, (state, dispatch) => {
  if (dispatch) dispatch(state.tr.replaceSelectionWith(nodes.hard_break.create()).scrollIntoView());
  return true;
});

function buildKeymap() {
  const isMac = /Mac|iPhone|iPad/.test(navigator.platform);
  const keys = {
    'Mod-z': undo,
    'Mod-y': redo,
    'Shift-Mod-z': redo,
    'Mod-b': toggleMark(marks.strong),
    'Mod-i': toggleMark(marks.em),
    'Mod-`': toggleMark(marks.code),
    'Mod-k': editLink,
    'Shift-Enter': hardBreak,
    'Mod-Enter': hardBreak,
    Enter: splitListItem(nodes.list_item),
    'Mod-[': liftListItem(nodes.list_item),
    'Mod-]': sinkListItem(nodes.list_item),
    Tab: sinkListItem(nodes.list_item),
    'Shift-Tab': liftListItem(nodes.list_item),
    'Shift-Ctrl-0': setBlockType(nodes.paragraph),
    'Shift-Ctrl-\\': setBlockType(nodes.code_block),
  };
  for (let i = 1; i <= 6; i++) keys['Shift-Ctrl-' + i] = setBlockType(nodes.heading, { level: i });
  if (isMac) keys['Ctrl-Enter'] = hardBreak;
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
  // **bold**, *italic*, `code` while typing.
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

// --- toolbar ---

const ICONS = {
  undo: '<path d="M9 14L4 9l5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-3"/>',
  redo: '<path d="M15 14l5-5-5-5"/><path d="M20 9H10a6 6 0 0 0 0 12h3"/>',
  bold: '<path d="M7 5h6a3.5 3.5 0 0 1 0 7H7zM7 12h7a3.5 3.5 0 0 1 0 7H7z"/>',
  italic: '<path d="M11 5h6M7 19h6M14 5l-4 14"/>',
  code: '<path d="M9 8l-4 4 4 4M15 8l4 4-4 4"/>',
  link: '<path d="M10 14a4 4 0 0 0 5.66 0l3-3a4 4 0 0 0-5.66-5.66l-1 1"/><path d="M14 10a4 4 0 0 0-5.66 0l-3 3a4 4 0 0 0 5.66 5.66l1-1"/>',
  ul: '<path d="M9 6h11M9 12h11M9 18h11"/><circle cx="4.5" cy="6" r="1"/><circle cx="4.5" cy="12" r="1"/><circle cx="4.5" cy="18" r="1"/>',
  ol: '<path d="M10 6h10M10 12h10M10 18h10M4 5l1.5-1v5M3.5 14.5a1.5 1.5 0 0 1 3 .5c0 1-3 2.5-3 4h3"/>',
  quote: '<path d="M7 7h4v4c0 3-1.5 5-4 6M14 7h4v4c0 3-1.5 5-4 6"/>',
  codeblock: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M10 10l-2 2 2 2M14 10l2 2-2 2"/>',
  hr: '<path d="M4 12h16"/>',
};

function icon(name) {
  return '<svg viewBox="0 0 24 24" aria-hidden="true">' + ICONS[name] + '</svg>';
}

function buildToolbar(bar, view) {
  const items = [
    { title: 'Undo (Ctrl+Z)', icon: 'undo', run: undo },
    { title: 'Redo (Ctrl+Y)', icon: 'redo', run: redo },
    { sep: true },
    { title: 'Text style', select: true },
    { sep: true },
    { title: 'Bold (Ctrl+B)', icon: 'bold', run: toggleMark(marks.strong), active: (s) => markActive(s, marks.strong) },
    { title: 'Italic (Ctrl+I)', icon: 'italic', run: toggleMark(marks.em), active: (s) => markActive(s, marks.em) },
    { title: 'Code (Ctrl+`)', icon: 'code', run: toggleMark(marks.code), active: (s) => markActive(s, marks.code) },
    { title: 'Link (Ctrl+K)', icon: 'link', run: editLink, active: (s) => markActive(s, marks.link) },
    { sep: true },
    { title: 'Bulleted list', icon: 'ul', run: toggleList(nodes.bullet_list), active: (s) => inList(s, nodes.bullet_list) },
    { title: 'Numbered list', icon: 'ol', run: toggleList(nodes.ordered_list), active: (s) => inList(s, nodes.ordered_list) },
    { title: 'Quote', icon: 'quote', run: toggleQuote, active: (s) => inList(s, nodes.blockquote) },
    { title: 'Code block', icon: 'codeblock', run: toggleBlock(nodes.code_block), active: (s) => blockActive(s, nodes.code_block) },
    { title: 'Horizontal line', icon: 'hr', run: insertRule },
  ];
  const styles = [
    { label: 'Normal text', run: setBlockType(nodes.paragraph), active: (s) => blockActive(s, nodes.paragraph) },
    { label: 'Title', run: setBlockType(nodes.heading, { level: 1 }), active: (s) => blockActive(s, nodes.heading, { level: 1 }) },
    { label: 'Heading', run: setBlockType(nodes.heading, { level: 2 }), active: (s) => blockActive(s, nodes.heading, { level: 2 }) },
    { label: 'Subheading', run: setBlockType(nodes.heading, { level: 3 }), active: (s) => blockActive(s, nodes.heading, { level: 3 }) },
    { label: 'Heading 4', run: setBlockType(nodes.heading, { level: 4 }), active: (s) => blockActive(s, nodes.heading, { level: 4 }) },
    { label: 'Code', run: setBlockType(nodes.code_block), active: (s) => blockActive(s, nodes.code_block) },
  ];
  const buttons = [];
  let select;
  for (const it of items) {
    if (it.sep) {
      const s = document.createElement('span');
      s.className = 'dc-sep';
      bar.append(s);
      continue;
    }
    if (it.select) {
      select = document.createElement('select');
      select.title = it.title;
      select.setAttribute('aria-label', it.title);
      const option = (label, value) => {
        const o = document.createElement('option');
        o.textContent = label;
        o.value = value;
        return o;
      };
      styles.forEach((st, i) => select.append(option(st.label, String(i))));
      select.append(option('—', '-1'));
      select.options[select.options.length - 1].hidden = true;
      select.addEventListener('change', () => {
        const st = styles[+select.value];
        if (st) st.run(view.state, view.dispatch, view);
        view.focus();
      });
      bar.append(select);
      continue;
    }
    const b = document.createElement('button');
    b.type = 'button';
    b.title = it.title;
    b.setAttribute('aria-label', it.title);
    b.innerHTML = icon(it.icon);
    b.addEventListener('mousedown', (e) => e.preventDefault()); // keep the selection
    b.addEventListener('click', () => {
      it.run(view.state, view.dispatch, view);
      view.focus();
    });
    bar.append(b);
    buttons.push({ b, it });
  }
  return (state) => {
    for (const { b, it } of buttons) {
      const enabled = it.run(state, null, view);
      b.disabled = !enabled && !(it.active && it.active(state));
      b.classList.toggle('on', !!(it.active && it.active(state)));
    }
    const idx = styles.findIndex((st) => st.active(state));
    select.value = String(idx);
  };
}

// --- page ---

/**
 * Creates the editor view for the shared document in ydoc. opts:
 * canWrite, toolbar (element or null), onChange(view, tr).
 */
export function createView(host, ydoc, awareness, opts = {}) {
  const type = ydoc.getXmlFragment(FRAGMENT);
  // Start from the shared document with its node mapping, so the sync
  // plugin does not have to re-render (and dispatch) while the view is
  // still being constructed.
  const { doc, mapping } = initProseMirrorDoc(type, schema);
  const plugins = [ySyncPlugin(type, { mapping })];
  if (awareness) plugins.push(yCursorPlugin(awareness));
  plugins.push(yUndoPlugin(), buildInputRules(), keymap(buildKeymap()), keymap(baseKeymap), dropCursor(), gapCursor());
  let updateBar = () => {};
  const view = new EditorView(host, {
    state: EditorState.create({ schema, doc, plugins }),
    editable: () => !!opts.canWrite,
    attributes: { class: 'dc-doc', spellcheck: 'true', 'aria-label': 'Document' },
    // Plugins may dispatch during construction, before `view` is
    // assigned: always use the view ProseMirror passes as `this`.
    dispatchTransaction(tr) {
      this.updateState(this.state.apply(tr));
      updateBar(this.state);
      if (opts.onChange) opts.onChange(this, tr);
    },
  });
  if (opts.toolbar) {
    updateBar = buildToolbar(opts.toolbar, view);
    updateBar(view.state);
  }
  if (opts.onChange) opts.onChange(view, null);
  return view;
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
  let view;

  const collab = new Collab({
    api: d.api,
    file: +d.file,
    csrf: d.csrf,
    user,
    seed: markdownToYDoc,
    serialize: () => serializeMarkdown(view ? view.state.doc : yDocToProsemirror(schema, collab.doc)),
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
      view = createView(host, collab.doc, collab.awareness, {
        canWrite: init.canWrite, toolbar: init.canWrite ? bar : null, onChange: options.onChange,
      });
      if (!init.canWrite && bar) bar.hidden = true;
      if (init.canWrite) view.focus();
      root.classList.add('ready');
    },
  });
  window.gonextDoc = collab; // for debugging
  return collab;
}
