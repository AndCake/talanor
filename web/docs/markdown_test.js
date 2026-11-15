// Run with: deno test web/  (after `go -C tools/jsbuild run . fetch`)
import { assertEquals } from './testutil.js';
import { markdownToYDoc, yDocToMarkdown } from './editor.js';

const samples = [
  '# Title\n\nSome *emphasis*, **strong** and `code`.\n',
  '* one\n\n* two\n\n  * nested\n',
  '1. first\n2. second\n',
  '> quoted\n> text\n',
  '```\ncode block\n```\n',
  'A [link](https://example.com) here.\n\n---\n\nEnd\n',
];

Deno.test('markdown survives the round trip through Yjs', () => {
  for (const md of samples) {
    const once = yDocToMarkdown(markdownToYDoc(md));
    const twice = yDocToMarkdown(markdownToYDoc(once));
    assertEquals(twice, once, 'stable after one round trip');
  }
  assertEquals(yDocToMarkdown(markdownToYDoc('# Title\n\nHello\n')), '# Title\n\nHello\n');
});

Deno.test('empty file gives an empty document', () => {
  assertEquals(yDocToMarkdown(markdownToYDoc('')).trim(), '');
});
