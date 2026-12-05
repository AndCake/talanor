// Sorting rows of a range by one or more columns, and finding the table
// around a cell. Pure functions: the grid applies the resulting order.
import { FErr } from './formula.js';

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });

// Excel's order: numbers, text, booleans (FALSE before TRUE), errors; empty
// cells always last, whatever the direction.
function rank(v) {
  if (v == null || v === '') return 4;
  if (typeof v === 'number') return 0;
  if (typeof v === 'boolean') return 2;
  if (v instanceof FErr) return 3;
  return 1;
}

/** Compares two cell values ascending; empty cells are handled by sortOrder. */
export function compareValues(a, b) {
  const ra = rank(a), rb = rank(b);
  if (ra !== rb) return ra - rb;
  if (ra === 0) return a - b;
  if (ra === 1) return collator.compare(String(a), String(b));
  if (ra === 2) return (a ? 1 : 0) - (b ? 1 : 0);
  return 0;
}

/**
 * The new order of n rows: result[i] is the index of the row that goes to
 * position i. keys: [{ get(row) -> value, desc }]; ties keep their order.
 */
export function sortOrder(n, keys) {
  const idx = Array.from({ length: n }, (_, i) => i);
  const vals = keys.map((k) => idx.map((i) => k.get(i)));
  idx.sort((x, y) => {
    for (let j = 0; j < keys.length; j++) {
      const a = vals[j][x], b = vals[j][y];
      const ea = rank(a) === 4, eb = rank(b) === 4;
      if (ea || eb) {
        if (ea !== eb) return ea ? 1 : -1;
        continue;
      }
      const d = compareValues(a, b);
      if (d) return keys[j].desc ? -d : d;
    }
    return x - y;
  });
  return idx;
}

/**
 * The block of filled cells around a cell (Excel's "current region"):
 * grows while a neighbouring row or column, diagonals included, has content.
 * filled(r, c) tells whether a cell has content.
 */
export function currentRegion(filled, r, c, maxR, maxC) {
  let r1 = r, r2 = r, c1 = c, c2 = c;
  const rowHas = (rr, a, b) => {
    for (let x = Math.max(0, a); x <= Math.min(maxC, b); x++) if (filled(rr, x)) return true;
    return false;
  };
  const colHas = (cc, a, b) => {
    for (let y = Math.max(0, a); y <= Math.min(maxR, b); y++) if (filled(y, cc)) return true;
    return false;
  };
  for (let grew = true; grew;) {
    grew = false;
    if (r1 > 0 && rowHas(r1 - 1, c1 - 1, c2 + 1)) (r1--, grew = true);
    if (r2 < maxR && rowHas(r2 + 1, c1 - 1, c2 + 1)) (r2++, grew = true);
    if (c1 > 0 && colHas(c1 - 1, r1 - 1, r2 + 1)) (c1--, grew = true);
    if (c2 < maxC && colHas(c2 + 1, r1 - 1, r2 + 1)) (c2++, grew = true);
  }
  return { r1, r2, c1, c2 };
}

/**
 * Guesses whether the first row of a range is a header: all its cells are
 * text and at least one column holds something else (a number, a date) below,
 * or the row is frozen.
 */
export function looksLikeHeader(value, g, frozenRows) {
  if (g.r2 <= g.r1) return false;
  if (frozenRows > 0 && g.r1 < frozenRows && g.r1 + 1 >= frozenRows) return true;
  let any = false, differs = false;
  for (let c = g.c1; c <= g.c2; c++) {
    const h = value(g.r1, c);
    if (h == null || h === '') continue;
    if (typeof h !== 'string') return false;
    any = true;
    const below = value(g.r1 + 1, c);
    if (below != null && below !== '' && typeof below !== 'string') differs = true;
  }
  return any && differs;
}
