// Shows and hides questions of the form page as people answer, with the
// same rules as the server (model.go Rule.match). The server checks again
// and ignores answers to hidden questions.

const form = document.querySelector('.fm form');
const qs = [...form.querySelectorAll('.q[data-q]')];

function num(v) {
  const n = parseFloat(String(v).trim().replace(',', '.'));
  return Number.isFinite(n) && /^[-+]?[\d.,]+([eE][-+]?\d+)?$/.test(String(v).trim()) ? n : NaN;
}

function match(rule, answers) {
  const vals = answers.get(rule.q) || [];
  const want = (rule.value || '').trim();
  switch (rule.op) {
    case 'answered': return vals.length > 0;
    case 'empty': return vals.length === 0;
    case 'is':
    case 'isnot': {
      const is = vals.some((v) => v.trim().toLowerCase() === want.toLowerCase());
      return is === (rule.op === 'is');
    }
    case 'contains': return vals.some((v) => v.toLowerCase().includes(want.toLowerCase()));
    case 'gt':
    case 'lt': {
      if (!vals.length) return false;
      const x = num(vals[0]), y = num(want);
      if (Number.isNaN(x) || Number.isNaN(y)) return false;
      return rule.op === 'gt' ? x > y : x < y;
    }
  }
  return false;
}

function visible(cond, answers) {
  if (!cond || !cond.rules || !cond.rules.length) return true;
  return cond.any ? cond.rules.some((r) => match(r, answers)) : cond.rules.every((r) => match(r, answers));
}

function update() {
  // Answers in page order: earlier sections (hidden fields), then this one.
  const answers = new Map();
  for (const [name, value] of new FormData(form)) {
    if (!name.startsWith('a.') || String(value).trim() === '') continue;
    const id = name.slice(2);
    if (!answers.has(id)) answers.set(id, []);
    answers.get(id).push(String(value));
  }
  for (const el of qs) {
    const show = visible(el.dataset.show ? JSON.parse(el.dataset.show) : null, answers);
    el.hidden = !show;
    if (!show) answers.delete(el.dataset.q); // hidden answers don't count for later questions
  }
}

form.addEventListener('input', update);
form.addEventListener('change', update);
update();
