// The document schema shared by .docx and .md documents. Node and mark
// names follow prosemirror-markdown (so its Markdown parser works), plus
// what Word documents need: alignment, colours, sizes, fonts, pictures
// with size and crop, tables and page breaks. The Go side (internal/
// modules/docs/docx) reads and writes the same JSON.
import { Schema } from 'prosemirror-model';
import { tableNodes } from 'prosemirror-tables';

const alignAttr = { align: { default: null } };
const alignStyle = (node) => (node.attrs.align ? { style: 'text-align:' + node.attrs.align } : {});
const alignFromDOM = (dom) => {
  const a = dom.style && dom.style.textAlign;
  return ['center', 'right', 'justify'].includes(a) ? a : null;
};

const nodes = {
  doc: { content: 'block+' },
  paragraph: {
    content: 'inline*',
    group: 'block',
    attrs: alignAttr,
    parseDOM: [{ tag: 'p', getAttrs: (dom) => ({ align: alignFromDOM(dom) }) }],
    toDOM: (node) => ['p', alignStyle(node), 0],
  },
  blockquote: {
    content: 'block+',
    group: 'block',
    parseDOM: [{ tag: 'blockquote' }],
    toDOM: () => ['blockquote', 0],
  },
  horizontal_rule: {
    group: 'block',
    parseDOM: [{ tag: 'hr' }],
    toDOM: () => ['div', { class: 'dc-hr' }, ['hr']],
  },
  page_break: {
    group: 'block',
    parseDOM: [{ tag: 'div.dc-pagebreak' }],
    toDOM: () => ['div', { class: 'dc-pagebreak', contenteditable: 'false' }, ['span', 'Page break']],
  },
  heading: {
    attrs: { level: { default: 1 }, align: { default: null } },
    content: 'inline*',
    group: 'block',
    defining: true,
    parseDOM: [1, 2, 3, 4, 5, 6].map((level) => ({ tag: 'h' + level, getAttrs: (dom) => ({ level, align: alignFromDOM(dom) }) })),
    toDOM: (node) => ['h' + node.attrs.level, alignStyle(node), 0],
  },
  code_block: {
    content: 'text*',
    group: 'block',
    code: true,
    defining: true,
    marks: '',
    attrs: { params: { default: '' } },
    parseDOM: [{ tag: 'pre', preserveWhitespace: 'full' }],
    toDOM: () => ['pre', ['code', 0]],
  },
  ordered_list: {
    content: 'list_item+',
    group: 'block',
    attrs: { order: { default: 1 }, tight: { default: false } },
    parseDOM: [{ tag: 'ol', getAttrs: (dom) => ({ order: dom.hasAttribute('start') ? +dom.getAttribute('start') : 1 }) }],
    toDOM: (node) => ['ol', node.attrs.order === 1 ? {} : { start: node.attrs.order }, 0],
  },
  bullet_list: {
    content: 'list_item+',
    group: 'block',
    attrs: { tight: { default: false } },
    parseDOM: [{ tag: 'ul' }],
    toDOM: () => ['ul', 0],
  },
  list_item: {
    content: 'paragraph block*',
    defining: true,
    parseDOM: [{ tag: 'li' }],
    toDOM: () => ['li', 0],
  },
  text: { group: 'inline' },
  image: {
    inline: true,
    attrs: {
      src: {}, alt: { default: null }, title: { default: null },
      width: { default: null }, height: { default: null }, crop: { default: null },
    },
    group: 'inline',
    draggable: true,
    parseDOM: [{
      tag: 'img[src]',
      getAttrs: (dom) => ({
        src: dom.getAttribute('src'), title: dom.getAttribute('title'), alt: dom.getAttribute('alt'),
        width: +dom.getAttribute('width') || null, height: +dom.getAttribute('height') || null,
      }),
    }],
    toDOM: (node) => ['img', { src: node.attrs.src, alt: node.attrs.alt, title: node.attrs.title, width: node.attrs.width, height: node.attrs.height }],
  },
  hard_break: {
    inline: true,
    group: 'inline',
    selectable: false,
    parseDOM: [{ tag: 'br' }],
    toDOM: () => ['br'],
  },
  ...tableNodes({
    tableGroup: 'block',
    cellContent: 'block+',
    cellAttributes: {
      background: {
        default: null,
        getFromDOM: (dom) => dom.style.backgroundColor || null,
        setDOMAttr: (value, attrs) => {
          if (value) attrs.style = (attrs.style || '') + 'background-color:' + value + ';';
        },
      },
    },
  }),
};

const colorMark = (name, css) => ({
  attrs: { color: {} },
  parseDOM: [],
  toDOM: (mark) => ['span', { style: css + ':' + mark.attrs.color }, 0],
});

const marks = {
  link: {
    attrs: { href: {}, title: { default: null } },
    inclusive: false,
    parseDOM: [{ tag: 'a[href]', getAttrs: (dom) => ({ href: dom.getAttribute('href'), title: dom.getAttribute('title') }) }],
    toDOM: (mark) => ['a', { href: mark.attrs.href, title: mark.attrs.title, rel: 'noopener noreferrer nofollow' }, 0],
  },
  em: {
    parseDOM: [{ tag: 'i' }, { tag: 'em' }, { style: 'font-style=italic' }],
    toDOM: () => ['em', 0],
  },
  strong: {
    parseDOM: [{ tag: 'strong' }, { tag: 'b', getAttrs: (n) => n.style.fontWeight !== 'normal' && null }, { style: 'font-weight', getAttrs: (v) => /^(bold(er)?|[5-9]\d{2,})$/.test(v) && null }],
    toDOM: () => ['strong', 0],
  },
  underline: {
    parseDOM: [{ tag: 'u' }, { style: 'text-decoration=underline' }],
    toDOM: () => ['u', 0],
  },
  strike: {
    parseDOM: [{ tag: 's' }, { tag: 'del' }, { style: 'text-decoration=line-through' }],
    toDOM: () => ['s', 0],
  },
  sup: { excludes: 'sub', parseDOM: [{ tag: 'sup' }], toDOM: () => ['sup', 0] },
  sub: { excludes: 'sup', parseDOM: [{ tag: 'sub' }], toDOM: () => ['sub', 0] },
  code: {
    parseDOM: [{ tag: 'code' }],
    toDOM: () => ['code', 0],
  },
  color: colorMark('color', 'color'),
  highlight: colorMark('highlight', 'background-color'),
  font_size: {
    attrs: { size: {} },
    toDOM: (mark) => ['span', { style: 'font-size:' + mark.attrs.size + 'pt' }, 0],
  },
  font: {
    attrs: { family: {} },
    toDOM: (mark) => ['span', { style: "font-family:'" + String(mark.attrs.family).replace(/['";]/g, '') + "'" }, 0],
  },
};

export const schema = new Schema({ nodes, marks });
