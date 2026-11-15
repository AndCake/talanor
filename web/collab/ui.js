// Small UI helpers shared by the editors.

export function statusText(s, detail) {
  switch (s) {
    case 'connecting': return 'Connecting…';
    case 'online': return 'All changes saved';
    case 'saved': return 'All changes saved';
    case 'unsaved': return 'Editing…';
    case 'saving': return 'Saving…';
    case 'readonly': return 'Read only';
    case 'offline': return 'Offline: changes are kept and sent when the connection is back';
    case 'error': return detail ? 'Error: ' + detail : 'Error';
  }
  return '';
}

function initials(name) {
  const parts = String(name || '?').trim().split(/\s+/);
  return ((parts[0] || '?')[0] + (parts.length > 1 ? parts[parts.length - 1][0] : '')).toUpperCase();
}

export function renderPeers(el, list) {
  if (!el) return;
  el.textContent = '';
  const seen = new Set();
  for (const p of list) {
    const name = p.user.name;
    if (seen.has(name)) continue;
    seen.add(name);
    const a = document.createElement('span');
    a.className = 'cb-peer';
    a.style.background = p.user.color;
    a.title = name + ' is here';
    a.textContent = initials(name);
    el.append(a);
  }
}
