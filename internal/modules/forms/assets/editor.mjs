// Form editor: settings, sections and questions with branching. The form
// is kept as JSON (the server's Def) and saved with one POST.

const root = document.getElementById('forms-editor');
const csrf = root.dataset.csrf;
const base = root.dataset.base;
let st = JSON.parse(root.dataset.form);
let dirty = false;
let status = '';
let statusErr = false;

const choiceTypes = ['choice', 'dropdown', 'checkboxes'];
const branchTypes = ['choice', 'dropdown'];
// "Choices" is one type in the editor: one answer (radio buttons, type
// "choice") or several (checkboxes, type "checkboxes").
const typeList = [['text', 'Short answer'], ['paragraph', 'Paragraph'], ['choices', 'Choices'], ['dropdown', 'Dropdown'],
  ['scale', 'Linear scale'], ['number', 'Number'], ['email', 'Email'], ['date', 'Date'], ['time', 'Time']];
const opList = [['is', 'is'], ['isnot', 'is not'], ['contains', 'contains'], ['answered', 'is answered'], ['empty', 'is not answered'],
  ['gt', 'is more than'], ['lt', 'is less than']];

// Collapsed sections (by id), remembered per form in this tab.
const collapseKey = 'forms-collapsed-' + st.id;
const collapsed = new Set(JSON.parse(sessionStorage.getItem(collapseKey) || '[]'));
function setCollapsed(id, on) {
  on ? collapsed.add(id) : collapsed.delete(id);
  sessionStorage.setItem(collapseKey, JSON.stringify([...collapsed]));
}

function qLabel(q) {
  const t = (q.label || '').trim() || '(untitled question)';
  return t.length > 60 ? t.slice(0, 57) + '…' : t;
}

// Questions before q in the form (conditions may only use those).
function earlier(q) {
  const out = [];
  for (const [si, s] of st.def.sections.entries()) {
    for (const x of s.questions) {
      if (x === q) return out;
      out.push({ q: x, si });
    }
  }
  return out;
}

function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'value') el.value = v;
    else if (k === 'checked') el.checked = !!v;
    else if (k === 'class') el.className = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

function newID(prefix) {
  const used = new Set();
  for (const s of st.def.sections) {
    used.add(s.id);
    for (const q of s.questions) used.add(q.id);
  }
  for (;;) {
    const id = prefix + Math.random().toString(36).slice(2, 8);
    if (!used.has(id)) return id;
  }
}

function changed() {
  dirty = true;
  setStatus('Not saved yet');
}

function setStatus(text, err) {
  status = text;
  statusErr = !!err;
  const el = document.getElementById('fe-status');
  if (el) {
    el.textContent = text;
    el.classList.toggle('bad', statusErr);
  }
}

// Inputs that only change a value don't redraw (keeps the focus).
function bind(obj, key, attrs = {}, tag = 'input') {
  const el = h(tag, { ...attrs, value: obj[key] ?? '' });
  el.addEventListener('input', () => { obj[key] = el.value; changed(); });
  return el;
}

function bindCheck(obj, key, label, redraw) {
  const el = h('input', { type: 'checkbox', checked: obj[key] });
  el.addEventListener('change', () => { obj[key] = el.checked; changed(); if (redraw) render(); });
  return h('label', { class: 'fe-chk' }, el, ' ', label);
}

function move(list, i, d) {
  const j = i + d;
  if (j < 0 || j >= list.length) return;
  [list[i], list[j]] = [list[j], list[i]];
  changed();
  render();
}

// Targets a section or option can jump to: later sections or submit.
function jumpSelect(value, fromIndex, emptyLabel, onChange) {
  const sel = h('select', { class: 'fe-jump' });
  sel.append(h('option', { value: '' }, emptyLabel));
  st.def.sections.forEach((s, i) => {
    if (i > fromIndex) sel.append(h('option', { value: s.id }, `Go to section ${i + 1}${s.title ? ': ' + s.title : ''}`));
  });
  sel.append(h('option', { value: 'submit' }, 'Submit the form'));
  sel.value = value || '';
  if (sel.value !== (value || '')) sel.value = '';
  sel.addEventListener('change', () => { onChange(sel.value); changed(); });
  return sel;
}

function questionCard(sec, si, q, qi) {
  const types = h('select', { 'aria-label': 'Question type' });
  for (const [k, v] of typeList) types.append(h('option', { value: k }, v));
  types.value = q.type === 'choice' || q.type === 'checkboxes' ? 'choices' : q.type;
  types.addEventListener('change', () => {
    q.type = types.value === 'choices' ? 'choice' : types.value;
    if (choiceTypes.includes(q.type) && !(q.options && q.options.length)) q.options = [{ label: 'Option 1' }];
    if (q.type === 'scale') { q.min = q.min ?? 1; q.max = q.max || 5; }
    changed();
    render();
  });
  const card = h('div', { class: 'fe-q' },
    h('div', { class: 'fe-qhead' },
      bind(q, 'label', { type: 'text', placeholder: 'Question', class: 'fe-label', 'aria-label': 'Question' }),
      types),
    bind(q, 'help', { type: 'text', placeholder: 'Help text (optional)', class: 'fe-help', 'aria-label': 'Help text' }));

  if (q.type === 'choice' || q.type === 'checkboxes') {
    const multi = h('input', { type: 'checkbox', checked: q.type === 'checkboxes' });
    multi.addEventListener('change', () => { q.type = multi.checked ? 'checkboxes' : 'choice'; changed(); render(); });
    card.append(h('label', { class: 'fe-chk fe-multi' }, multi, ' Allow several answers',
      h('span', { class: 'muted' }, q.type === 'checkboxes' ? ' (checkboxes)' : ' (radio buttons: one answer)')));
  }
  if (choiceTypes.includes(q.type)) {
    const list = h('div', { class: 'fe-opts' });
    (q.options || []).forEach((o, oi) => {
      const row = h('div', { class: 'fe-opt' },
        h('span', { class: 'fe-bullet', 'aria-hidden': 'true' }, q.type === 'checkboxes' ? '☐' : q.type === 'choice' ? '◯' : (oi + 1) + '.'),
        bind(o, 'label', { type: 'text', placeholder: `Option ${oi + 1}`, 'aria-label': `Option ${oi + 1}` }));
      if (branchTypes.includes(q.type)) row.append(jumpSelect(o.goto, si, 'Continue as usual', (v) => { o.goto = v; }));
      row.append(h('button', { type: 'button', class: 'fe-x', title: 'Remove option', 'aria-label': 'Remove option',
        onclick: () => { q.options.splice(oi, 1); changed(); render(); } }, '×'));
      list.append(row);
    });
    list.append(h('button', { type: 'button', class: 'btn small light', onclick: () => {
      q.options = q.options || [];
      q.options.push({ label: `Option ${q.options.length + 1}` });
      changed();
      render();
    } }, 'Add option'));
    card.append(list);
    if (branchTypes.includes(q.type)) card.append(h('p', { class: 'muted fe-hint' }, 'Each answer can jump to a later section.'));
  }
  if (q.type === 'scale') {
    const min = h('select', { 'aria-label': 'From' }, h('option', { value: '0' }, '0'), h('option', { value: '1' }, '1'));
    min.value = String(q.min ?? 0);
    min.addEventListener('change', () => { q.min = +min.value; changed(); });
    const max = h('select', { 'aria-label': 'To' });
    for (let i = 2; i <= 10; i++) max.append(h('option', { value: String(i) }, String(i)));
    max.value = String(q.max || 5);
    max.addEventListener('change', () => { q.max = +max.value; changed(); });
    card.append(h('div', { class: 'row fe-scale' }, 'From', min, 'to', max));
  }
  card.append(conditionBox(q));
  card.append(h('div', { class: 'fe-qfoot' },
    bindCheck(q, 'required', 'Required'),
    h('span', { class: 'grow' }),
    h('button', { type: 'button', class: 'btn small light', title: 'Move up', 'aria-label': 'Move up', onclick: () => move(sec.questions, qi, -1) }, '↑'),
    h('button', { type: 'button', class: 'btn small light', title: 'Move down', 'aria-label': 'Move down', onclick: () => move(sec.questions, qi, 1) }, '↓'),
    h('button', { type: 'button', class: 'btn small light', onclick: () => {
      const copy = JSON.parse(JSON.stringify(q));
      copy.id = newID('q');
      sec.questions.splice(qi + 1, 0, copy);
      changed();
      render();
    } }, 'Duplicate'),
    h('button', { type: 'button', class: 'btn small light', onclick: () => { sec.questions.splice(qi, 1); changed(); render(); } }, 'Delete')));
  return card;
}

// "Show only if …": rules on earlier answers.
function conditionBox(q) {
  const prev = earlier(q);
  const box = h('div', { class: 'fe-cond' });
  const rules = (q.show && q.show.rules) || [];
  const addRule = () => {
    q.show = q.show || { rules: [] };
    const last = prev[prev.length - 1].q;
    q.show.rules.push({ q: last.id, op: last.options && last.options.length ? 'is' : 'answered', value: last.options && last.options.length ? last.options[0].label : '' });
    changed();
    render();
  };
  if (!rules.length) {
    box.append(h('button', { type: 'button', class: 'btn small light', disabled: !prev.length, onclick: addRule,
      title: prev.length ? 'Show this question only for some answers to earlier questions' : 'The first question is always shown' }, 'Show only if…'));
    return box;
  }
  box.classList.add('on');
  const head = h('div', { class: 'fe-condhead' }, h('b', {}, 'Show only if'));
  if (rules.length > 1) {
    const any = h('select', { 'aria-label': 'Match' }, h('option', { value: 'all' }, 'all of these are true'), h('option', { value: 'any' }, 'any of these is true'));
    any.value = q.show.any ? 'any' : 'all';
    any.addEventListener('change', () => { q.show.any = any.value === 'any'; changed(); });
    head.append(any);
  }
  box.append(head);
  rules.forEach((r, ri) => {
    const qsel = h('select', { 'aria-label': 'Earlier question', class: 'fe-rq' });
    for (const p of prev) qsel.append(h('option', { value: p.q.id }, `${p.si + 1}. ${qLabel(p.q)}`));
    const ref = prev.find((p) => p.q.id === r.q);
    if (!ref) qsel.append(h('option', { value: r.q }, '⚠ a question that is not before this one'));
    qsel.value = r.q;
    qsel.addEventListener('change', () => {
      r.q = qsel.value;
      const x = prev.find((p) => p.q.id === r.q);
      r.value = x && x.q.options && x.q.options.length ? x.q.options[0].label : '';
      changed();
      render();
    });
    const op = h('select', { 'aria-label': 'Condition' });
    for (const [v, l] of opList) op.append(h('option', { value: v }, l));
    op.value = r.op;
    op.addEventListener('change', () => { r.op = op.value; changed(); render(); });
    let val = null;
    if (r.op !== 'answered' && r.op !== 'empty') {
      const opts = ref && choiceTypes.includes(ref.q.type) && (r.op === 'is' || r.op === 'isnot') ? ref.q.options || [] : null;
      if (opts && opts.length) {
        val = h('select', { 'aria-label': 'Answer' });
        for (const o of opts) val.append(h('option', { value: o.label }, o.label));
        if (!opts.some((o) => o.label === r.value)) r.value = opts[0].label;
        val.value = r.value;
        val.addEventListener('change', () => { r.value = val.value; changed(); });
      } else {
        val = bind(r, 'value', { type: 'text', placeholder: 'answer', 'aria-label': 'Answer' });
      }
    }
    box.append(h('div', { class: 'fe-rule' }, qsel, op, val,
      h('button', { type: 'button', class: 'fe-x', title: 'Remove condition', 'aria-label': 'Remove condition', onclick: () => {
        q.show.rules.splice(ri, 1);
        if (!q.show.rules.length) delete q.show;
        changed();
        render();
      } }, '×')));
  });
  box.append(h('button', { type: 'button', class: 'btn small light', onclick: addRule }, 'Add condition'));
  return box;
}

function jumpLabel(sec, si) {
  const n = st.def.sections.length;
  if (sec.next === 'submit' || (!sec.next && si === n - 1)) return 'then submit';
  const j = st.def.sections.findIndex((s) => s.id === sec.next);
  return j > si ? `then section ${j + 1}` : `then section ${si + 2}`;
}

function sectionCard(sec, si) {
  const n = st.def.sections.length;
  const shut = collapsed.has(sec.id);
  const toggle = h('button', { type: 'button', class: 'fe-toggle', 'aria-expanded': String(!shut), title: shut ? 'Expand' : 'Collapse',
    onclick: () => { setCollapsed(sec.id, !shut); render(); } }, shut ? '▸' : '▾');
  if (shut) {
    const conds = sec.questions.filter((q) => q.show).length;
    const jumps = sec.questions.some((q) => branchTypes.includes(q.type) && (q.options || []).some((o) => o.goto));
    return h('div', { class: 'card fe-sec fe-shut' },
      h('div', { class: 'fe-sechead' }, toggle,
        h('b', { class: 'fe-open', onclick: () => { setCollapsed(sec.id, false); render(); } }, `Section ${si + 1}${sec.title ? ': ' + sec.title : ''}`),
        h('span', { class: 'grow' }),
        h('span', { class: 'muted' }, `${sec.questions.length} question${sec.questions.length === 1 ? '' : 's'}`
          + (conds ? ` · ${conds} conditional` : '') + (jumps ? ' · jumps' : '') + ` · ${jumpLabel(sec, si)}`)),
      sec.questions.length ? h('ol', { class: 'fe-summary', start: '1' }, ...sec.questions.map((q) => h('li', {}, qLabel(q),
        q.required ? h('span', { class: 'req' }, ' *') : null, q.show ? h('span', { class: 'badge' }, 'if …') : null))) : null);
  }
  const card = h('div', { class: 'card fe-sec' },
    h('div', { class: 'fe-sechead' },
      toggle,
      h('b', {}, `Section ${si + 1} of ${n}`),
      h('span', { class: 'grow' }),
      h('button', { type: 'button', class: 'btn small light', title: 'Move up', 'aria-label': 'Move section up', disabled: si === 0, onclick: () => move(st.def.sections, si, -1) }, '↑'),
      h('button', { type: 'button', class: 'btn small light', title: 'Move down', 'aria-label': 'Move section down', disabled: si === n - 1, onclick: () => move(st.def.sections, si, 1) }, '↓'),
      n > 1 ? h('button', { type: 'button', class: 'btn small light', onclick: () => {
        if (sec.questions.length && !confirm(`Delete section ${si + 1} with its ${sec.questions.length} question(s)?`)) return;
        st.def.sections.splice(si, 1);
        changed();
        render();
      } }, 'Delete section') : null),
    bind(sec, 'title', { type: 'text', placeholder: si === 0 ? 'Section title (optional)' : 'Section title', class: 'fe-sectitle', 'aria-label': 'Section title' }),
    bind(sec, 'description', { rows: 2, placeholder: 'Description (optional)', 'aria-label': 'Section description' }, 'textarea'));
  sec.questions.forEach((q, qi) => card.append(questionCard(sec, si, q, qi)));
  card.append(h('button', { type: 'button', class: 'btn small', onclick: () => {
    sec.questions.push({ id: newID('q'), type: 'text', label: '', required: false });
    changed();
    render();
    const inputs = root.querySelectorAll('.fe-sec')[si].querySelectorAll('.fe-label');
    if (inputs.length) inputs[inputs.length - 1].focus();
  } }, 'Add question'));
  card.append(h('div', { class: 'fe-after' }, h('span', { class: 'muted' }, 'After this section: '),
    jumpSelect(sec.next, si, si === n - 1 ? 'Submit the form' : 'Continue to the next section', (v) => { sec.next = v; })));
  return card;
}

function settingsCard() {
  const files = h('datalist', { id: 'fe-files' }, ...(st.files || []).map((f) => h('option', { value: f })));
  const access = h('select', {}, h('option', { value: 'public' }, 'Anyone with the link'), h('option', { value: 'users' }, 'Only people with an account here (their user name is recorded)'));
  access.value = st.access;
  access.addEventListener('change', () => { st.access = access.value; changed(); });
  return h('div', { class: 'card fe-set stack' },
    h('label', {}, 'Title', bind(st, 'title', { type: 'text', required: true, maxlength: 200 })),
    h('label', {}, 'Description (shown at the top)', bind(st, 'description', { rows: 3 }, 'textarea')),
    h('div', { class: 'frow' },
      h('label', { class: 'grow' }, 'Responses go into this spreadsheet in your Files', bind(st, 'target', { type: 'text', list: 'fe-files', placeholder: '/Forms/Survey.xlsx' })),
      h('label', {}, 'Sheet', bind(st, 'sheet', { type: 'text', maxlength: 31, placeholder: 'Responses' }))),
    files,
    h('p', { class: 'muted fe-note' }, 'The file is created when the first response comes in. In an existing file, each response becomes a new row below the header row; columns are matched by the question text.'),
    h('label', {}, 'Who can answer', access),
    bindCheck(st, 'open', 'Accepting responses'),
    bindCheck(st, 'notify', st.mailOn ? 'Email me about each response' : 'Email me about each response (needs outgoing email in Administration)'),
    h('label', {}, 'Thank-you message', bind(st, 'confirm', { rows: 2, placeholder: 'Thank you! Your response was recorded.' }, 'textarea')));
}

function render() {
  const scroll = window.scrollY;
  root.replaceChildren();
  const bar = h('div', { class: 'card fe-bar' },
    h('a', { href: base, class: 'muted' }, '← Forms'),
    h('b', { class: 'grow fe-title' }, st.title || 'Untitled form'),
    h('span', { id: 'fe-status', class: 'muted' + (statusErr ? ' bad' : '') }, status),
    h('a', { class: 'btn small light', href: `${base}responses?id=${st.id}` }, `${st.responses} response${st.responses === 1 ? '' : 's'}`),
    h('a', { class: 'btn small light', href: st.link, target: '_blank', rel: 'noopener' }, st.open ? 'Open form' : 'Preview'),
    st.def.sections.length > 1 ? h('button', { type: 'button', class: 'btn small light', onclick: () => {
      const all = st.def.sections.every((s) => collapsed.has(s.id));
      for (const s of st.def.sections) setCollapsed(s.id, !all);
      render();
    } }, st.def.sections.every((s) => collapsed.has(s.id)) ? 'Expand all' : 'Collapse all') : null,
    h('button', { type: 'button', class: 'btn small', onclick: save }, 'Save'));
  root.append(bar);
  if (st.pending) {
    root.append(h('div', { class: 'err' }, `${st.pending} response(s) could not be written to the file yet${st.lastError ? ': ' + st.lastError : ''}. `,
      h('a', { href: `${base}responses?id=${st.id}` }, 'See responses')));
  }
  root.append(h('div', { class: 'card fe-link' }, h('span', { class: 'muted' }, st.open ? 'Link to share: ' : 'Closed. Link once open: '),
    h('code', {}, st.link)));
  root.append(settingsCard());
  st.def.sections.forEach((s, i) => root.append(sectionCard(s, i)));
  root.append(h('div', { class: 'row', style: 'margin-bottom:16px' },
    h('button', { type: 'button', class: 'btn light', onclick: () => {
      st.def.sections.push({ id: newID('s'), title: '', questions: [] });
      changed();
      render();
    } }, 'Add section'),
    h('span', { class: 'grow' }),
    h('form', { method: 'post', action: `${base}api/delete`, onsubmit: (e) => {
      if (!confirm('Delete this form and its stored responses? The spreadsheet stays in your Files.')) e.preventDefault();
      else dirty = false;
    } }, h('input', { type: 'hidden', name: 'csrf', value: csrf }), h('input', { type: 'hidden', name: 'id', value: String(st.id) }),
    h('button', { class: 'btn danger' }, 'Delete form'))));
  window.scrollTo(0, scroll);
}

async function save() {
  setStatus('Saving…');
  try {
    const res = await fetch(`${base}api/save`, {
      method: 'POST', credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', requesttoken: csrf },
      body: JSON.stringify(st),
    });
    const out = await res.json().catch(() => null);
    if (!res.ok || !out || out.error) {
      setStatus((out && out.error) || `Saving failed (HTTP ${res.status})`, true);
      return;
    }
    st = out;
    dirty = false;
    status = 'Saved';
    statusErr = false;
    render();
  } catch (err) {
    setStatus('Saving failed: ' + err.message, true);
  }
}

document.addEventListener('keydown', (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key === 's') {
    e.preventDefault();
    save();
  }
});
window.addEventListener('beforeunload', (e) => {
  if (dirty) {
    e.preventDefault();
    e.returnValue = '';
  }
});

render();
