// The spreadsheet editor mounted in a DOM (happy-dom) with a fake connection.
import { Window } from 'happy-dom';
import { assertEquals } from '../docs/testutil.js';

const win = new Window({ url: 'http://localhost/' });
for (const k of ['window', 'document', 'navigator', 'MutationObserver', 'Node', 'Element', 'HTMLElement', 'KeyboardEvent', 'MouseEvent', 'Event']) {
  try {
    globalThis[k] = win[k];
  } catch { /* read only */ }
}
globalThis.requestAnimationFrame = (f) => setTimeout(f, 0);
globalThis.innerWidth = 1200;
globalThis.innerHeight = 800;

const Y = await import('yjs');
const { Awareness } = await import('y-protocols/awareness');
const { modelToYDoc, yDocToModel } = await import('./book.js');
const main = await import('./main.js');

const BODY = `<div id="ed-app"><span id="ed-status"></span><div id="ed-banner"></div><div id="ed-peers"></div>
<div id="sh-notice" hidden></div><div id="sh-tools"></div>
<div class="sh-bar"><input id="sh-addr"><input id="sh-formula"><datalist id="sh-functions"></datalist></div>
<div class="sh-scroll" tabindex="0"><div class="sh-wrap"><table class="sh-grid"></table><div class="sh-sel"></div><div class="sh-active"></div><div class="sh-peers"></div><textarea class="sh-input" hidden></textarea></div></div>
<div id="sh-tabs"></div><div class="sh-menu" hidden></div></div>`;

function mount(model, canWrite = true, notice) {
  document.body.innerHTML = BODY;
  const doc = modelToYDoc(model);
  const posts = [];
  const collab = { doc, awareness: new Awareness(doc), post: async (n, b) => (posts.push([n, b]), { ok: true, data: { url: '/x' } }) };
  const app = new main.App(document.getElementById('ed-app'), collab, { canWrite, name: 'Book.xlsx', notice });
  return { app, doc, posts, grid: () => app.grid };
}

const tick = () => new Promise((r) => setTimeout(r, 5));
const cellText = (g, r, c) => g().tds[r][c].textContent;

const MODEL = {
  sheets: [
    {
      name: 'Data',
      cells: { '0:0': 'Item', '0:1': 'Price', '1:0': 'Apples', '1:1': '1234.5', '2:1': '=B2*2', '3:0': 'Merged' },
      styles: { '0:0': { b: true, bg: '#ddeeff' }, '1:1': { nf: '#,##0.00 [$€-407]' } },
      merges: ['3:0:3:2'],
      cols: { '0': 160 },
      freezeRows: 1,
    },
    { name: 'Summary', cells: { '0:0': '=SUM(Data!B2:B3)', '1:0': '=FOO(1)' }, values: { '1:0': 42 } },
  ],
};

Deno.test('renders values, formats, styles, merges and tabs', async () => {
  const { app, grid } = mount(MODEL);
  await tick();
  assertEquals(cellText(grid, 1, 1), '1,234.50 €');
  assertEquals(cellText(grid, 2, 1), '2469');
  const head = grid().tds[0][0];
  if (!/font-weight:\s*700/.test(head.style.cssText) || !/background/.test(head.style.cssText)) throw new Error('style: ' + head.style.cssText);
  assertEquals(grid().tds[3][0].colSpan, 3);
  assertEquals(grid().tds[3][1].hidden, true);
  const tabs = [...document.querySelectorAll('.sh-tab')].map((t) => t.textContent);
  assertEquals(tabs, ['Data', 'Summary', '+']);
  // Other sheet: cross-sheet formula and the file's cached value for an unknown function.
  app.show(app.doc.getArray('sheets').get(1).get('id'));
  await tick();
  assertEquals(cellText(grid, 0, 0), '3703.5');
  assertEquals(cellText(grid, 1, 0), '42');
});

Deno.test('editing, formatting and inserting rows', async () => {
  const { app, doc, grid } = mount(MODEL);
  const cells = () => doc.getMap('cells/s1');
  const styles = () => doc.getMap('styles/s1');
  grid().select(5, 0);
  grid().startEdit('2026-11-15');
  grid().commit(1, 0);
  assertEquals(cells().get('5:0'), '46341');
  assertEquals(styles().get('5:0').nf, 'yyyy-mm-dd');
  await tick();
  assertEquals(cellText(grid, 5, 0), '2026-11-15');
  // Toolbar: bold on the selected cell.
  grid().select(1, 0);
  document.querySelector('button[title^="Bold"]').click();
  assertEquals(styles().get('1:0').b, true);
  // Insert a row above row 2: the formula and the merge move along.
  grid().shift('r', 1, 1);
  assertEquals(cells().get('3:1'), '=B3*2');
  assertEquals(cells().get('2:1'), '1234.5');
  assertEquals(doc.getMap('merges/s1').get('4:0'), '4:2');
  const summary = doc.getMap('cells/s2');
  assertEquals(summary.get('0:0'), '=SUM(Data!B3:B4)');
  // Undo brings the row back.
  app.undo.undo();
  assertEquals(cells().get('2:1'), '=B2*2');
});

Deno.test('model for saving keeps everything', async () => {
  const { doc, grid } = mount(MODEL);
  await tick();
  grid().select(0, 1);
  grid().setStyle({ i: true });
  const m = yDocToModel(doc);
  assertEquals(m.sheets.map((s) => s.name), ['Data', 'Summary']);
  assertEquals(m.sheets[0].values['2:1'], 2469);
  assertEquals(m.sheets[0].styles['0:1'], { i: true });
  assertEquals(m.sheets[0].merges, ['3:0:3:2']);
  assertEquals(m.sheets[0].cols, { '0': 160 });
  assertEquals(m.sheets[0].freezeRows, 1);
  assertEquals(m.sheets[1].values['0:0'], 3703.5);
});

Deno.test('read only file with a notice offers an editable copy', async () => {
  const { posts } = mount(MODEL, false, 'This file contains charts.');
  const box = document.getElementById('sh-notice');
  assertEquals(box.hidden, false);
  box.querySelector('button').click();
  await tick();
  assertEquals(posts[0][0], 'saveas');
  assertEquals(posts[0][1].name, 'Book (editable).xlsx');
  assertEquals(document.querySelectorAll('button[title^="Bold"]').length, 0);
});
