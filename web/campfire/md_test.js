// Chat message Markdown (internal/modules/campfire/assets/md.mjs).
// Run with: cd web && deno test --no-check --allow-env
import { assertEquals } from '../docs/testutil.js';
import { render, inline, mentionsMe } from '../../internal/modules/campfire/assets/md.mjs';

const users = new Map([['alice', { name: 'Alice A' }], ['bob.b', { name: 'Bob' }]]);
const ctx = { users, me: 'alice' };

Deno.test('escapes HTML everywhere', () => {
  assertEquals(render('<img src=x onerror=alert(1)>', ctx), '<p>&lt;img src=x onerror=alert(1)&gt;</p>');
  assertEquals(render('**<b>x</b>**', ctx), '<p><strong>&lt;b&gt;x&lt;/b&gt;</strong></p>');
  assertEquals(render('```\n<script>\n```', ctx), '<pre><code>&lt;script&gt;</code></pre>');
  assertEquals(inline('[x](javascript:alert(1))', ctx), '[x](javascript:alert(1))');
  assertEquals(inline('[a"b](https://e.com/?q="x")', ctx),
    '<a href="https://e.com/?q=&quot;x&quot;" target="_blank" rel="noopener noreferrer nofollow">a&quot;b</a>');
});

Deno.test('inline formatting', () => {
  assertEquals(inline('**b** *i* _i_ ~~s~~ `c*d*`', ctx), '<strong>b</strong> <em>i</em> <em>i</em> <del>s</del> <code>c*d*</code>');
  assertEquals(inline('snake_case_name and 2*3*4', ctx), 'snake_case_name and 2*3*4');
  assertEquals(inline('see https://example.com/a?b=1&c=2.', ctx),
    'see <a href="https://example.com/a?b=1&amp;c=2" target="_blank" rel="noopener noreferrer nofollow">https://example.com/a?b=1&amp;c=2</a>.');
});

Deno.test('mentions', () => {
  assertEquals(inline('hi @alice.', ctx), 'hi <span class="mention me" title="Alice A">@alice</span>.');
  assertEquals(inline('@Bob.B!', ctx), '<span class="mention" title="Bob">@Bob.B</span>!');
  assertEquals(inline('mail me@alice.com or @nobody', ctx), 'mail me@alice.com or @nobody');
  assertEquals(mentionsMe('thanks @Alice', 'alice'), true);
  assertEquals(mentionsMe('thanks @alicex', 'alice'), false);
  assertEquals(mentionsMe('x@alice', 'alice'), false);
});

Deno.test('blocks', () => {
  assertEquals(render('one\ntwo\n\n- a\n- b\n> q\n1. x', ctx),
    '<p>one<br>two</p><ul><li>a</li><li>b</li></ul><blockquote>q</blockquote><ol><li>x</li></ol>');
  assertEquals(render('3. c\n4. d', ctx), '<ol start="3"><li>c</li><li>d</li></ol>');
  assertEquals(render('🔥🔥', ctx), '<p class="big">🔥🔥</p>');
  assertEquals(render('🔥 ok', ctx), '<p>🔥 ok</p>');
});
