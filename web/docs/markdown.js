// Markdown reading and writing on the shared document schema. Formatting
// Markdown cannot hold (colours, alignment, …) is left out when saving;
// the toolbar of Markdown files does not offer it.
import MarkdownIt from 'markdown-it';
import { MarkdownParser, MarkdownSerializer, defaultMarkdownParser, defaultMarkdownSerializer } from 'prosemirror-markdown';
import { schema } from './schema.js';

export const markdownParser = new MarkdownParser(schema, MarkdownIt('commonmark', { html: false }), defaultMarkdownParser.tokens);

const none = { open: '', close: '', mixable: true, expelEnclosingWhitespace: true };

function cellText(state, cell) {
  let text = '';
  cell.forEach((block, _, i) => {
    if (i) text += ' ';
    text += block.textContent;
  });
  return text.replace(/\|/g, '\\|').replace(/\n/g, ' ');
}

export const markdownSerializer = new MarkdownSerializer({
  ...defaultMarkdownSerializer.nodes,
  page_break(state, node) {
    state.write('---');
    state.closeBlock(node);
  },
  image(state, node) {
    const src = node.attrs.src.replace(/[()]/g, '\\$&');
    state.write('![' + state.esc(node.attrs.alt || '') + '](' + src + (node.attrs.title ? ' "' + node.attrs.title.replace(/"/g, '\\"') + '"' : '') + ')');
  },
  // Tables as GitHub-style pipe tables (text only).
  table(state, node) {
    const rows = [];
    node.forEach((row) => {
      const cells = [];
      row.forEach((cell) => cells.push(cellText(state, cell)));
      rows.push('| ' + cells.join(' | ') + ' |');
    });
    if (rows.length) {
      const cols = node.firstChild.childCount;
      rows.splice(1, 0, '|' + ' --- |'.repeat(cols));
    }
    state.write(rows.join('\n'));
    state.closeBlock(node);
  },
}, {
  ...defaultMarkdownSerializer.marks,
  underline: none, strike: none, sup: none, sub: none, color: none, highlight: none, font_size: none, font: none,
});

export function parseMarkdown(text) {
  return markdownParser.parse(text) || schema.topNodeType.createAndFill();
}

export function serializeMarkdown(node) {
  const md = markdownSerializer.serialize(node);
  return md.endsWith('\n') ? md : md + '\n';
}
