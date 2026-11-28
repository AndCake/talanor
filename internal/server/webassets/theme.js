// Talanor theme: loaded as a classic script in <head> of every page so the
// saved theme applies before the first paint. Dark is the default.
//
// - <html data-theme="dark|light|system"> from localStorage, synced between
//   tabs; the theme-color meta follows.
// - Buttons with data-theme-toggle cycle dark → light → system. The switch
//   is a circle that grows from the button (View Transitions, when the
//   browser has them and motion is welcome).
// - While the next page loads, html.t-leaving shows a beam along the top.
(function () {
  'use strict';
  var KEY = 'talanor.theme';
  var ORDER = ['dark', 'light', 'system'];
  var root = document.documentElement;

  function stored() {
    try {
      var v = localStorage.getItem(KEY);
      return ORDER.indexOf(v) >= 0 ? v : 'dark';
    } catch (e) {
      return 'dark';
    }
  }
  function isLight(mode) {
    return mode === 'light' || (mode === 'system' && window.matchMedia && matchMedia('(prefers-color-scheme: light)').matches);
  }
  function apply(mode) {
    root.setAttribute('data-theme', mode);
    root.setAttribute('data-scheme', isLight(mode) ? 'light' : 'dark');
    var color = isLight(mode) ? '#1F3156' : '#131D31'; // the app bar
    var metas = document.querySelectorAll('meta[name="theme-color"]');
    for (var i = 0; i < metas.length; i++) metas[i].setAttribute('content', color);
    var buttons = document.querySelectorAll('[data-theme-toggle]');
    var next = ORDER[(ORDER.indexOf(mode) + 1) % ORDER.length];
    var names = { dark: 'Dark', light: 'Light', system: 'Same as the device' };
    for (var j = 0; j < buttons.length; j++) {
      var label = 'Theme: ' + names[mode] + '. Switch to ' + names[next].toLowerCase();
      buttons[j].setAttribute('title', label);
      buttons[j].setAttribute('aria-label', label);
    }
  }
  apply(stored());

  var ICON = '<svg viewBox="0 0 24 24" aria-hidden="true">' +
    '<mask id="t-moon-mask"><rect x="-6" y="-6" width="36" height="36" fill="#fff"/><circle class="t-moon-cut" cx="19" cy="5" r="6" fill="#000"/></mask>' +
    '<circle class="t-sun-core" cx="12" cy="12" r="4" fill="currentColor" stroke="none" mask="url(#t-moon-mask)"/>' +
    '<g class="t-sun-rays"><path d="M12 2.5v2M12 19.5v2M2.5 12h2M19.5 12h2M5.3 5.3l1.4 1.4M17.3 17.3l1.4 1.4M5.3 18.7l1.4-1.4M17.3 6.7l1.4-1.4"/></g>' +
    '<text class="t-auto" x="18.5" y="23" text-anchor="middle">A</text></svg>';

  function switchTo(mode, from) {
    var reduce = window.matchMedia && matchMedia('(prefers-reduced-motion: reduce)').matches;
    var save = function () {
      try { localStorage.setItem(KEY, mode); } catch (e) { /* private mode: this page only */ }
      apply(mode);
    };
    if (!document.startViewTransition || reduce || isLight(mode) === isLight(root.getAttribute('data-theme'))) {
      save();
      return;
    }
    var r = from.getBoundingClientRect();
    var x = r.left + r.width / 2, y = r.top + r.height / 2;
    var radius = Math.hypot(Math.max(x, innerWidth - x), Math.max(y, innerHeight - y));
    var t = document.startViewTransition(save);
    t.ready.then(function () {
      root.animate({ clipPath: ['circle(0px at ' + x + 'px ' + y + 'px)', 'circle(' + radius + 'px at ' + x + 'px ' + y + 'px)'] },
        { duration: 560, easing: 'cubic-bezier(.2,.8,.2,1)', pseudoElement: '::view-transition-new(root)' });
    }).catch(function () {});
  }

  function wire() {
    var buttons = document.querySelectorAll('[data-theme-toggle]');
    for (var i = 0; i < buttons.length; i++) {
      var b = buttons[i];
      if (b.dataset.themeWired) continue;
      b.dataset.themeWired = '1';
      if (!b.firstElementChild) b.innerHTML = ICON;
      b.addEventListener('click', function (e) {
        var cur = root.getAttribute('data-theme') || 'dark';
        switchTo(ORDER[(ORDER.indexOf(cur) + 1) % ORDER.length], e.currentTarget);
      });
    }
    apply(root.getAttribute('data-theme') || stored());
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', wire);
  else wire();

  window.addEventListener('storage', function (e) { if (e.key === KEY) apply(stored()); });
  if (window.matchMedia) {
    var mq = matchMedia('(prefers-color-scheme: light)');
    var onChange = function () { if (root.getAttribute('data-theme') === 'system') apply('system'); };
    if (mq.addEventListener) mq.addEventListener('change', onChange);
  }

  // --- navigation beam ---
  var leaveTimer = 0;
  function leaving() {
    root.classList.add('t-leaving');
    clearTimeout(leaveTimer);
    // Downloads and links answered with 204 never unload the page.
    leaveTimer = setTimeout(function () { root.classList.remove('t-leaving'); }, 6000);
  }
  window.addEventListener('pageshow', function () { root.classList.remove('t-leaving'); });
  document.addEventListener('click', function (e) {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var a = e.target.closest && e.target.closest('a[href]');
    if (!a || a.target && a.target !== '_self' || a.hasAttribute('download')) return;
    var url;
    try { url = new URL(a.href, location.href); } catch (err) { return; }
    if (url.origin !== location.origin || !/^https?:$/.test(url.protocol)) return;
    if (url.pathname === location.pathname && url.search === location.search && url.hash) return;
    // Pages that handle the click themselves call preventDefault.
    setTimeout(function () { if (!e.defaultPrevented) leaving(); }, 0);
  });
  document.addEventListener('submit', function (e) {
    var f = e.target;
    if (f.target && f.target !== '_self') return;
    setTimeout(function () { if (!e.defaultPrevented) leaving(); }, 0);
  });
})();
