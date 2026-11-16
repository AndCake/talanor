// A small Markdown subset for chat messages. Everything is escaped first;
// only the HTML produced here reaches the page.
//
//   **bold**  *italic* _italic_  ~~strike~~  `code`  ```code block```
//   > quote   - list   1. list   [text](https://…)   https://…   @user

const ESC = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };
export const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ESC[c]);

const INLINE = new RegExp([
  '(`[^`\\n]+`)',                                             // 1 code
  '\\[([^\\]\\n]{1,200})\\]\\((https?:\\/\\/[^\\s)]+)\\)',      // 2,3 link
  '(https?:\\/\\/[^\\s<>"]*[^\\s<>".,:;\'!?)\\]])',            // 4 bare URL
  '\\*\\*([^*\\n]+?)\\*\\*',                                   // 5 bold
  '__([^_\\n]+?)__',                                         // 6 bold
  '~~([^~\\n]+?)~~',                                         // 7 strike
  '(?<![\\w*])\\*(?!\\s)([^*\\n]+?)\\*(?![\\w*])',            // 8 italic
  '(?<![\\w_])_(?!\\s)([^_\\n]+?)_(?![\\w_])',                // 9 italic
  '(?<![\\w@])@([a-zA-Z0-9_.@-]{1,64})',                     // 10 mention
].join('|'), 'g');

function link(url, text) {
  return `<a href="${esc(url)}" target="_blank" rel="noopener noreferrer nofollow">${text}</a>`;
}

/**
 * inline renders one line of text.
 * @param {string} s
 * @param {{users: Map<string, any>, me: string}} ctx users by lower-case user name
 */
export function inline(s, ctx) {
  let out = '', last = 0;
  const re = new RegExp(INLINE); // own lastIndex: inline() recurses
  for (let m; (m = re.exec(s));) {
    out += esc(s.slice(last, m.index));
    last = re.lastIndex;
    if (m[1]) out += `<code>${esc(m[1].slice(1, -1))}</code>`;
    else if (m[2]) out += link(m[3], inline(m[2], ctx));
    else if (m[4]) out += link(m[4], esc(m[4]));
    else if (m[5] || m[6]) out += `<strong>${inline(m[5] || m[6], ctx)}</strong>`;
    else if (m[7]) out += `<del>${inline(m[7], ctx)}</del>`;
    else if (m[8] || m[9]) out += `<em>${inline(m[8] || m[9], ctx)}</em>`;
    else if (m[10]) {
      let name = m[10].replace(/[.-]+$/, '');
      const rest = m[10].slice(name.length);
      const u = ctx && ctx.users.get(name.toLowerCase());
      if (u) {
        const me = ctx.me && name.toLowerCase() === ctx.me.toLowerCase();
        out += `<span class="mention${me ? ' me' : ''}" title="${esc(u.name)}">@${esc(name)}</span>${esc(rest)}`;
      } else {
        out += esc(m[0]);
      }
    }
  }
  return out + esc(s.slice(last));
}

const EMOJI_ONLY = /^(?:\p{Extended_Pictographic}(?:️|‍\p{Extended_Pictographic}|\p{Emoji_Modifier})*\s*){1,3}$/u;

/** render turns a message into HTML. */
export function render(text, ctx) {
  const t = String(text);
  if (EMOJI_ONLY.test(t.trim())) return `<p class="big">${esc(t.trim())}</p>`;
  let html = '';
  const lines = t.split('\n');
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (/^```/.test(line)) {
      const code = [];
      i++;
      while (i < lines.length && !/^```\s*$/.test(lines[i])) code.push(lines[i++]);
      i++; // closing fence (or end)
      html += `<pre><code>${esc(code.join('\n'))}</code></pre>`;
      continue;
    }
    if (/^>\s?/.test(line)) {
      const q = [];
      while (i < lines.length && /^>\s?/.test(lines[i])) q.push(lines[i++].replace(/^>\s?/, ''));
      html += `<blockquote>${q.map((l) => inline(l, ctx)).join('<br>')}</blockquote>`;
      continue;
    }
    if (/^\s*[-*]\s+\S/.test(line)) {
      const items = [];
      while (i < lines.length && /^\s*[-*]\s+\S/.test(lines[i])) items.push(lines[i++].replace(/^\s*[-*]\s+/, ''));
      html += `<ul>${items.map((l) => `<li>${inline(l, ctx)}</li>`).join('')}</ul>`;
      continue;
    }
    if (/^\s*\d{1,3}[.)]\s+\S/.test(line)) {
      const items = [];
      const start = parseInt(line, 10);
      while (i < lines.length && /^\s*\d{1,3}[.)]\s+\S/.test(lines[i])) items.push(lines[i++].replace(/^\s*\d{1,3}[.)]\s+/, ''));
      html += `<ol${start !== 1 ? ` start="${start}"` : ''}>${items.map((l) => `<li>${inline(l, ctx)}</li>`).join('')}</ol>`;
      continue;
    }
    const para = [];
    while (i < lines.length && !/^(```|>\s?|\s*[-*]\s+\S|\s*\d{1,3}[.)]\s+\S)/.test(lines[i])) para.push(lines[i++]);
    // Keep empty lines as spacing inside the paragraph, but drop leading/trailing ones.
    while (para.length && !para[0].trim()) para.shift();
    while (para.length && !para[para.length - 1].trim()) para.pop();
    if (para.length) html += `<p>${para.map((l) => inline(l, ctx)).join('<br>')}</p>`;
  }
  return html;
}

/** mentionsMe tells whether a message mentions the user name. */
export function mentionsMe(text, me) {
  if (!me) return false;
  const re = /(?<![\w@])@([a-zA-Z0-9_.@-]{1,64})/g;
  for (let m; (m = re.exec(text));) {
    if (m[1].replace(/[.-]+$/, '').toLowerCase() === me.toLowerCase()) return true;
  }
  return false;
}
