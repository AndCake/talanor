// Run with: deno test web/
import { assertEquals } from '../docs/testutil.js';
import { parseMarkdown } from '../docs/editor.js';
import { splitSlides, notesText } from './main.js';

Deno.test('slides are split at horizontal lines, notes after "Note:"', () => {
  const doc = parseMarkdown('# Title\n\nby me\n\n---\n\n## Two\n\n* a\n\nNote: say hello\n\nand smile\n\n---\n');
  const s = splitSlides(doc);
  assertEquals(s.length, 3);
  assertEquals(s[0].nodes.map((n) => n.type.name), ['heading', 'paragraph']);
  assertEquals(s[1].nodes.map((n) => n.type.name), ['heading', 'bullet_list']);
  assertEquals(notesText(s[1]), 'say hello\n\nand smile');
  assertEquals(s[2].nodes.length, 0);
  // Positions cover the slide's content.
  assertEquals(doc.slice(s[1].from, s[1].to).content.firstChild.textContent, 'Two');
});
