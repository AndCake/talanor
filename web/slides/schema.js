// Text inside slide text boxes. Paragraphs carry alignment, an indent
// level and an optional bullet / number (like PowerPoint). The Go side
// (internal/modules/slides/pptx) reads and writes the same JSON.
import { Schema } from 'prosemirror-model';

const css = (o) => Object.entries(o).filter(([, v]) => v != null && v !== '').map(([k, v]) => k + ':' + v).join(';');

export const schema = new Schema({
  nodes: {
    doc: { content: 'paragraph+' },
    paragraph: {
      content: 'inline*',
      attrs: { align: { default: null }, level: { default: 0 }, list: { default: null } },
      parseDOM: [{ tag: 'p' }],
      toDOM: (n) => ['p', {
        class: 'sl-p' + (n.attrs.list ? ' sl-' + n.attrs.list : ''),
        'data-level': String(n.attrs.level || 0),
        style: css({ 'text-align': n.attrs.align }),
      }, 0],
    },
    text: { group: 'inline' },
    hard_break: { inline: true, group: 'inline', selectable: false, parseDOM: [{ tag: 'br' }], toDOM: () => ['br'] },
  },
  marks: {
    link: {
      attrs: { href: {} },
      inclusive: false,
      parseDOM: [{ tag: 'a[href]', getAttrs: (d) => ({ href: d.getAttribute('href') }) }],
      toDOM: (m) => ['a', { href: m.attrs.href, rel: 'noopener noreferrer nofollow', target: '_blank' }, 0],
    },
    strong: { parseDOM: [{ tag: 'strong' }, { tag: 'b' }], toDOM: () => ['strong', 0] },
    em: { parseDOM: [{ tag: 'em' }, { tag: 'i' }], toDOM: () => ['em', 0] },
    underline: { parseDOM: [{ tag: 'u' }], toDOM: () => ['u', 0] },
    strike: { parseDOM: [{ tag: 's' }], toDOM: () => ['s', 0] },
    color: { attrs: { color: {} }, toDOM: (m) => ['span', { style: 'color:' + m.attrs.color }, 0] },
    font_size: { attrs: { size: {} }, toDOM: (m) => ['span', { style: 'font-size:' + m.attrs.size + 'pt' }, 0] },
    font: { attrs: { family: {} }, toDOM: (m) => ['span', { style: "font-family:'" + String(m.attrs.family).replace(/['";]/g, '') + "'" }, 0] },
  },
});
