// CSV reading and writing (RFC 4180, with delimiter detection).

export function detectDelimiter(text) {
  const firstLine = [];
  let inQ = false;
  for (let i = 0; i < text.length && i < 10000; i++) {
    const ch = text[i];
    if (ch === '"') inQ = !inQ;
    else if (!inQ && (ch === '\n' || ch === '\r')) break;
    else if (!inQ) firstLine.push(ch);
  }
  let best = ',', bestN = 0;
  for (const d of [',', ';', '\t']) {
    const n = firstLine.filter((c) => c === d).length;
    if (n > bestN) {
      best = d;
      bestN = n;
    }
  }
  return best;
}

export function parseCSV(text, delim) {
  if (text.charCodeAt(0) === 0xfeff) text = text.slice(1);
  delim = delim || detectDelimiter(text);
  const rows = [];
  let row = [], field = '', inQ = false, i = 0, quoted = false;
  while (i < text.length) {
    const ch = text[i];
    if (inQ) {
      if (ch === '"') {
        if (text[i + 1] === '"') {
          field += '"';
          i += 2;
          continue;
        }
        inQ = false;
        i++;
        continue;
      }
      field += ch;
      i++;
      continue;
    }
    if (ch === '"' && field === '' && !quoted) {
      inQ = quoted = true;
      i++;
    } else if (ch === delim) {
      row.push(field);
      field = '';
      quoted = false;
      i++;
    } else if (ch === '\n' || ch === '\r') {
      row.push(field);
      rows.push(row);
      row = [];
      field = '';
      quoted = false;
      i += ch === '\r' && text[i + 1] === '\n' ? 2 : 1;
    } else {
      field += ch;
      i++;
    }
  }
  if (field !== '' || quoted || row.length) {
    row.push(field);
    rows.push(row);
  }
  return { rows, delim };
}

function quote(v, delim) {
  if (v === '') return '';
  if (v.includes('"') || v.includes(delim) || v.includes('\n') || v.includes('\r') || /^\s|\s$/.test(v)) {
    return '"' + v.replace(/"/g, '""') + '"';
  }
  return v;
}

export function toCSV(rows, delim) {
  delim = delim || ',';
  return rows.map((r) => r.map((v) => quote(v == null ? '' : String(v), delim)).join(delim)).join('\n') + (rows.length ? '\n' : '');
}

// Tab separated text as copied from / pasted into other spreadsheets.
export function parseTSV(text) {
  if (!text.includes('\t') && !text.includes('"')) {
    return text.replace(/\r?\n$/, '').split(/\r?\n/).map((l) => [l]);
  }
  return parseCSV(text.replace(/\r?\n$/, ''), '\t').rows;
}

export function toTSV(rows) {
  return rows.map((r) => r.map((v) => (/[\t\n"]/.test(v) ? '"' + v.replace(/"/g, '""') + '"' : v)).join('\t')).join('\n');
}
