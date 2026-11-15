// Slides: presentations written as Markdown. Slides are separated by a
// horizontal line ("---"); a paragraph starting with "Note:" begins the
// speaker notes of a slide. The text is edited together in the Documents
// editor, next to a live preview; "Present" shows the slides full screen,
// with an optional presenter window (notes, next slide, timer).
import { DOMSerializer, Fragment } from 'prosemirror-model';
import { TextSelection } from 'prosemirror-state';
import { schema } from '../docs/schema.js';
import { mountEditor } from '../docs/editor.js';

const NOTE_RE = /^notes?:\s*/i;
const W = 1280, H = 720;

/** Splits a ProseMirror document into slides: [{from, to, nodes, notes}]. */
export function splitSlides(doc) {
  const slides = [];
  let cur = { from: 0, to: 0, nodes: [], notes: [] };
  let inNotes = false;
  doc.forEach((node, offset) => {
    if (node.type.name === 'horizontal_rule') {
      cur.to = offset;
      slides.push(cur);
      cur = { from: offset + node.nodeSize, to: 0, nodes: [], notes: [] };
      inNotes = false;
      return;
    }
    if (!inNotes && node.type.name === 'paragraph' && NOTE_RE.test(node.textContent)) inNotes = true;
    (inNotes ? cur.notes : cur.nodes).push(node);
  });
  cur.to = doc.content.size;
  slides.push(cur);
  return slides;
}

export function notesText(slide) {
  return slide.notes.map((n, i) => (i === 0 ? n.textContent.replace(NOTE_RE, '') : n.textContent)).join('\n\n');
}

const serializer = DOMSerializer.fromSchema(schema);

/** Renders a slide at its full size (W x H). */
function renderSlide(slide) {
  const el = document.createElement('div');
  el.className = 'sl-slide';
  const nodes = slide.nodes;
  const kinds = nodes.map((n) => n.type.name);
  // A slide with only a top-level heading (and maybe a line below) is a title slide.
  if (nodes.length && nodes.length <= 2 && kinds[0] === 'heading' && nodes[0].attrs.level === 1 &&
      (nodes.length === 1 || kinds[1] === 'paragraph')) el.classList.add('title');
  if (!nodes.length) el.classList.add('empty');
  el.append(serializer.serializeFragment(Fragment.fromArray(nodes), { document }));
  for (const a of el.querySelectorAll('a')) a.target = '_blank';
  return el;
}

/** A slide scaled to the width of its box. */
function scaled(slide, width) {
  const box = document.createElement('div');
  box.className = 'sl-box';
  box.style.width = width + 'px';
  box.style.height = (width * H) / W + 'px';
  const s = renderSlide(slide);
  s.style.transform = 'scale(' + width / W + ')';
  box.append(s);
  return box;
}

function fit(el, slide, maxW, maxH) {
  const scale = Math.min(maxW / W, maxH / H);
  el.textContent = '';
  const s = renderSlide(slide);
  s.style.transform = 'scale(' + scale + ')';
  const box = document.createElement('div');
  box.className = 'sl-box';
  box.style.width = W * scale + 'px';
  box.style.height = H * scale + 'px';
  box.append(s);
  el.append(box);
}

function start() {
  const app = document.getElementById('ed-app');
  if (!app) return;
  const strip = document.getElementById('sl-strip');
  const stage = document.getElementById('sl-stage');
  const counter = document.getElementById('sl-counter');
  let view = null, slides = [], current = 0, pending = false;

  function currentIndex(state) {
    const pos = state.selection.from;
    const i = slides.findIndex((s) => pos >= s.from && pos <= s.to);
    return i < 0 ? 0 : i;
  }

  function render() {
    pending = false;
    if (!view) return;
    slides = splitSlides(view.state.doc);
    current = Math.min(currentIndex(view.state), slides.length - 1);
    strip.textContent = '';
    slides.forEach((sl, i) => {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = 'sl-thumb' + (i === current ? ' on' : '');
      b.title = 'Slide ' + (i + 1);
      const n = document.createElement('span');
      n.textContent = i + 1;
      b.append(n, scaled(sl, 176));
      b.addEventListener('click', () => goToSlide(i));
      strip.append(b);
    });
    const on = strip.children[current];
    if (on) on.scrollIntoView({ block: 'nearest' });
    fit(stage, slides[current], stage.clientWidth - 2, Math.max(160, stage.clientHeight - 2));
    counter.textContent = 'Slide ' + (current + 1) + ' of ' + slides.length;
    if (show) show.update();
  }

  function schedule() {
    if (pending) return;
    pending = true;
    requestAnimationFrame(render);
  }

  function goToSlide(i) {
    const sl = slides[i];
    if (!sl || !view) return;
    const pos = Math.min(sl.from + 1, view.state.doc.content.size);
    view.dispatch(view.state.tr.setSelection(TextSelection.near(view.state.doc.resolve(pos))).scrollIntoView());
    view.focus();
  }

  function addSlide() {
    if (!view || !view.editable) return;
    const sl = slides[current] || slides[slides.length - 1];
    const at = sl.to;
    const heading = schema.nodes.heading.create({ level: 2 }, schema.text('New slide'));
    const tr = view.state.tr.insert(at, [schema.nodes.horizontal_rule.create(), heading]);
    const pos = at + 1 + 1; // inside the new heading
    tr.setSelection(TextSelection.create(tr.doc, pos, pos + 'New slide'.length)).scrollIntoView();
    view.dispatch(tr);
    view.focus();
  }

  // --- presenting ---

  let show = null;

  function present(from, withPresenter) {
    if (show) return;
    let i = from;
    const overlay = document.createElement('div');
    overlay.className = 'sl-present';
    overlay.tabIndex = 0;
    document.body.append(overlay);
    let presenter = null;
    const t0 = Date.now();

    const draw = () => {
      i = Math.max(0, Math.min(i, slides.length - 1));
      fit(overlay, slides[i], innerWidth, innerHeight);
      if (presenter && !presenter.closed) drawPresenter();
    };
    const go = (d) => {
      i += d;
      draw();
    };
    const end = () => {
      clearInterval(timer);
      removeEventListener('keydown', onKey, true);
      removeEventListener('resize', draw);
      if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
      overlay.remove();
      if (presenter && !presenter.closed) presenter.close();
      show = null;
      goToSlide(i);
    };
    const onKey = (e) => {
      const k = e.key;
      if (['ArrowRight', 'ArrowDown', 'PageDown', ' ', 'Enter', 'n'].includes(k)) go(1);
      else if (['ArrowLeft', 'ArrowUp', 'PageUp', 'Backspace', 'p'].includes(k)) go(-1);
      else if (k === 'Home') go(-i);
      else if (k === 'End') go(slides.length);
      else if (k === 'Escape') end();
      else if (k === 's') openPresenter();
      else return;
      e.preventDefault();
      e.stopPropagation();
    };

    function openPresenter() {
      if (presenter && !presenter.closed) return presenter.focus();
      presenter = window.open('', 'gonext-presenter', 'width=1100,height=720');
      if (!presenter) return;
      const d = presenter.document;
      d.title = 'Presenter view';
      d.body.innerHTML = '';
      for (const link of document.querySelectorAll('link[rel=stylesheet]')) {
        const l = d.createElement('link');
        l.rel = 'stylesheet';
        l.href = link.href;
        d.head.append(l);
      }
      d.body.className = 'sl-presenter-body';
      d.body.innerHTML = '<div class="sl-pv"><div class="sl-pv-main"><div class="sl-pv-cur"></div></div>' +
        '<div class="sl-pv-side"><div class="sl-pv-bar"><b class="sl-pv-time">0:00</b><span class="sl-pv-n"></span></div>' +
        '<div class="sl-pv-label">Next</div><div class="sl-pv-next"></div><div class="sl-pv-label">Notes</div><div class="sl-pv-notes"></div>' +
        '<div class="sl-pv-btns"><button type="button" data-d="-1">Previous</button><button type="button" data-d="1">Next</button></div></div></div>';
      presenter.addEventListener('keydown', onKey, true);
      d.querySelectorAll('[data-d]').forEach((b) => b.addEventListener('click', () => go(+b.dataset.d)));
      presenter.addEventListener('resize', drawPresenter);
      drawPresenter();
    }

    function drawPresenter() {
      const d = presenter.document;
      const cur = d.querySelector('.sl-pv-cur');
      if (!cur) return;
      const sideW = Math.min(360, presenter.innerWidth * 0.34);
      fitIn(d, cur, slides[i], presenter.innerWidth - sideW - 48, presenter.innerHeight - 40);
      const next = d.querySelector('.sl-pv-next');
      next.textContent = '';
      if (slides[i + 1]) fitIn(d, next, slides[i + 1], sideW - 8, 400);
      else next.textContent = 'End of the presentation';
      d.querySelector('.sl-pv-notes').textContent = notesText(slides[i]) || 'No notes.';
      d.querySelector('.sl-pv-n').textContent = 'Slide ' + (i + 1) + ' / ' + slides.length;
    }

    // Nodes built here are adopted by the presenter window when appended.
    const fitIn = (d, el, slide, maxW, maxH) => fit(el, slide, maxW, maxH);

    const timer = setInterval(() => {
      if (!presenter || presenter.closed) return;
      const s = Math.floor((Date.now() - t0) / 1000);
      const el = presenter.document.querySelector('.sl-pv-time');
      if (el) el.textContent = Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
    }, 1000);

    overlay.addEventListener('click', (e) => go(e.clientX < innerWidth / 4 ? -1 : 1));
    addEventListener('keydown', onKey, true);
    addEventListener('resize', draw);
    if (overlay.requestFullscreen) overlay.requestFullscreen().catch(() => {});
    document.addEventListener('fullscreenchange', function f() {
      if (!document.fullscreenElement && show) {
        document.removeEventListener('fullscreenchange', f);
        end();
      }
    });
    overlay.focus();
    show = { update: draw };
    draw();
    if (withPresenter) openPresenter();
  }

  document.getElementById('sl-present').addEventListener('click', () => present(current));
  // The presenter window opens from the click, so pop-up blockers allow it.
  document.getElementById('sl-presenter').addEventListener('click', () => present(current, true));
  const add = document.getElementById('sl-add');
  if (add) add.addEventListener('click', addSlide);
  addEventListener('resize', schedule);

  mountEditor({
    noConvert: true,
    noPrint: true,
    onChange: (v) => {
      view = v;
      schedule();
    },
  });
}

if (typeof document !== 'undefined') start();
