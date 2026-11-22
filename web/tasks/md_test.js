// Card comment Markdown (internal/server/webassets/tasks/md.mjs).
// Run with: cd web && deno test --no-check --allow-env
import { assertEquals } from '../docs/testutil.js';
import { render } from '../../internal/server/webassets/tasks/md.mjs';

const ctx = { users: new Map([['bob', { name: 'Bob' }]]), me: 'alice' };

Deno.test('comment headings', () => {
  assertEquals(render('# Plan\ntext', ctx), '<h4>Plan</h4><p>text</p>');
  assertEquals(render('### Step **one** ###', ctx), '<h6>Step <strong>one</strong></h6>');
  assertEquals(render('#hashtag', ctx), '<p>#hashtag</p>');
  assertEquals(render('# <script>', ctx), '<h4>&lt;script&gt;</h4>');
});

Deno.test('comment blocks and mentions', () => {
  assertEquals(render('Done, @bob\n- a\n- b', ctx),
    '<p>Done, <span class="mention" title="Bob">@bob</span></p><ul><li>a</li><li>b</li></ul>');
  assertEquals(render('@carol', ctx), '<p>@carol</p>');
  assertEquals(render('<img src=x onerror=alert(1)>', ctx), '<p>&lt;img src=x onerror=alert(1)&gt;</p>');
});
