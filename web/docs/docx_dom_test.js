// The editor in .docx mode, mounted in a DOM (happy-dom).
import { Window } from 'happy-dom';
import { assertEquals } from './testutil.js';

const win = new Window({ url: 'http://localhost/' });
for (const k of ['window', 'document', 'navigator', 'getSelection', 'MutationObserver', 'Node', 'Element', 'HTMLElement', 'Text', 'DocumentFragment', 'KeyboardEvent', 'MouseEvent', 'Event']) {
  try {
    globalThis[k] = k === 'getSelection' ? win.getSelection.bind(win) : win[k];
  } catch { /* read only */ }
}
globalThis.innerWidth = 1200;
globalThis.innerHeight = 800;

const { createView, docxToYDoc, yDocToDocx, imageLayout, markdownToYDoc } = await import('./editor.js');

const DOC = {
  page: { width: 11906, height: 16838, margins: [1418, 1418, 1134, 1418], font: 'Arial', fontSize: 12 },
  doc: { type: 'doc', content: [
    { type: 'heading', attrs: { level: 1, align: 'center' }, content: [{ type: 'text', text: 'Report' }] },
    { type: 'paragraph', content: [
      { type: 'text', text: 'red', marks: [{ type: 'color', attrs: { color: '#c00000' } }] },
      { type: 'text', text: ' big', marks: [{ type: 'font_size', attrs: { size: 18 } }] },
      { type: 'image', attrs: { src: 'media:abc', alt: 'pic', title: null, width: 120, height: 60, crop: { l: 0.25, t: 0, r: 0.25, b: 0.5 } } },
    ] },
    { type: 'table', content: [
      { type: 'table_row', content: [{ type: 'table_header', attrs: { colspan: 2, rowspan: 1, colwidth: [100, 200], background: '#ddeeff' }, content: [{ type: 'paragraph', content: [{ type: 'text', text: 'H' }] }] }] },
      { type: 'table_row', content: [
        { type: 'table_cell', attrs: { colspan: 1, rowspan: 1, colwidth: [100], background: null }, content: [{ type: 'paragraph', content: [{ type: 'text', text: 'a' }] }] },
        { type: 'table_cell', attrs: { colspan: 1, rowspan: 1, colwidth: [200], background: null }, content: [{ type: 'paragraph', content: [{ type: 'text', text: 'b' }] }] },
      ] },
    ] },
    { type: 'page_break' },
    { type: 'paragraph' },
  ] },
};

function setup(content, format = 'docx', canWrite = true) {
  document.body.innerHTML = '';
  const ydoc = format === 'docx' ? docxToYDoc(JSON.stringify(content)) : markdownToYDoc(content);
  const host = document.createElement('div');
  const bar = document.createElement('div');
  document.body.append(bar, host);
  const view = createView(host, ydoc, null, {
    canWrite, toolbar: canWrite ? bar : null, format,
    images: { url: (src) => '/img/' + src, upload: async () => ({ src: 'media:new', width: 2000, height: 1000 }), fromFiles: () => {} },
    maxWidth: () => 600,
  });
  return { ydoc, view, bar, host };
}

const norm = (j) => JSON.stringify(j, Object.keys(j).sort ? undefined : undefined);

Deno.test('docx model survives the editor and Yjs unchanged', () => {
  const { ydoc, view } = setup(DOC);
  const out = JSON.parse(yDocToDocx(ydoc, view.state.doc));
  assertEquals(out.page, DOC.page);
  // Compare through ProseMirror's own JSON (fills default attrs).
  const again = JSON.parse(yDocToDocx(docxToYDoc(JSON.stringify(out))));
  assertEquals(norm(again.doc), norm(out.doc));
  const s = JSON.stringify(out.doc);
  for (const want of ['"crop":{"l":0.25,"t":0,"r":0.25,"b":0.5}', '"colwidth":[100,200]', '"background":"#ddeeff"', '"align":"center"', '"type":"page_break"', '"size":18', '"color":"#c00000"']) {
    if (!s.includes(want)) throw new Error('missing ' + want + ' in ' + s);
  }
  view.destroy();
});

Deno.test('pictures show the cropped part at the stored size', () => {
  const { host, view } = setup(DOC);
  const box = host.querySelector('.dc-img');
  const img = box.querySelector('img');
  assertEquals([box.style.width, box.style.height], ['120px', '60px']);
  // 50% of the width is visible -> the full picture is 240 px wide, shifted left by 25%.
  assertEquals([img.style.width, img.style.height, img.style.left, img.style.top], ['240px', '120px', '-60px', '0px']);
  assertEquals(img.getAttribute('src'), '/img/media:abc');
  assertEquals(imageLayout({ width: 100, height: 50, crop: null }), { w: 100, h: 50, iw: 100, ih: 50, left: -0, top: -0 });
  view.destroy();
});

Deno.test('docx toolbar: alignment, underline, size, table, picture', async () => {
  const { view, bar } = setup(DOC);
  const { TextSelection } = await import('prosemirror-state');
  // Select "red" in the second paragraph.
  let start = 0;
  view.state.doc.descendants((n, pos) => {
    if (n.isText && n.text === 'red') start = pos;
  });
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, start, start + 3)));
  bar.querySelector('button[title^="Underline"]').click();
  bar.querySelector('button[title="Align right"]').click();
  const size = bar.querySelector('select[title="Font size"]');
  size.value = '24';
  size.dispatchEvent(new Event('change'));
  const json = JSON.stringify(view.state.doc.toJSON());
  for (const want of ['"type":"underline"', '"align":"right"', '"size":24']) {
    if (!json.includes(want)) throw new Error('missing ' + want);
  }
  // Insert a table at the end through the table menu.
  view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
  bar.querySelector('button[title="Table"]').click();
  const item = [...document.querySelectorAll('.dc-menu button')].find((b) => b.textContent.startsWith('Insert table'));
  item.click();
  let tables = 0;
  view.state.doc.descendants((n) => {
    if (n.type.name === 'table') tables++;
  });
  assertEquals(tables, 2);
  // An uploaded picture wider than the page is scaled down to fit.
  await view.talanor.uploadFiles([{ type: 'image/png', name: 'wide.png' }]);
  let pic;
  view.state.doc.descendants((n) => {
    if (n.type.name === 'image' && n.attrs.src === 'media:new') pic = n.attrs;
  });
  assertEquals([pic.width, pic.height, pic.alt], [600, 300, 'wide']);
  view.destroy();
});

Deno.test('markdown mode has a simple toolbar', () => {
  const { bar, view } = setup('# Hi\n', 'md');
  assertEquals(bar.querySelectorAll('button[title^="Underline"]').length, 0);
  assertEquals(bar.querySelectorAll('button[title="Table"]').length, 0);
  assertEquals(bar.querySelectorAll('button[title^="Bold"]').length, 1);
  view.destroy();
});
