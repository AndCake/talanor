// Run with: deno test web/
import { assertEquals } from '../docs/testutil.js';
import { FErr } from './formula.js';
import { sortOrder, compareValues, currentRegion, looksLikeHeader } from './sort.js';

const order = (vals, desc) => sortOrder(vals.length, [{ get: (i) => vals[i], desc }]).map((i) => vals[i]);

Deno.test('values sort like Excel: numbers, text, booleans, errors, empty last', () => {
  const err = new FErr('#DIV/0!');
  assertEquals(order([true, 'b', null, 3, err, 'A', 1, false, '']), [1, 3, 'A', 'b', false, true, err, null, '']);
  // Descending reverses everything but keeps empty cells at the end.
  assertEquals(order([1, null, 'x', 10], true), ['x', 10, 1, null]);
  // Numbers inside text compare naturally, case is ignored.
  assertEquals(order(['item10', 'Item2', 'item1']), ['item1', 'Item2', 'item10']);
  assertEquals(compareValues('a', 'A'), 0);
});

Deno.test('several columns, ties keep their order', () => {
  const rows = [['b', 2, 'r0'], ['a', 2, 'r1'], ['b', 1, 'r2'], ['a', 2, 'r3'], ['a', 1, 'r4']];
  const idx = sortOrder(rows.length, [{ get: (i) => rows[i][0] }, { get: (i) => rows[i][1], desc: true }]);
  assertEquals(idx.map((i) => rows[i][2]), ['r1', 'r3', 'r4', 'r0', 'r2']);
});

Deno.test('current region and header guess', () => {
  const cells = new Map();
  // Explicit cells: header at row 1, data rows 2-3 in columns 1-2; a stray cell at 5:4.
  const data = { '1:1': 'Name', '1:2': 'Age', '2:1': 'Bob', '2:2': 30, '3:1': 'Al', '3:2': 25, '5:4': 'x' };
  for (const [k, v] of Object.entries(data)) cells.set(k, v);
  const filled = (r, c) => cells.has(r + ':' + c);
  const g = currentRegion(filled, 2, 2, 5, 4);
  assertEquals(g, { r1: 1, r2: 3, c1: 1, c2: 2 });
  const value = (r, c) => cells.get(r + ':' + c);
  assertEquals(looksLikeHeader(value, g, 0), true);
  assertEquals(looksLikeHeader(value, { r1: 2, r2: 3, c1: 1, c2: 2 }, 0), false);
  // A frozen first row counts as a header even when everything is text.
  cells.set('2:2', 'thirty');
  cells.set('3:2', 'twenty');
  assertEquals(looksLikeHeader(value, g, 0), false);
  assertEquals(looksLikeHeader(value, { ...g, r1: 0 }, 1), true);
});
