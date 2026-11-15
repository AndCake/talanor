// The editor mounted in a DOM (happy-dom): typing must end up in the shared
// document and stay in the editor, and the toolbar must work.
import { Window } from 'happy-dom';
import { assertEquals } from './testutil.js';

const win = new Window({ url: 'http://localhost/' });
for (const k of ['window', 'document', 'navigator', 'getSelection', 'MutationObserver', 'Node', 'Element',
  'HTMLElement', 'Text', 'DocumentFragment', 'KeyboardEvent', 'MouseEvent', 'Event', 'Option', 'requestAnimationFrame']) {
  try {
    globalThis[k] = k === 'getSelection' ? win.getSelection.bind(win) : win[k];
  } catch { /* read-only global */ }
}

const { createView, markdownToYDoc, yDocToMarkdown } = await import('./editor.js');

function setup(md, canWrite = true) {
  const ydoc = markdownToYDoc(md);
  const host = document.createElement('div');
  const bar = document.createElement('div');
  document.body.append(bar, host);
  const view = createView(host, ydoc, null, { canWrite, toolbar: canWrite ? bar : null });
  return { ydoc, view, host, bar };
}

Deno.test('typing reaches the shared document and stays', async () => {
  const { ydoc, view } = setup('# Notes\n\nHello\n');
  const end = view.state.doc.content.size - 1;
  view.dispatch(view.state.tr.insertText(' world', end));
  await new Promise((r) => setTimeout(r, 20));
  assertEquals(view.state.doc.textContent, 'NotesHello world');
  assertEquals(yDocToMarkdown(ydoc), '# Notes\n\nHello world\n');
  view.destroy();
});

Deno.test('remote changes show up in the editor', async () => {
  const { ydoc, view } = setup('Hello\n');
  const other = markdownToYDoc('');
  const Y = await import('yjs');
  Y.applyUpdate(other, Y.encodeStateAsUpdate(ydoc));
  const p = new Y.XmlElement('paragraph');
  p.insert(0, [new Y.XmlText('From someone else')]);
  other.getXmlFragment('prosemirror').push([p]);
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(other, Y.encodeStateVector(ydoc)));
  await new Promise((r) => setTimeout(r, 20));
  assertEquals(view.state.doc.textContent, 'HelloFrom someone else');
  view.destroy();
});

Deno.test('toolbar is built and formats text', async () => {
  const { ydoc, view, bar } = setup('Hello\n');
  const buttons = bar.querySelectorAll('button');
  if (buttons.length < 10) throw new Error('toolbar has ' + buttons.length + ' buttons');
  const { TextSelection } = await import('prosemirror-state');
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1, 6)));
  bar.querySelector('button[title^="Bold"]').click();
  assertEquals(yDocToMarkdown(ydoc), '**Hello**\n');
  view.destroy();
});

Deno.test('read only: no toolbar, not editable', () => {
  const { view, bar } = setup('Hello\n', false);
  assertEquals(bar.children.length, 0);
  assertEquals(view.editable, false);
  view.destroy();
});
