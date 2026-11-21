import { assertEquals } from '../docs/testutil.js';
import { seedBoard, serializeBoard } from './main.js';

Deno.test('boards: a file survives seeding and saving unchanged', () => {
  const src = {
    type: 'excalidraw', version: 2, source: 'https://excalidraw.com',
    elements: [
      { id: 'b', type: 'rectangle', x: 1, y: 2, width: 3, height: 4, customData: { keep: true } },
      { id: 'a', type: 'frame', x: 0, y: 0, width: 10, height: 10, name: 'Frame' },
      { id: 'c', type: 'freedraw', x: 5, y: 5, points: [[0, 0], [1, 1]], width: 1, height: 1 },
    ],
    appState: { viewBackgroundColor: '#fafafa', gridSize: 20 },
    files: { f1: { mimeType: 'image/png', id: 'f1', dataURL: 'data:image/png;base64,AAAA' } },
    libraryItems: [],
  };
  const doc = seedBoard(JSON.stringify(src));
  const out = JSON.parse(serializeBoard(doc));
  assertEquals(out, src);
});

Deno.test('boards: empty and broken files give an empty board', () => {
  for (const content of ['', '{broken']) {
    const out = JSON.parse(serializeBoard(seedBoard(content)));
    assertEquals(out.type, 'excalidraw');
    assertEquals(out.elements, []);
  }
});
