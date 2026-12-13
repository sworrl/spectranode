'use strict';
// Start once every script has loaded (views register themselves first).
initGfxBadge();
AUDIO.init();
loadAll().catch(e => { $('tiles').replaceChildren(h('div', { class: 'card' }, 'Couldn’t reach the hub API. Check that the hub is up, then reload. Error: ' + e.message)); })
  .finally(() => { if (location.hash.startsWith('#d/')) { D.back = '#home'; detailFromHash(); } });
connectEvents();
initSW();
