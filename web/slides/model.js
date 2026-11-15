// The presentation in a Y.Doc, and conversion from / to the server's JSON.
//
//   pres            Y.Map    width, height, font
//   order           Y.Array  slide ids in order
//   slide/<id>      Y.Map    bg: {color, image} | null
//   notes/<id>      Y.Text   speaker notes
//   els/<id>        Y.Map    element id -> Y.Map {type, x, y, w, h, rot, z,
//                            fill, line, lineWidth, valign, src, crop, alt,
//                            text: Y.XmlFragment}
//
// Slides and elements are found by id, so moving them only changes the
// order list or a "z" number (Yjs types cannot be moved).
import * as Y from 'yjs';
import { Node as PMNode } from 'prosemirror-model';
import { prosemirrorToYXmlFragment, yXmlFragmentToProseMirrorRootNode } from 'y-prosemirror';
import { schema } from './schema.js';

const PRIMS = ['type', 'x', 'y', 'w', 'h', 'rot', 'fill', 'line', 'lineWidth', 'valign', 'src', 'crop', 'alt'];

let counter = 0;
export function newId(prefix) {
  return prefix + Date.now().toString(36) + (counter++).toString(36) + Math.random().toString(36).slice(2, 6);
}

export const slideIds = (doc) => doc.getArray('order').toArray();
export const slideMap = (doc, id) => doc.getMap('slide/' + id);
export const notesText = (doc, id) => doc.getText('notes/' + id);
export const elementsMap = (doc, id) => doc.getMap('els/' + id);
export const presMap = (doc) => doc.getMap('pres');

/** Elements of a slide sorted by z (back to front): [{id, map}]. */
export function elements(doc, slideId) {
  const out = [];
  elementsMap(doc, slideId).forEach((m, id) => out.push({ id, map: m }));
  out.sort((a, b) => (a.map.get('z') || 0) - (b.map.get('z') || 0) || (a.id < b.id ? -1 : 1));
  return out;
}

export function textNode(fragment) {
  try {
    return yXmlFragmentToProseMirrorRootNode(fragment, schema);
  } catch {
    return schema.nodes.doc.createAndFill();
  }
}

function toPMNode(json) {
  try {
    const n = PMNode.fromJSON(schema, json && json.type === 'doc' ? json : { type: 'doc', content: [{ type: 'paragraph' }] });
    n.check();
    return n;
  } catch {
    return schema.nodes.doc.createAndFill();
  }
}

/** Adds an element (from JSON) to a slide; must run inside a transaction. */
export function addElement(doc, slideId, e, z) {
  const id = e.id && !elementsMap(doc, slideId).has(e.id) ? e.id : newId('e');
  const m = new Y.Map();
  elementsMap(doc, slideId).set(id, m);
  for (const k of PRIMS) if (e[k] !== undefined && e[k] !== null && e[k] !== '') m.set(k, e[k]);
  m.set('z', z);
  if (e.type === 'text') {
    const frag = new Y.XmlFragment();
    m.set('text', frag);
    prosemirrorToYXmlFragment(toPMNode(e.text), frag);
  }
  return id;
}

/** Adds a slide (from JSON) at index; must run inside a transaction. */
export function addSlide(doc, s, index) {
  const order = doc.getArray('order');
  const id = s.id && !order.toArray().includes(s.id) && !doc.share.has('slide/' + s.id) ? s.id : newId('s');
  slideMap(doc, id).set('bg', s.background || null);
  if (s.notes) notesText(doc, id).insert(0, s.notes);
  (s.elements || []).forEach((e, i) => addElement(doc, id, e, i));
  order.insert(index == null ? order.length : index, [id]);
  return id;
}

export function presentationToYDoc(content) {
  const data = content ? JSON.parse(content) : {};
  const doc = new Y.Doc();
  doc.transact(() => {
    const p = presMap(doc);
    p.set('width', data.width || 1280);
    p.set('height', data.height || 720);
    p.set('font', data.font || 'Calibri');
    for (const s of data.slides && data.slides.length ? data.slides : [{ elements: [] }]) addSlide(doc, s);
  });
  return doc;
}

export function slideToJSON(doc, id) {
  return {
    id,
    background: slideMap(doc, id).get('bg') || undefined,
    notes: notesText(doc, id).toString() || undefined,
    elements: elements(doc, id).map(({ id: eid, map }) => {
      const e = { id: eid };
      for (const k of PRIMS) if (map.has(k)) e[k] = map.get(k);
      for (const k of ['x', 'y', 'w', 'h']) if (e[k] == null) e[k] = 0;
      if (e.type === 'text') e.text = textNode(map.get('text')).toJSON();
      return e;
    }),
  };
}

export function yDocToPresentation(doc) {
  const p = presMap(doc);
  return {
    width: p.get('width') || 1280,
    height: p.get('height') || 720,
    font: p.get('font') || 'Calibri',
    slides: slideIds(doc).map((id) => slideToJSON(doc, id)),
  };
}

/** Removes a slide; its maps are cleared (they stay as empty tombstones). */
export function deleteSlide(doc, id) {
  const order = doc.getArray('order');
  const i = order.toArray().indexOf(id);
  if (i >= 0) order.delete(i, 1);
  elementsMap(doc, id).clear();
  const n = notesText(doc, id);
  if (n.length) n.delete(0, n.length);
}

export function moveSlide(doc, id, to) {
  const order = doc.getArray('order');
  const from = order.toArray().indexOf(id);
  if (from < 0 || from === to) return;
  order.delete(from, 1);
  order.insert(Math.max(0, Math.min(to, order.length)), [id]);
}

export function duplicateSlide(doc, id) {
  const json = slideToJSON(doc, id);
  delete json.id;
  json.elements.forEach((e) => delete e.id);
  return addSlide(doc, json, slideIds(doc).indexOf(id) + 1);
}
