// Spreadsheet formulas: parsing, evaluation and reference shifting.
//
// Values are numbers, strings, booleans, null (empty) or FErr (errors).

export class FErr {
  constructor(code) {
    this.code = code;
  }
  toString() {
    return this.code;
  }
}

export const ERR = {
  div0: new FErr('#DIV/0!'),
  value: new FErr('#VALUE!'),
  ref: new FErr('#REF!'),
  name: new FErr('#NAME?'),
  na: new FErr('#N/A'),
  num: new FErr('#NUM!'),
  cycle: new FErr('#CYCLE!'),
  parse: new FErr('#ERROR!'),
};

// --- cell addresses ---

export function colName(c) {
  let s = '';
  c++;
  while (c > 0) {
    const m = (c - 1) % 26;
    s = String.fromCharCode(65 + m) + s;
    c = Math.floor((c - 1) / 26);
  }
  return s;
}

export function colIndex(name) {
  let c = 0;
  for (const ch of name.toUpperCase()) c = c * 26 + (ch.charCodeAt(0) - 64);
  return c - 1;
}

export function addr(r, c) {
  return colName(c) + (r + 1);
}

export function parseAddr(s) {
  const m = /^\$?([A-Za-z]{1,3})\$?(\d{1,7})$/.exec(s);
  if (!m) return null;
  return { r: +m[2] - 1, c: colIndex(m[1]) };
}

// --- tokenizer ---

const REF_RE = /^(\$?)([A-Za-z]{1,3})(\$?)(\d{1,7})(?![A-Za-z0-9_(!])/;
// Sheet2!A1, 'My sheet'!$B$2
const SHEET_REF_RE = /^(?:'((?:[^']|'')+)'|([A-Za-z_][A-Za-z0-9_.]*))!(\$?)([A-Za-z]{1,3})(\$?)(\d{1,7})(?![A-Za-z0-9_(])/;

/** Quotes a sheet name for use in a formula when needed. */
export function sheetPrefix(name) {
  return /^[A-Za-z_][A-Za-z0-9_.]*$/.test(name) && !/^[A-Za-z]{1,3}\d+$/.test(name) ? name + '!' : "'" + name.replace(/'/g, "''") + "'!";
}

export function tokenize(src) {
  const toks = [];
  let i = 0;
  while (i < src.length) {
    const ch = src[i];
    if (ch === ' ' || ch === '\t' || ch === '\n') {
      i++;
      continue;
    }
    const rest = src.slice(i);
    let m;
    if ((m = /^(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?/.exec(rest))) {
      toks.push({ t: 'num', v: parseFloat(m[0]), s: i, e: i + m[0].length });
      i += m[0].length;
    } else if (ch === '"') {
      let j = i + 1, v = '';
      for (;;) {
        if (j >= src.length) throw ERR.parse;
        if (src[j] === '"') {
          if (src[j + 1] === '"') {
            v += '"';
            j += 2;
            continue;
          }
          break;
        }
        v += src[j++];
      }
      toks.push({ t: 'str', v, s: i, e: j + 1 });
      i = j + 1;
    } else if ((m = SHEET_REF_RE.exec(rest))) {
      const sheet = m[1] != null ? m[1].replace(/''/g, "'") : m[2];
      const prefix = m[0].slice(0, m[0].indexOf('!', m[1] != null ? m[1].length + 2 : 0) + 1);
      toks.push({ t: 'ref', sheet, prefix, absC: !!m[3], col: m[4].toUpperCase(), absR: !!m[5], row: +m[6], s: i, e: i + m[0].length });
      i += m[0].length;
    } else if ((m = REF_RE.exec(rest))) {
      toks.push({ t: 'ref', absC: !!m[1], col: m[2].toUpperCase(), absR: !!m[3], row: +m[4], s: i, e: i + m[0].length });
      i += m[0].length;
    } else if ((m = /^[A-Za-z_][A-Za-z0-9_.]*/.exec(rest))) {
      toks.push({ t: 'id', v: m[0].toUpperCase(), s: i, e: i + m[0].length });
      i += m[0].length;
    } else if ((m = /^#(DIV\/0!|VALUE!|REF!|NAME\?|N\/A|NUM!|CYCLE!|ERROR!)/.exec(rest))) {
      toks.push({ t: 'err', v: new FErr(m[0]), s: i, e: i + m[0].length });
      i += m[0].length;
    } else if ((m = /^(<=|>=|<>|[-+*/^&=<>%(),;:])/.exec(rest))) {
      toks.push({ t: 'op', v: m[0] === ';' ? ',' : m[0], s: i, e: i + m[0].length });
      i += m[0].length;
    } else {
      throw ERR.parse;
    }
  }
  return toks;
}

// --- parser (precedence climbing) ---

export function parse(src) {
  const toks = tokenize(src);
  let p = 0;
  const peek = () => toks[p];
  const isOp = (v) => toks[p] && toks[p].t === 'op' && toks[p].v === v;
  const expect = (v) => {
    if (!isOp(v)) throw ERR.parse;
    p++;
  };

  function comparison() {
    let a = concat();
    while (peek() && peek().t === 'op' && ['=', '<>', '<', '>', '<=', '>='].includes(peek().v)) {
      const op = toks[p++].v;
      a = { t: 'bin', op, a, b: concat() };
    }
    return a;
  }
  function concat() {
    let a = additive();
    while (isOp('&')) {
      p++;
      a = { t: 'bin', op: '&', a, b: additive() };
    }
    return a;
  }
  function additive() {
    let a = multiplicative();
    while (isOp('+') || isOp('-')) {
      const op = toks[p++].v;
      a = { t: 'bin', op, a, b: multiplicative() };
    }
    return a;
  }
  function multiplicative() {
    let a = power();
    while (isOp('*') || isOp('/')) {
      const op = toks[p++].v;
      a = { t: 'bin', op, a, b: power() };
    }
    return a;
  }
  function power() {
    let a = unary();
    while (isOp('^')) {
      p++;
      a = { t: 'bin', op: '^', a, b: unary() };
    }
    return a;
  }
  function unary() {
    if (isOp('-')) {
      p++;
      return { t: 'neg', a: unary() };
    }
    if (isOp('+')) {
      p++;
      return unary();
    }
    return percent();
  }
  function percent() {
    let a = range();
    while (isOp('%')) {
      p++;
      a = { t: 'pct', a };
    }
    return a;
  }
  function range() {
    const a = primary();
    if (isOp(':')) {
      p++;
      const b = primary();
      if (a.t !== 'ref' || b.t !== 'ref') throw ERR.parse;
      if (b.sheet && b.sheet !== a.sheet) throw ERR.parse;
      return { t: 'range', sheet: a.sheet, r1: Math.min(a.r, b.r), c1: Math.min(a.c, b.c), r2: Math.max(a.r, b.r), c2: Math.max(a.c, b.c) };
    }
    return a;
  }
  function primary() {
    const tk = toks[p++];
    if (!tk) throw ERR.parse;
    switch (tk.t) {
      case 'num': return { t: 'num', v: tk.v };
      case 'str': return { t: 'str', v: tk.v };
      case 'err': return { t: 'err', v: tk.v };
      case 'ref': return { t: 'ref', sheet: tk.sheet, r: tk.row - 1, c: colIndex(tk.col) };
      case 'id': {
        if (isOp('(')) {
          p++;
          const args = [];
          if (!isOp(')')) {
            for (;;) {
              if (isOp(',') || isOp(')')) args.push({ t: 'empty' });
              else args.push(comparison());
              if (isOp(',')) {
                p++;
                continue;
              }
              break;
            }
          }
          expect(')');
          return { t: 'fn', name: tk.v, args };
        }
        if (tk.v === 'TRUE' || tk.v === 'FALSE') return { t: 'bool', v: tk.v === 'TRUE' };
        return { t: 'err', v: ERR.name };
      }
      case 'op':
        if (tk.v === '(') {
          const e = comparison();
          expect(')');
          return e;
        }
    }
    throw ERR.parse;
  }

  const ast = comparison();
  if (p !== toks.length) throw ERR.parse;
  return ast;
}

// --- values and coercion ---

export function parseLiteral(raw) {
  if (raw == null || raw === '') return null;
  if (raw[0] === "'") return raw.slice(1);
  const t = raw.trim();
  if (/^[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?$/.test(t)) return parseFloat(t);
  if (/^[-+]?(\d+\.?\d*|\.\d+)%$/.test(t)) return parseFloat(t) / 100;
  const up = t.toUpperCase();
  if (up === 'TRUE') return true;
  if (up === 'FALSE') return false;
  return raw;
}

function toNum(v) {
  if (v instanceof FErr) throw v;
  if (v == null) return 0;
  if (typeof v === 'number') return v;
  if (typeof v === 'boolean') return v ? 1 : 0;
  const t = String(v).trim();
  if (t === '') return 0;
  const n = parseLiteral(t);
  if (typeof n === 'number') return n;
  throw ERR.value;
}

function toStr(v) {
  if (v instanceof FErr) throw v;
  if (v == null) return '';
  if (typeof v === 'boolean') return v ? 'TRUE' : 'FALSE';
  if (typeof v === 'number') return formatNumber(v);
  return String(v);
}

function toBool(v) {
  if (v instanceof FErr) throw v;
  if (v == null) return false;
  if (typeof v === 'boolean') return v;
  if (typeof v === 'number') return v !== 0;
  const up = String(v).toUpperCase();
  if (up === 'TRUE') return true;
  if (up === 'FALSE') return false;
  throw ERR.value;
}

export function formatNumber(n) {
  if (!isFinite(n)) return '#NUM!';
  if (Number.isInteger(n) && Math.abs(n) < 1e15) return String(n);
  const s = String(parseFloat(n.toPrecision(10)));
  return s;
}

export function display(v) {
  if (v == null) return '';
  if (v instanceof FErr) return v.code;
  if (typeof v === 'boolean') return v ? 'TRUE' : 'FALSE';
  if (typeof v === 'number') return formatNumber(v);
  return String(v);
}

// A range value: rows of values.
class Range {
  constructor(rows) {
    this.rows = rows;
  }
  *values() {
    for (const row of this.rows) for (const v of row) yield v;
  }
}

function compare(a, b) {
  // Excel order: numbers < text < booleans; text case-insensitive.
  const rank = (v) => (v == null ? 0 : typeof v === 'number' ? 1 : typeof v === 'string' ? 2 : 3);
  if (a == null) a = typeof b === 'string' ? '' : 0;
  if (b == null) b = typeof a === 'string' ? '' : 0;
  const ra = rank(a), rb = rank(b);
  if (ra !== rb) return ra - rb;
  if (typeof a === 'string') {
    const x = a.toLowerCase(), y = b.toLowerCase();
    return x < y ? -1 : x > y ? 1 : 0;
  }
  if (typeof a === 'boolean') return (a ? 1 : 0) - (b ? 1 : 0);
  return a < b ? -1 : a > b ? 1 : 0;
}

// Criteria of SUMIF/COUNTIF: ">5", "<>x", "=abc", "abc", 5, "a*".
function criterion(c) {
  if (c instanceof FErr) throw c;
  if (typeof c === 'number' || typeof c === 'boolean') return (v) => v === c || (typeof v === 'string' && parseLiteral(v) === c);
  const s = c == null ? '' : String(c);
  const m = /^(<=|>=|<>|<|>|=)?(.*)$/.exec(s);
  const op = m[1] || '=';
  const lit = parseLiteral(m[2]);
  if ((op === '=' || op === '<>') && typeof lit === 'string' && /[*?]/.test(lit)) {
    const re = new RegExp('^' + lit.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.') + '$', 'i');
    return (v) => (re.test(v == null ? '' : display(v))) === (op === '=');
  }
  return (v) => {
    if (v instanceof FErr) return false;
    if (lit === '' || lit == null) {
      const empty = v == null || v === '';
      return op === '=' ? empty : op === '<>' ? !empty : false;
    }
    if (typeof lit === 'number' && typeof v !== 'number') {
      if (op === '<>') return true;
      return false;
    }
    const d = compare(v, lit);
    switch (op) {
      case '=': return d === 0;
      case '<>': return d !== 0;
      case '<': return d < 0;
      case '>': return d > 0;
      case '<=': return d <= 0;
      case '>=': return d >= 0;
    }
    return false;
  };
}

// --- functions ---

function flatNums(args, strict) {
  const out = [];
  for (const a of args) {
    if (a instanceof Range) {
      for (const v of a.values()) {
        if (v instanceof FErr) throw v;
        if (typeof v === 'number') out.push(v);
      }
    } else if (a !== undefined) {
      if (strict && a == null) continue;
      out.push(toNum(a));
    }
  }
  return out;
}

function single(v) {
  if (v instanceof Range) {
    if (v.rows.length === 1 && v.rows[0].length === 1) return v.rows[0][0];
    throw ERR.value;
  }
  return v;
}

function round(n, d, mode) {
  const f = Math.pow(10, d);
  const x = n * f;
  let r;
  if (mode === 'up') r = Math.sign(x) * Math.ceil(Math.abs(x) - 1e-9);
  else if (mode === 'down') r = Math.sign(x) * Math.floor(Math.abs(x) + 1e-9);
  else r = Math.sign(x) * Math.round(Math.abs(x) + 1e-9);
  return r / f;
}

const FN = {
  SUM: (a) => flatNums(a).reduce((s, n) => s + n, 0),
  PRODUCT: (a) => flatNums(a).reduce((s, n) => s * n, 1),
  AVERAGE: (a) => {
    const n = flatNums(a);
    if (!n.length) throw ERR.div0;
    return n.reduce((s, x) => s + x, 0) / n.length;
  },
  MIN: (a) => {
    const n = flatNums(a);
    return n.length ? Math.min(...n) : 0;
  },
  MAX: (a) => {
    const n = flatNums(a);
    return n.length ? Math.max(...n) : 0;
  },
  COUNT: (a) => {
    let c = 0;
    for (const x of a) {
      if (x instanceof Range) {
        for (const v of x.values()) if (typeof v === 'number') c++;
      } else if (typeof x === 'number') c++;
    }
    return c;
  },
  COUNTA: (a) => {
    let c = 0;
    for (const x of a) {
      if (x instanceof Range) {
        for (const v of x.values()) if (v != null && v !== '') c++;
      } else if (x != null) c++;
    }
    return c;
  },
  COUNTBLANK: (a) => {
    let c = 0;
    for (const x of a) if (x instanceof Range) for (const v of x.values()) if (v == null || v === '') c++;
    return c;
  },
  ABS: (a) => Math.abs(toNum(single(a[0]))),
  SQRT: (a) => {
    const n = toNum(single(a[0]));
    if (n < 0) throw ERR.num;
    return Math.sqrt(n);
  },
  POWER: (a) => Math.pow(toNum(single(a[0])), toNum(single(a[1]))),
  MOD: (a) => {
    const n = toNum(single(a[0])), d = toNum(single(a[1]));
    if (d === 0) throw ERR.div0;
    return n - d * Math.floor(n / d);
  },
  INT: (a) => Math.floor(toNum(single(a[0]))),
  ROUND: (a) => round(toNum(single(a[0])), a.length > 1 ? toNum(single(a[1])) : 0),
  ROUNDUP: (a) => round(toNum(single(a[0])), a.length > 1 ? toNum(single(a[1])) : 0, 'up'),
  ROUNDDOWN: (a) => round(toNum(single(a[0])), a.length > 1 ? toNum(single(a[1])) : 0, 'down'),
  PI: () => Math.PI,
  IF: null, // lazy, see evaluate
  IFERROR: null,
  AND: (a) => {
    let r = true;
    for (const x of a) {
      if (x instanceof Range) {
        for (const v of x.values()) if (v != null && typeof v !== 'string') r = r && toBool(v);
      } else r = r && toBool(x);
    }
    return r;
  },
  OR: (a) => {
    let r = false;
    for (const x of a) {
      if (x instanceof Range) {
        for (const v of x.values()) if (v != null && typeof v !== 'string') r = r || toBool(v);
      } else r = r || toBool(x);
    }
    return r;
  },
  NOT: (a) => !toBool(single(a[0])),
  ISBLANK: (a) => single(a[0]) == null,
  ISNUMBER: (a) => typeof single(a[0]) === 'number',
  ISTEXT: (a) => typeof single(a[0]) === 'string',
  LEN: (a) => toStr(single(a[0])).length,
  UPPER: (a) => toStr(single(a[0])).toUpperCase(),
  LOWER: (a) => toStr(single(a[0])).toLowerCase(),
  TRIM: (a) => toStr(single(a[0])).trim().replace(/\s+/g, ' '),
  LEFT: (a) => toStr(single(a[0])).slice(0, a.length > 1 ? toNum(single(a[1])) : 1),
  RIGHT: (a) => {
    const s = toStr(single(a[0])), n = a.length > 1 ? toNum(single(a[1])) : 1;
    return n <= 0 ? '' : s.slice(-n);
  },
  MID: (a) => toStr(single(a[0])).substr(toNum(single(a[1])) - 1, toNum(single(a[2]))),
  CONCAT: (a) => {
    let s = '';
    for (const x of a) {
      if (x instanceof Range) for (const v of x.values()) s += toStr(v);
      else s += toStr(x);
    }
    return s;
  },
  CONCATENATE: (a) => FN.CONCAT(a),
  SUMIF: (a) => {
    const test = criterion(single(a[1]));
    const range = a[0], sum = a[2] instanceof Range ? a[2] : range;
    if (!(range instanceof Range)) throw ERR.value;
    let s = 0;
    range.rows.forEach((row, i) => row.forEach((v, j) => {
      if (test(v)) {
        const x = sum.rows[i] && sum.rows[i][j];
        if (typeof x === 'number') s += x;
      }
    }));
    return s;
  },
  COUNTIF: (a) => {
    const test = criterion(single(a[1]));
    if (!(a[0] instanceof Range)) throw ERR.value;
    let c = 0;
    for (const v of a[0].values()) if (test(v)) c++;
    return c;
  },
  AVERAGEIF: (a) => {
    const test = criterion(single(a[1]));
    const range = a[0], avg = a[2] instanceof Range ? a[2] : range;
    if (!(range instanceof Range)) throw ERR.value;
    let s = 0, n = 0;
    range.rows.forEach((row, i) => row.forEach((v, j) => {
      const x = avg.rows[i] && avg.rows[i][j];
      if (test(v) && typeof x === 'number') {
        s += x;
        n++;
      }
    }));
    if (!n) throw ERR.div0;
    return s / n;
  },
  VLOOKUP: (a) => {
    const key = single(a[0]), table = a[1], col = toNum(single(a[2]));
    const approx = a.length > 3 ? toBool(single(a[3])) : true;
    if (!(table instanceof Range)) throw ERR.value;
    if (col < 1 || col > (table.rows[0] || []).length) throw ERR.ref;
    let hit = -1;
    for (let i = 0; i < table.rows.length; i++) {
      const v = table.rows[i][0];
      const d = compare(v, key);
      if (d === 0 && (v != null || key == null)) {
        hit = i;
        break;
      }
      if (approx) {
        if (d < 0 && v != null) hit = i;
        else if (d > 0) break;
      }
    }
    if (hit < 0) throw ERR.na;
    return table.rows[hit][col - 1];
  },
  INDEX: (a) => {
    const t = a[0];
    if (!(t instanceof Range)) throw ERR.value;
    let r = toNum(single(a[1]));
    let c = a.length > 2 ? toNum(single(a[2])) : 1;
    if (t.rows.length === 1 && a.length === 2) {
      c = r;
      r = 1;
    }
    if (r < 1 || c < 1 || r > t.rows.length || c > t.rows[0].length) throw ERR.ref;
    return t.rows[r - 1][c - 1];
  },
  MATCH: (a) => {
    const key = single(a[0]), t = a[1];
    const type = a.length > 2 ? toNum(single(a[2])) : 1;
    if (!(t instanceof Range)) throw ERR.value;
    const list = [...t.values()];
    let hit = -1;
    for (let i = 0; i < list.length; i++) {
      const d = compare(list[i], key);
      if (type === 0) {
        if (d === 0) {
          hit = i;
          break;
        }
      } else if (type > 0) {
        if (d <= 0) hit = i;
        else break;
      } else if (d >= 0) hit = i;
      else break;
    }
    if (hit < 0) throw ERR.na;
    return hit + 1;
  },
  TODAY: () => {
    const d = new Date();
    return Math.floor((Date.UTC(d.getFullYear(), d.getMonth(), d.getDate()) - Date.UTC(1899, 11, 30)) / 86400000);
  },
};

export const FUNCTIONS = Object.keys(FN).sort();

// --- evaluation ---

let sheetIds = 0;

/**
 * A sheet computes cell values from raw cell contents.
 * getRaw(r, c) returns the raw string of a cell or undefined.
 * opts.resolve(name) returns another Sheet for references like Sheet2!A1;
 * sheets of one workbook share opts.busy for cycle detection.
 */
export class Sheet {
  constructor(getRaw, opts = {}) {
    this.getRaw = getRaw;
    this.resolve = opts.resolve || (() => null);
    this.cache = new Map();
    this.asts = new Map(); // raw formula text -> AST or FErr
    this.busy = opts.busy || new Set();
    this.uid = ++sheetIds;
  }

  target(name) {
    if (!name) return this;
    const s = this.resolve(name);
    if (!s) throw ERR.ref;
    return s;
  }

  invalidate() {
    this.cache.clear();
  }

  value(r, c) {
    const key = r + ':' + c;
    if (this.cache.has(key)) return this.cache.get(key);
    const busyKey = this.uid + '/' + key;
    if (this.busy.has(busyKey)) return ERR.cycle;
    const raw = this.getRaw(r, c);
    let v;
    if (raw == null || raw === '') v = null;
    else if (raw[0] === '=' && raw.length > 1) {
      this.busy.add(busyKey);
      try {
        v = this.formula(raw.slice(1));
      } finally {
        this.busy.delete(busyKey);
      }
    } else v = parseLiteral(raw);
    this.cache.set(key, v);
    return v;
  }

  formula(src) {
    let ast = this.asts.get(src);
    if (ast === undefined) {
      try {
        ast = parse(src);
      } catch (e) {
        ast = e instanceof FErr ? e : ERR.parse;
      }
      if (this.asts.size > 5000) this.asts.clear();
      this.asts.set(src, ast);
    }
    if (ast instanceof FErr) return ast;
    try {
      const v = this.eval(ast);
      if (v instanceof Range) return single(v);
      if (typeof v === 'number' && !isFinite(v)) return ERR.num;
      return v;
    } catch (e) {
      if (e instanceof FErr) return e;
      throw e;
    }
  }

  eval(n) {
    switch (n.t) {
      case 'num':
      case 'str':
      case 'bool':
        return n.v;
      case 'empty':
        return null;
      case 'err':
        throw n.v;
      case 'ref': {
        const v = this.target(n.sheet).value(n.r, n.c);
        if (v instanceof FErr) throw v;
        return v;
      }
      case 'range': {
        if ((n.r2 - n.r1 + 1) * (n.c2 - n.c1 + 1) > 1e6) throw ERR.ref;
        const sh = this.target(n.sheet);
        const rows = [];
        for (let r = n.r1; r <= n.r2; r++) {
          const row = [];
          for (let c = n.c1; c <= n.c2; c++) row.push(sh.value(r, c));
          rows.push(row);
        }
        return new Range(rows);
      }
      case 'neg':
        return -toNum(single(this.eval(n.a)));
      case 'pct':
        return toNum(single(this.eval(n.a))) / 100;
      case 'bin': {
        const a = single(this.eval(n.a)), b = single(this.eval(n.b));
        switch (n.op) {
          case '+': return toNum(a) + toNum(b);
          case '-': return toNum(a) - toNum(b);
          case '*': return toNum(a) * toNum(b);
          case '/': {
            const d = toNum(b);
            if (d === 0) throw ERR.div0;
            return toNum(a) / d;
          }
          case '^': return Math.pow(toNum(a), toNum(b));
          case '&': return toStr(a) + toStr(b);
        }
        if (a instanceof FErr) throw a;
        if (b instanceof FErr) throw b;
        const d = compare(a, b);
        switch (n.op) {
          case '=': return d === 0;
          case '<>': return d !== 0;
          case '<': return d < 0;
          case '>': return d > 0;
          case '<=': return d <= 0;
          case '>=': return d >= 0;
        }
        throw ERR.parse;
      }
      case 'fn': {
        if (n.name === 'IF') {
          if (n.args.length < 2 || n.args.length > 3) throw ERR.value;
          const cond = toBool(single(this.eval(n.args[0])));
          if (cond) return this.eval(n.args[1]);
          return n.args.length > 2 ? this.eval(n.args[2]) : false;
        }
        if (n.name === 'IFERROR') {
          try {
            const v = single(this.eval(n.args[0]));
            if (v instanceof FErr) throw v;
            return v;
          } catch (e) {
            if (!(e instanceof FErr)) throw e;
            return n.args.length > 1 ? this.eval(n.args[1]) : '';
          }
        }
        const f = FN[n.name];
        if (!f) throw ERR.name;
        const args = n.args.map((a) => (a.t === 'range' ? this.eval(a) : a.t === 'empty' ? null : this.eval(a)));
        return f(args);
      }
    }
    throw ERR.parse;
  }
}

// --- moving references when rows / columns are inserted or deleted ---

/**
 * Rewrites references in a formula (without "=") after `count` rows
 * (axis "r") or columns (axis "c") were inserted at index `at` (count > 0)
 * or deleted starting at `at` (count < 0). References to deleted cells
 * become #REF!. opts.sheet names the changed sheet; opts.same tells whether
 * the formula lives on it (default true): then references without a sheet
 * name move too, otherwise only references naming the sheet.
 */
export function shiftFormula(src, axis, at, count, opts = {}) {
  const same = opts.same !== false;
  const onSheet = (tk) => (tk.sheet ? !!opts.sheet && tk.sheet.toLowerCase() === opts.sheet.toLowerCase() : same);
  let toks;
  try {
    toks = tokenize(src);
  } catch {
    return src;
  }
  // The end of a range like Data!B2:B9 belongs to the same sheet as its start.
  toks.forEach((tk, i) => {
    if (tk.t === 'ref' && !tk.sheet && i >= 2 && toks[i - 1].t === 'op' && toks[i - 1].v === ':' && toks[i - 2].sheet) {
      tk.sheet = toks[i - 2].sheet;
    }
  });
  let out = '', last = 0;
  for (const tk of toks) {
    if (tk.t !== 'ref' || !onSheet(tk)) continue;
    let r = tk.row - 1, c = colIndex(tk.col);
    let idx = axis === 'r' ? r : c;
    let gone = false;
    if (count > 0) {
      if (idx >= at) idx += count;
    } else {
      const del = -count;
      if (idx >= at + del) idx -= del;
      else if (idx >= at) gone = true;
    }
    out += src.slice(last, tk.s);
    if (gone) out += '#REF!';
    else {
      if (axis === 'r') r = idx;
      else c = idx;
      out += (tk.prefix || '') + (tk.absC ? '$' : '') + colName(c) + (tk.absR ? '$' : '') + (r + 1);
    }
    last = tk.e;
  }
  return out + src.slice(last);
}

/**
 * Moves relative references by dr rows and dc columns (copy and paste of
 * formulas). Absolute parts ($A$1) stay; references moved off the sheet
 * become #REF!.
 */
export function moveFormula(src, dr, dc) {
  let toks;
  try {
    toks = tokenize(src);
  } catch {
    return src;
  }
  let out = '', last = 0;
  for (const tk of toks) {
    if (tk.t !== 'ref') continue;
    const r = tk.absR ? tk.row - 1 : tk.row - 1 + dr;
    const c = tk.absC ? colIndex(tk.col) : colIndex(tk.col) + dc;
    out += src.slice(last, tk.s);
    out += r < 0 || c < 0 ? '#REF!' : (tk.prefix || '') + (tk.absC ? '$' : '') + colName(c) + (tk.absR ? '$' : '') + (r + 1);
    last = tk.e;
  }
  return out + src.slice(last);
}

/** Updates references to a renamed sheet. */
export function renameSheetRefs(src, oldName, newName) {
  let toks;
  try {
    toks = tokenize(src);
  } catch {
    return src;
  }
  let out = '', last = 0;
  for (const tk of toks) {
    if (tk.t !== 'ref' || !tk.sheet || tk.sheet.toLowerCase() !== oldName.toLowerCase()) continue;
    out += src.slice(last, tk.s) + sheetPrefix(newName) + src.slice(tk.s + tk.prefix.length, tk.e);
    last = tk.e;
  }
  return out + src.slice(last);
}
