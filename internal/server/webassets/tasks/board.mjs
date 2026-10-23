// Board logic without DOM or network, shared by the app and the tests.
//
// Items are tasks as sent by the server: columns (kind "column") and cards.
// A card belongs to the column its `parent` names. Cards whose parent is a
// card are that card's checklist. Completed cards are shown in the done
// column, so ticking a task off on a phone moves its card there.

export const STEP = 1024;

export const isClosed = (t) => t.status === 'COMPLETED' || t.status === 'CANCELLED';

const bySort = (a, b) => (a.sort - b.sort) || ((a.created || 0) - (b.created || 0)) || (a.uid < b.uid ? -1 : a.uid > b.uid ? 1 : 0);

export function layout(items) {
  const columns = items.filter((i) => i.kind === 'column').sort(bySort);
  const colByUID = new Map(columns.map((c) => [c.uid, c]));
  const done = columns.find((c) => c.done) || null;
  const firstOpen = columns.find((c) => !c.done) || null;
  const cards = items.filter((i) => i.kind !== 'column');
  const cardByUID = new Map(cards.map((c) => [c.uid, c]));
  const lanes = new Map(columns.map((c) => [c.uid, []]));
  const checklists = new Map();
  const loose = [];
  for (const card of cards) {
    if (card.parent && !colByUID.has(card.parent) && cardByUID.has(card.parent)) {
      if (!checklists.has(card.parent)) checklists.set(card.parent, []);
      checklists.get(card.parent).push(card);
      continue;
    }
    const col = columnFor(card, colByUID, done, firstOpen);
    (col ? lanes.get(col.uid) : loose).push(card);
  }
  for (const list of lanes.values()) list.sort(bySort);
  for (const list of checklists.values()) list.sort(bySort);
  loose.sort(bySort);
  return {
    columns: columns.map((c) => ({ ...c, cards: lanes.get(c.uid) })),
    done,
    checklists,
    loose,
    tags: [...new Set(cards.flatMap((c) => c.tags || []))].sort((a, b) => a.localeCompare(b)),
  };
}

function columnFor(card, colByUID, done, firstOpen) {
  if (done && isClosed(card)) return done;
  const parent = colByUID.get(card.parent);
  // Reopened on a phone while in the done column: back to the first column.
  if (parent && !(parent.done && !isClosed(card) && firstOpen)) return parent;
  return firstOpen || parent || done;
}

// sortFor returns sort values placing an item at index among others
// (already in order, without the item). Returns {sort, renumber} where
// renumber lists [item, sort] pairs when there is no room left.
function sortFor(others, index, current) {
  index = Math.max(0, Math.min(index, others.length));
  const before = others[index - 1];
  const after = others[index];
  if (!before && !after) return { sort: current ?? STEP, renumber: [] };
  if (!before) return { sort: after.sort - STEP, renumber: [] };
  if (!after) return { sort: before.sort + STEP, renumber: [] };
  if (after.sort - before.sort > 1) return { sort: Math.floor((before.sort + after.sort) / 2), renumber: [] };
  const renumber = [];
  let sort = 0;
  others.forEach((o, i) => {
    const pos = i < index ? i : i + 1;
    if (o.sort !== (pos + 1) * STEP) renumber.push([o, (pos + 1) * STEP]);
  });
  sort = (index + 1) * STEP;
  return { sort, renumber };
}

// statusFor returns the status a card needs in col, or undefined.
export function statusFor(card, col) {
  if (col.done && !isClosed(card)) return 'COMPLETED';
  if (!col.done && isClosed(card)) return 'NEEDS-ACTION';
  return undefined;
}

// moveCard returns the changes ([{item, fields}]) that move card to index
// in the column with uid colUID.
export function moveCard(lay, card, colUID, index) {
  const col = lay.columns.find((c) => c.uid === colUID);
  if (!col) return [];
  const from = lay.columns.find((c) => c.cards.some((x) => x.uid === card.uid));
  const others = col.cards.filter((c) => c.uid !== card.uid);
  if (from === col && col.cards.findIndex((c) => c.uid === card.uid) === Math.min(index, others.length)) return [];
  const { sort, renumber } = sortFor(others, index, card.sort);
  const fields = {};
  if (card.parent !== colUID) fields.parent = colUID;
  if (card.sort !== sort) fields.sort = sort;
  const status = statusFor(card, col);
  if (status) fields.status = status;
  const out = renumber.map(([item, s]) => ({ item, fields: { sort: s } }));
  if (Object.keys(fields).length) out.push({ item: card, fields });
  return out;
}

// moveColumn moves a column to index among the columns.
export function moveColumn(lay, colUID, index) {
  const col = lay.columns.find((c) => c.uid === colUID);
  const others = lay.columns.filter((c) => c.uid !== colUID);
  if (!col || lay.columns.indexOf(col) === Math.min(index, others.length)) return [];
  const { sort, renumber } = sortFor(others, index, col.sort);
  const out = renumber.map(([item, s]) => ({ item, fields: { sort: s } }));
  out.push({ item: col, fields: { sort } });
  return out;
}

// setDoneColumn makes colUID the done column (or none when null). Its cards
// are completed, since cards there count as done.
export function setDoneColumn(lay, colUID) {
  const out = [];
  for (const c of lay.columns) {
    const want = c.uid === colUID;
    if (!!c.done !== want) out.push({ item: c, fields: { done: want } });
  }
  const col = lay.columns.find((c) => c.uid === colUID);
  if (col) {
    for (const card of col.cards) {
      if (!isClosed(card)) out.push({ item: card, fields: { status: 'COMPLETED' } });
    }
  }
  return out;
}

// newCardSort returns the sort value for a card appended to a column.
export function appendSort(list) {
  return list.length ? list[list.length - 1].sort + STEP : STEP;
}

// applyFields changes a local copy of an item like the server will.
export function applyFields(item, fields, now = Math.floor(Date.now() / 1000)) {
  const out = { ...item, ...fields };
  if (fields.status !== undefined) {
    if (fields.status === 'COMPLETED') {
      out.completed = item.completed || now;
      out.percent = 100;
    } else {
      delete out.completed;
      if (out.percent === 100) delete out.percent;
    }
  }
  for (const k of ['due', 'description', 'parent']) if (out[k] === '') delete out[k];
  if (fields.priority === 0) delete out.priority;
  return out;
}

// view applies the queued, not yet confirmed changes on the server state.
export function view(base, ops) {
  const items = new Map(base);
  for (const op of ops) {
    const cur = items.get(op.uri);
    if (op.type === 'delete') {
      items.delete(op.uri);
    } else if (op.type === 'create' && !cur) {
      items.set(op.uri, applyFields({ uri: op.uri, uid: op.uid, kind: op.kind, status: op.kind === 'card' ? 'NEEDS-ACTION' : undefined, sort: 0, created: op.time, pending: true }, op.fields, op.time));
    } else if (cur) {
      items.set(op.uri, { ...applyFields(cur, op.fields, op.time), pending: true });
    }
  }
  return [...items.values()];
}

// coalesce merges op into the queue when the last queued change of the same
// task has not been sent yet. Returns the new queue.
export function coalesce(queue, op, sent = new Set()) {
  for (let i = queue.length - 1; i >= 0; i--) {
    const q = queue[i];
    if (q.uri !== op.uri || q.board !== op.board) continue;
    if (sent.has(q.seq)) break;
    if (op.type === 'delete') {
      if (q.type === 'create') {
        // Never reached the server: forget both (and earlier updates).
        return queue.filter((x) => !(x.uri === op.uri && x.board === op.board && !sent.has(x.seq)));
      }
      return [...queue.filter((x) => !(x.uri === op.uri && x.board === op.board && !sent.has(x.seq))), op];
    }
    if (op.type === 'update' && q.type !== 'delete') {
      const merged = { ...q, fields: { ...q.fields, ...op.fields } };
      return queue.map((x) => (x === q ? merged : x));
    }
    break;
  }
  return [...queue, op];
}

// dueState classifies a due date for display.
export function dueState(due, now = new Date()) {
  if (!due) return '';
  const day = (d) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
  const today = day(now);
  const date = due.slice(0, 10);
  if (date < today) return 'overdue';
  if (date === today) {
    if (due.length > 10 && new Date(due) < now) return 'overdue';
    return 'today';
  }
  return '';
}

export function newUID() {
  if (globalThis.crypto?.randomUUID) return crypto.randomUUID();
  const b = crypto.getRandomValues(new Uint8Array(16));
  const h = [...b].map((x) => x.toString(16).padStart(2, '0')).join('');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}
