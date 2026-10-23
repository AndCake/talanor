// Checks the board rules of the Tasks app (webassets/tasks/board.mjs).
// Usage: node tasks_board_check.mjs <path to board.mjs>
import assert from 'node:assert/strict';
import { pathToFileURL } from 'node:url';

const { layout, moveCard, moveColumn, setDoneColumn, view, coalesce, dueState, applyFields, STEP } =
  await import(pathToFileURL(process.argv[2]).href);

const col = (uid, sort, done) => ({ uri: `${uid}.ics`, uid, kind: 'column', title: uid, sort, done });
const card = (uid, parent, sort, status = 'NEEDS-ACTION') => ({ uri: `${uid}.ics`, uid, kind: 'card', title: uid, parent, sort, status });
const titles = (lay) => Object.fromEntries(lay.columns.map((c) => [c.uid, c.cards.map((x) => x.uid).join(',')]));

const items = [
  col('todo', 1024), col('doing', 2048), col('done', 3072, true),
  card('a', 'todo', 2000), card('b', 'todo', 1000), card('c', 'doing', 5),
  card('phone-done', 'todo', 1, 'COMPLETED'), // ticked off on a phone
  card('reopened', 'done', 1), // reopened on a phone
  card('orphan', '', 50), card('lost', 'gone-column', 60),
  card('check1', 'a', 2), card('check2', 'a', 1, 'COMPLETED'),
];
let lay = layout(items);
assert.deepEqual(titles(lay), { todo: 'reopened,orphan,lost,b,a', doing: 'c', done: 'phone-done' });
assert.equal(lay.done.uid, 'done');
assert.deepEqual(lay.checklists.get('a').map((x) => x.uid), ['check2', 'check1']);

// Moving within a column takes the midpoint; to the end appends.
assert.deepEqual(moveCard(lay, items[3], 'todo', 0).map((c) => [c.item.uid, c.fields]), [['a', { sort: 1 - STEP }]]);
assert.deepEqual(moveCard(lay, items[4], 'todo', 5).map((c) => [c.item.uid, c.fields]), [['b', { sort: 2000 + STEP }]]);
assert.deepEqual(moveCard(lay, items[3], 'todo', 4), [], 'same place: no change');
const toDoing = moveCard(lay, items[3], 'doing', 0);
assert.deepEqual(toDoing.map((c) => [c.item.uid, c.fields]), [['a', { parent: 'doing', sort: 5 - STEP }]]);
// Into the done column completes it, out of it reopens it.
assert.deepEqual(moveCard(lay, items[3], 'done', 1)[0].fields, { parent: 'done', sort: 1 + STEP, status: 'COMPLETED' });
assert.deepEqual(moveCard(lay, items[6], 'doing', 1)[0].fields, { parent: 'doing', sort: 5 + STEP, status: 'NEEDS-ACTION' });
// No room between neighbours: the column is renumbered.
const tight = [col('x', 1), card('p', 'x', 10), card('q', 'x', 11), card('r', 'x', 12)];
const tl = layout(tight);
const ren = moveCard(tl, tight[3], 'x', 1);
assert.deepEqual(ren.map((c) => [c.item.uid, c.fields.sort]), [['p', STEP], ['q', 3 * STEP], ['r', 2 * STEP]]);
const after = layout(view(new Map(tight.map((t) => [t.uri, t])), ren.map((c, i) => ({ type: 'update', uri: c.item.uri, fields: c.fields, time: i }))));
assert.deepEqual(titles(after), { x: 'p,r,q' });

// Columns.
assert.deepEqual(moveColumn(lay, 'done', 0).map((c) => [c.item.uid, c.fields]), [['done', { sort: 0 }]]);
const dc = setDoneColumn(lay, 'doing');
assert.deepEqual(dc.map((c) => [c.item.uid, c.fields]), [['doing', { done: true }], ['done', { done: false }], ['c', { status: 'COMPLETED' }]]);
assert.deepEqual(setDoneColumn(lay, null).map((c) => c.item.uid), ['done']);
// Without a done column completed cards stay where they are.
lay = layout(items.map((i) => (i.uid === 'done' ? { ...i, done: false } : i)));
assert.equal(titles(lay).todo, 'phone-done,orphan,lost,b,a');

// Local changes on top of the server state.
const base = new Map(items.map((i) => [i.uri, i]));
const ops = [
  { type: 'create', uri: 'n.ics', uid: 'n', kind: 'card', fields: { title: 'New', parent: 'doing', sort: 9 }, time: 100 },
  { type: 'update', uri: 'c.ics', fields: { status: 'COMPLETED' }, time: 101 },
  { type: 'delete', uri: 'b.ics', fields: {}, time: 102 },
  { type: 'update', uri: 'missing.ics', fields: { title: 'x' }, time: 103 },
];
const v = layout(view(base, ops));
assert.deepEqual(titles(v), { todo: 'reopened,orphan,lost,a', doing: 'n', done: 'phone-done,c' });
const c = v.columns[2].cards[1];
assert.equal(c.completed, 101);
assert.equal(c.pending, true);
assert.deepEqual(applyFields({ status: 'COMPLETED', completed: 5, percent: 100, due: 'x' }, { status: 'NEEDS-ACTION', due: '' }), { status: 'NEEDS-ACTION' });

// Queue merging.
const op = (seq, type, uri, fields = {}) => ({ seq, board: 'b', type, uri, fields });
let q = coalesce([], op(1, 'create', 'n', { title: 'a' }));
q = coalesce(q, op(2, 'update', 'n', { title: 'b', sort: 3 }));
assert.deepEqual(q, [op(1, 'create', 'n', { title: 'b', sort: 3 })]);
assert.deepEqual(coalesce(q, op(3, 'delete', 'n')), [], 'never sent: create + delete cancel out');
assert.equal(coalesce(q, op(3, 'update', 'n', { x: 1 }), new Set([1])).length, 2, 'sent ops are not changed');
q = coalesce(coalesce([], op(1, 'update', 'm', { a: 1 })), op(2, 'delete', 'm'));
assert.deepEqual(q.map((o) => o.type), ['delete']);
assert.equal(coalesce([op(1, 'update', 'm', { a: 1 })], op(2, 'update', 'z', { a: 1 })).length, 2);

// Due dates.
const now = new Date(2026, 9, 23, 12, 0);
assert.equal(dueState('2026-10-22', now), 'overdue');
assert.equal(dueState('2026-10-23', now), 'today');
assert.equal(dueState('2026-10-23T11:00', now), 'overdue');
assert.equal(dueState('2026-10-23T13:00', now), 'today');
assert.equal(dueState('2026-10-24', now), '');

console.log('ok');
