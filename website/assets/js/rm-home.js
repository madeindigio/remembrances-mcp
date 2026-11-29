// Home page behaviour for the Remembrances redesign. No dependencies.
// - [data-rm-tabs]: buttons [data-rm-tab=i] show the panel [data-rm-panel=i].
// - [data-rm-copy]: copies the command of its panel to the clipboard.
// - .rm-reveal: sections fade in once when they enter the viewport.
// Without JavaScript every panel is shown and nothing is hidden.
(function () {
  'use strict';

  document.querySelectorAll('[data-rm-tabs]').forEach(function (group) {
    var tabs = group.querySelectorAll('[data-rm-tab]');
    var panels = group.querySelectorAll('[data-rm-panel]');
    function pick(i) {
      tabs.forEach(function (t) {
        var on = t.getAttribute('data-rm-tab') === i;
        t.classList.toggle('on', on);
        t.setAttribute('aria-pressed', on ? 'true' : 'false');
      });
      panels.forEach(function (p) {
        p.hidden = p.getAttribute('data-rm-panel') !== i;
      });
      group.querySelectorAll('[data-rm-copy]').forEach(reset);
    }
    tabs.forEach(function (t) {
      t.addEventListener('click', function () {
        pick(t.getAttribute('data-rm-tab'));
      });
    });
    pick('0');
  });

  function reset(btn) {
    var label = btn.querySelector('span');
    if (label && btn.dataset.labelCopy) label.textContent = btn.dataset.labelCopy;
  }

  document.querySelectorAll('[data-rm-copy]').forEach(function (btn) {
    var label = btn.querySelector('span');
    if (label) btn.dataset.labelCopy = label.textContent;
    btn.addEventListener('click', function () {
      var pre = btn.parentNode.querySelector('pre');
      if (!pre) return;
      var done = function () {
        if (label) label.textContent = btn.dataset.labelCopied || 'Copied';
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(pre.textContent).then(done, function () {});
      }
    });
  });

  var items = document.querySelectorAll('.rm-reveal');
  if (!('IntersectionObserver' in window)) {
    items.forEach(function (el) { el.classList.add('in'); });
    return;
  }
  var io = new IntersectionObserver(function (entries) {
    entries.forEach(function (e) {
      if (!e.isIntersecting) return;
      e.target.classList.add('in');
      io.unobserve(e.target);
    });
  }, { threshold: 0.1 });
  items.forEach(function (el) { io.observe(el); });
})();
