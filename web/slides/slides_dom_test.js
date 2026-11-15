// The slide editor mounted in a DOM (happy-dom) with a fake connection.
import { Window } from 'happy-dom';
import { assertEquals } from '../docs/testutil.js';

const win = new Window({ url: 'http://localhost/' });
for (const k of ['window', 'document', 'navigator', 'getSelection', 'MutationObserver', 'Node', 'Element', 'HTMLElement', 'Text', 'DocumentFragment', 'KeyboardEvent', 'MouseEvent', 'Event']) {
  try {
    globalThis[k] = k === 'getSelection' ? win.getSelection.bind(win) : win[k];
  } catch { /* read only */ }
}
globalThis.requestAnimationFrame = (f) => setTimeout(f, 0);
globalThis.innerWidth = 1400;
globalThis.innerHeight = 900;
globalThis.confirm = () => true;

const { Awareness } = await import('y-protocols/awareness');
const { App, presentationToYDoc, yDocToPresentation } = await import('./main.js');
const model = await import('./model.js');

const PRES = {
  width: 1280, height: 720, font: 'Arial',
  slides: [
    { id: 'a', background: { color: '#102030' }, notes: 'Hello notes', elements: [
      { id: 't1', type: 'text', x: 100, y: 80, w: 600, h: 120, valign: 'middle', fill: '#ffeecc',
        text: { type: 'doc', content: [{ type: 'paragraph', attrs: { align: 'center', level: 0, list: null }, content: [{ type: 'text', text: 'Title', marks: [{ type: 'font_size', attrs: { size: 44 } }] }] }] } },
      { id: 'p1', type: 'image', x: 800, y: 200, w: 200, h: 100, rot: 10, src: 'media:abc', alt: 'pic', crop: { l: 0.5, t: 0, r: 0, b: 0 } },
    ] },
    { id: 'b', elements: [] },
  ],
};

const BODY = `<div id="ed-app"><span id="ed-status"></span><div id="ed-banner"></div><div id="ed-peers"></div>
<div id="sl-notice" hidden></div><div id="sl-toolbar"></div><div class="sl-main"><nav id="sl-sorter"></nav>
<div class="sl-center"><div id="sl-stage"><div id="sl-canvas"></div></div><textarea id="sl-notes"></textarea></div></div></div>`;

function mount(pres = PRES, canWrite = true, notice) {
  document.body.innerHTML = BODY;
  const doc = presentationToYDoc(JSON.stringify(pres));
  const posts = [];
  const collab = { doc, awareness: new Awareness(doc), post: async (n, b) => (posts.push([n, b]), { ok: true, data: { url: '/x' } }) };
  const ctx = { imageURL: (s) => '/img/' + s, upload: async () => ({ src: 'media:up', width: 2000, height: 1000 }), fromFiles: () => {} };
  const app = new App(document.getElementById('ed-app'), collab, { canWrite, name: 'Deck.pptx', notice }, ctx);
  return { app, doc, posts };
}

const tick = () => new Promise((r) => setTimeout(r, 5));
// JSON with sorted keys, to compare structures regardless of key order.
const strip = (v) => JSON.stringify(v, (k, x) => (x && typeof x === 'object' && !Array.isArray(x) ? Object.fromEntries(Object.entries(x).sort((a, b) => (a[0] < b[0] ? -1 : 1))) : x));

Deno.test('model round trip through Yjs', () => {
  const doc = presentationToYDoc(JSON.stringify(PRES));
  const out = yDocToPresentation(doc);
  // Elements come back with z order and all properties.
  const want = JSON.parse(JSON.stringify(PRES));
  assertEquals(out.slides.map((s) => s.id), ['a', 'b']);
  assertEquals(out.slides[0].notes, 'Hello notes');
  assertEquals(out.slides[0].background, { color: '#102030' });
  const t = out.slides[0].elements[0], p = out.slides[0].elements[1];
  assertEquals([t.id, t.x, t.y, t.w, t.h, t.fill, t.valign], ['t1', 100, 80, 600, 120, '#ffeecc', 'middle']);
  assertEquals(strip(t.text), strip(want.slides[0].elements[0].text));
  assertEquals([p.src, p.crop.l, p.rot, p.alt], ['media:abc', 0.5, 10, 'pic']);
});

Deno.test('renders the slide, sorter and notes', () => {
  const { app } = mount();
  const els = document.querySelectorAll('#sl-canvas > .sl-el');
  assertEquals(els.length, 2);
  const text = els[0];
  assertEquals([text.style.left, text.style.top, text.style.width], ['100px', '80px', '600px']);
  assertEquals(text.textContent, 'Title');
  const img = els[1].querySelector('img');
  // Half the width is cropped away on the left: the full picture is 400 px, shifted by 200.
  assertEquals([img.style.width, img.style.left, img.getAttribute('src')], ['400px', '-200px', '/img/media:abc']);
  assertEquals(els[1].style.transform, 'rotate(10deg)');
  assertEquals(document.querySelectorAll('.sl-thumb').length, 2);
  assertEquals(document.getElementById('sl-notes').value, 'Hello notes');
  assertEquals(document.getElementById('sl-canvas').style.backgroundColor, '#102030');
  app.show('b');
  assertEquals(document.querySelectorAll('#sl-canvas > .sl-el').length, 0);
});

Deno.test('add, edit and format a text box', async () => {
  const { app, doc } = mount();
  document.querySelector('button[title="Text box"]').click();
  const view = app.editing.view;
  // The placeholder text is selected: typing replaces it.
  view.dispatch(view.state.tr.insertText('Hello'));
  const { TextSelection } = await import('prosemirror-state');
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1, 6)));
  document.querySelector('button[title^="Bold"]').click();
  app.stopEdit();
  const els = model.elements(doc, 'a');
  const added = els[els.length - 1].map;
  const json = JSON.stringify(model.textNode(added.get('text')).toJSON());
  if (!json.includes('"text":"Hello"') || !json.includes('"strong"') || !json.includes('"size":24')) throw new Error(json);
  assertEquals(document.querySelector(`.sl-el[data-id="${els[els.length - 1].id}"]`).textContent, 'Hello');
});

Deno.test('drag to move and resize, undo', async () => {
  const { app, doc } = mount();
  app.select('t1');
  const fire = (type, x, y, shift) => window.dispatchEvent(Object.assign(new MouseEvent(type, { clientX: x, clientY: y, shiftKey: !!shift })));
  // Move by (50, 20) at scale 1.
  app.scale = 1;
  app.startTransform({ clientX: 0, clientY: 0, preventDefault() {} }, 'move');
  fire('pointermove', 50, 20);
  fire('pointerup', 50, 20);
  const m = model.elementsMap(doc, 'a').get('t1');
  assertEquals([m.get('x'), m.get('y')], [150, 100]);
  // Resize from the bottom-right corner.
  app.startTransform({ clientX: 0, clientY: 0, preventDefault() {} }, 'se');
  fire('pointermove', 100, 30);
  fire('pointerup', 100, 30);
  assertEquals([m.get('w'), m.get('h')], [700, 150]);
  // Pictures keep their proportions.
  app.select('p1');
  app.startTransform({ clientX: 0, clientY: 0, preventDefault() {} }, 'se');
  fire('pointermove', 200, 10);
  fire('pointerup', 200, 10);
  const p = model.elementsMap(doc, 'a').get('p1');
  assertEquals(p.get('w') / p.get('h'), 2);
  app.undo.undo();
  app.undo.undo();
  app.undo.undo();
  assertEquals([m.get('x'), m.get('w'), p.get('w')], [100, 600, 200]);
});

Deno.test('slides: add, duplicate, reorder, delete; pictures and order', async () => {
  const { app, doc } = mount();
  app.addSlide('content');
  assertEquals(model.slideIds(doc).length, 3);
  assertEquals(model.slideIds(doc)[1], app.current);
  assertEquals(model.elements(doc, app.current).length, 2);
  app.duplicate();
  assertEquals(model.slideIds(doc).length, 4);
  const dup = app.current;
  model.moveSlide(doc, dup, 0);
  assertEquals(model.slideIds(doc)[0], dup);
  app.removeSlide();
  assertEquals(model.slideIds(doc).length, 3);
  // Upload: wide picture is scaled to fit 60% of the slide and centred.
  app.show('a');
  await app.uploadPicture({ type: 'image/png', name: 'wide.png' });
  const pic = model.elements(doc, 'a').at(-1).map;
  assertEquals([pic.get('w'), pic.get('h'), pic.get('x'), pic.get('alt')], [768, 384, 256, 'wide']);
  // Send the new picture to the back.
  app.order(false);
  assertEquals(model.elements(doc, 'a')[0].map, pic);
  app.deleteSelected();
  assertEquals(model.elements(doc, 'a').length, 2);
});

Deno.test('read only with notice: no editing tools, copy offered', async () => {
  const { posts } = mount(PRES, false, 'This presentation contains animations.');
  assertEquals(document.querySelectorAll('button[title="Text box"]').length, 0);
  assertEquals(document.querySelectorAll('button[title="Present (F5)"]').length, 1);
  document.querySelector('#sl-notice button').click();
  await tick();
  assertEquals(posts[0][0], 'saveas');
  assertEquals(posts[0][1].name, 'Deck (editable).pptx');
  assertEquals(JSON.parse(posts[0][1].content).slides.length, 2);
});
