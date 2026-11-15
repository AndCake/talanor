// Excel number format codes ("#,##0.00", "0%", "yyyy-mm-dd", "[Red]…") for
// display. Supports the common cases: decimals, thousands separators,
// percent, scientific, literal text and currency symbols, colours,
// sections for negative numbers / zero / text, dates and times.

const cache = new Map();

// Splits a code into sections at ";" outside quotes and brackets.
function sections(code) {
  const out = [];
  let cur = '', q = false, br = false;
  for (let i = 0; i < code.length; i++) {
    const ch = code[i];
    if (ch === '\\' && i + 1 < code.length) {
      cur += ch + code[++i];
      continue;
    }
    if (ch === '"') q = !q;
    else if (!q && ch === '[') br = true;
    else if (!q && ch === ']') br = false;
    if (ch === ';' && !q && !br) {
      out.push(cur);
      cur = '';
      continue;
    }
    cur += ch;
  }
  out.push(cur);
  return out;
}

const COLORS = { red: '#c00000', blue: '#0000ff', green: '#008000', black: '', white: '#ffffff', magenta: '#ff00ff', yellow: '#b8a000', cyan: '#00b0b0' };

function compile(section) {
  let color = '';
  const parts = []; // {lit} or {tok}
  let i = 0;
  const s = section;
  while (i < s.length) {
    const ch = s[i];
    if (ch === '"') {
      const j = s.indexOf('"', i + 1);
      parts.push({ lit: s.slice(i + 1, j < 0 ? s.length : j) });
      i = j < 0 ? s.length : j + 1;
    } else if (ch === '\\') {
      parts.push({ lit: s[i + 1] || '' });
      i += 2;
    } else if (ch === '[') {
      const j = s.indexOf(']', i);
      const inner = s.slice(i + 1, j < 0 ? s.length : j);
      const low = inner.toLowerCase();
      if (COLORS[low] !== undefined) color = COLORS[low];
      else if (inner[0] === '$') parts.push({ lit: inner.slice(1).split('-')[0] }); // [$€-407]
      else if (/^h+$|^m+$|^s+$/i.test(inner)) parts.push({ tok: inner.toLowerCase(), elapsed: true });
      i = j < 0 ? s.length : j + 1;
    } else if (ch === '_') {
      parts.push({ lit: ' ' }); // space as wide as the next character
      i += 2;
    } else if (ch === '*') {
      i += 2; // fill character: ignored
    } else {
      const m = /^(yyyy|yy|mmmmm|mmmm|mmm|mm|m|dddd|ddd|dd|d|hh|h|ss|s|am\/pm|a\/p|0+|#+|\?+|[.,%eE+\-]|@)/i.exec(s.slice(i));
      if (m) {
        parts.push({ tok: m[0] });
        i += m[0].length;
      } else {
        parts.push({ lit: ch });
        i++;
      }
    }
  }
  const toks = parts.filter((p) => p.tok).map((p) => p.tok.toLowerCase());
  const isDate = toks.some((t) => /^(y+|d+|h+|s+|am\/pm|a\/p)$/.test(t)) || toks.some((t) => /^m+$/.test(t)) && !toks.some((t) => /^[0#?]/.test(t));
  return { color, parts, isDate, isText: toks.includes('@') };
}

function get(code) {
  let c = cache.get(code);
  if (!c) {
    c = sections(code).map(compile);
    cache.set(code, c);
    if (cache.size > 500) cache.clear();
  }
  return c;
}

const MONTHS = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];
const DAYS = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];
const pad = (n, w) => String(n).padStart(w, '0');

/** Date of an Excel serial number (days since 1899-12-30), in UTC. */
export function serialToDate(n) {
  return new Date(Math.round((n - 25569) * 86400000));
}

export function dateToSerial(y, m, d) {
  return Date.UTC(y, m - 1, d) / 86400000 + 25569;
}

function formatDate(sec, n) {
  const d = serialToDate(n);
  const ampm = sec.parts.some((p) => p.tok && /^(am\/pm|a\/p)$/i.test(p.tok));
  let out = '';
  const ps = sec.parts;
  for (let i = 0; i < ps.length; i++) {
    const p = ps[i];
    if (p.lit !== undefined) {
      out += p.lit;
      continue;
    }
    const t = p.tok.toLowerCase();
    // "m" after hours or before seconds means minutes.
    const prevTok = ps.slice(0, i).reverse().find((x) => x.tok);
    const nextTok = ps.slice(i + 1).find((x) => x.tok && !/^[.,]$/.test(x.tok));
    const minutes = /^m{1,2}$/.test(t) && ((prevTok && /^h/i.test(prevTok.tok)) || (nextTok && /^s/i.test(nextTok.tok)));
    let h = d.getUTCHours();
    if (ampm) h = h % 12 || 12;
    switch (true) {
      case p.elapsed && t[0] === 'h': out += pad(Math.floor(n * 24), t.length); break;
      case p.elapsed && t[0] === 'm': out += pad(Math.floor(n * 1440), t.length); break;
      case p.elapsed && t[0] === 's': out += pad(Math.floor(n * 86400), t.length); break;
      case t === 'yyyy': out += d.getUTCFullYear(); break;
      case t === 'yy': out += pad(d.getUTCFullYear() % 100, 2); break;
      case minutes: out += pad(d.getUTCMinutes(), t.length); break;
      case t === 'mmmmm': out += MONTHS[d.getUTCMonth()][0]; break;
      case t === 'mmmm': out += MONTHS[d.getUTCMonth()]; break;
      case t === 'mmm': out += MONTHS[d.getUTCMonth()].slice(0, 3); break;
      case t === 'mm': out += pad(d.getUTCMonth() + 1, 2); break;
      case t === 'm': out += d.getUTCMonth() + 1; break;
      case t === 'dddd': out += DAYS[d.getUTCDay()]; break;
      case t === 'ddd': out += DAYS[d.getUTCDay()].slice(0, 3); break;
      case t === 'dd': out += pad(d.getUTCDate(), 2); break;
      case t === 'd': out += d.getUTCDate(); break;
      case t === 'hh': out += pad(h, 2); break;
      case t === 'h': out += h; break;
      case t === 'ss': out += pad(d.getUTCSeconds(), 2); break;
      case t === 's': out += d.getUTCSeconds(); break;
      case t === 'am/pm': out += d.getUTCHours() < 12 ? 'AM' : 'PM'; break;
      case t === 'a/p': out += d.getUTCHours() < 12 ? 'A' : 'P'; break;
      default: out += p.tok;
    }
  }
  return out;
}

function formatNum(sec, n, signShown) {
  const toks = sec.parts.filter((p) => p.tok);
  let pct = 0, sci = false, thousands = false, intMin = 0, dec = 0, decOpt = 0, seenDot = false;
  let afterE = false;
  for (let i = 0; i < toks.length; i++) {
    const t = toks[i].tok;
    if (t === '%') pct++;
    else if (/^e$/i.test(t)) sci = afterE = true;
    else if (afterE) continue; // exponent sign and digits
    else if (t === '.') seenDot = true;
    else if (t === ',') {
      // a comma between digit placeholders groups thousands; trailing ones scale
      const next = toks[i + 1];
      if (next && /^[0#?]/.test(next.tok)) thousands = true;
      else if (!seenDot) n /= 1000;
    } else if (/^[0#?]+$/.test(t)) {
      if (seenDot) {
        dec += t.length;
        decOpt += (t.match(/#/g) || []).length;
      } else intMin += (t.match(/[0?]/g) || []).length;
    }
  }
  n *= Math.pow(100, pct);
  const neg = n < 0;
  n = Math.abs(n);
  let numText;
  if (sci) {
    const e = n === 0 ? 0 : Math.floor(Math.log10(n));
    const mant = n / Math.pow(10, e);
    numText = mant.toFixed(dec) + 'E' + (e < 0 ? '-' : '+') + pad(Math.abs(e), 2);
  } else {
    let fixed = n.toFixed(dec);
    if (decOpt) fixed = fixed.replace(new RegExp('0{1,' + decOpt + '}$'), '').replace(/\.$/, '');
    let [int, frac] = fixed.split('.');
    if (int === '0' && intMin === 0) int = '';
    int = int.padStart(intMin, '0');
    if (thousands) int = int.replace(/\B(?=(\d{3})+(?!\d))/g, ',');
    numText = int + (frac !== undefined ? '.' + frac : '');
  }
  // Put the number where the first placeholder is, keep the literals around it.
  let out = '', placed = false;
  for (const p of sec.parts) {
    if (p.lit !== undefined) out += p.lit;
    else if (/^([0#?]+|[.,]|e|\+|-)$/i.test(p.tok)) {
      if (!placed) {
        out += numText;
        placed = true;
      }
    } else if (p.tok === '%') out += '%';
    else out += p.tok;
  }
  if (!placed) out += numText;
  return (neg && !signShown ? '-' : '') + out;
}

/**
 * Formats a value with a format code. Returns {text, color} (color is ""
 * for the default). Non-numbers are shown as they are.
 */
export function formatValue(v, code) {
  if (!code || code === 'General' || typeof v !== 'number' || !isFinite(v)) return null;
  const secs = get(code);
  let sec = secs[0], signShown = false;
  if (v < 0 && secs.length > 1 && secs[1].parts.length) {
    sec = secs[1];
    signShown = true; // the negative section shows its own sign or brackets
  } else if (v === 0 && secs.length > 2 && secs[2].parts.length) sec = secs[2];
  if (sec.isText) return null;
  try {
    const text = sec.isDate ? formatDate(sec, signShown ? -v : v) : formatNum(sec, signShown ? -v : v, false);
    return { text: signShown && !sec.isDate ? text.replace(/^-/, '') : text, color: sec.color };
  } catch {
    return null;
  }
}

/** Changes the number of decimals of a format code (for the toolbar buttons). */
export function adjustDecimals(code, delta) {
  if (!code || code === 'General') code = delta > 0 ? '0' : '0';
  return sections(code).map((sec) => {
    // Quoted text and [..] parts are not placeholders.
    const masked = sec.replace(/"[^"]*"|\[[^\]]*\]/g, (x) => '~'.repeat(x.length));
    if (/[ydhs]/i.test(masked)) return sec;
    const m = /([0#?])(\.([0#?]*))?(?!.*[0#?])/.exec(masked);
    if (!m) return sec;
    const decs = (m[3] || '').length + delta;
    const rep = m[1] + (decs > 0 ? '.' + '0'.repeat(decs) : '');
    return sec.slice(0, m.index) + rep + sec.slice(m.index + m[0].length);
  }).join(';');
}

export const FORMATS = [
  { label: 'Automatic', code: '' },
  { label: 'Number', code: '#,##0.00' },
  { label: 'Whole number', code: '#,##0' },
  { label: 'Percent', code: '0.00%' },
  { label: 'Euro', code: '#,##0.00 [$€-407]' },
  { label: 'Dollar', code: '[$$-409]#,##0.00' },
  { label: 'Pound', code: '[$£-809]#,##0.00' },
  { label: 'Date', code: 'yyyy-mm-dd' },
  { label: 'Date (dd.mm.yyyy)', code: 'dd.mm.yyyy' },
  { label: 'Date (mm/dd/yyyy)', code: 'mm/dd/yyyy' },
  { label: 'Time', code: 'hh:mm' },
  { label: 'Date and time', code: 'yyyy-mm-dd hh:mm' },
  { label: 'Scientific', code: '0.00E+00' },
  { label: 'Text', code: '@' },
];
