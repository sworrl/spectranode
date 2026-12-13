'use strict';
// Network status (online, or local only on radio) and the Settings view:
// track retention and the optional online extras.

const NET = { state: null, err: null };
async function loadNet() {
  try { NET.state = await api('api/net'); NET.err = null; } catch (e) { NET.state = null; NET.err = e.message; }
  const b = $('netbadge'); if (!b) return;
  const on = NET.state?.online;
  b.classList.toggle('on', !!on); b.classList.toggle('off', NET.state && !on);
  b.querySelector('span').textContent = !NET.state ? 'Network ?' : on ? 'Online' : 'Local only (radio)';
  b.title = NET.state ? `Checked ${fmtTimeS(NET.state.checked)} · ${NET.state.probes?.filter(p => p.ok).length || 0}/${NET.state.probes?.length || 0} probes answered` : 'network check unavailable';
  if (VIEWS.home?.on) renderTiles();
}
DETAIL.net = async () => {
  await loadNet();
  const s = NET.state;
  $('d-title').replaceChildren(s?.online ? 'Online' : 'Local only (radio)');
  $('d-body').replaceChildren(
    h('p', {}, s?.online
      ? 'The station appears to be online. Hard data (aircraft, signals, passes, weather) still comes only from our radios. Online extras like aircraft photos get fetched and cached for offline use, as Settings allow.'
      : 'No internet right now, as far as the station can tell. Everything it shows comes from its own radios. Online extras wait until it’s back, and anything cached earlier keeps working.'),
    s ? h('table', { class: 'tbl' }, h('thead', {}, h('tr', {}, h('th', {}, 'Probe'), h('th', {}, 'Result'), h('th', {}, 'Time'))),
      h('tbody', {}, ...(s.probes || []).map(p => h('tr', {}, h('td', { class: 'mono' }, p.target), h('td', {}, pill(p.ok ? 'answered' : 'no answer', p.ok ? 'ok' : 'bad')), h('td', {}, p.ok ? p.ms + ' ms' : '—')))))
      : h('p', { class: 'muted' }, 'The network check isn’t available: ' + NET.err),
    s ? h('p', { class: 'small muted' }, `Last checked ${fmtFull(s.checked)}.`) : '');
};

view('settings', {
  enter() { this.load(); this.every(() => this.stats(), 30000); },
  async load() {
    try { this.s = await api('api/settings'); this.err = null; } catch (e) { this.s = null; this.err = /404/.test(e.message) ? 'Settings aren’t available on this console yet.' : e.message; }
    this.form();
  },
  form() {
    const host = $('set-form');
    if (!this.s) { host.replaceChildren(h('div', { class: 'empty' }, this.err || 'Loading…')); return; }
    const t = this.s.tracks || {}, x = this.s.extras || {};
    const photos = x.precache ? 'precache' : (x.photos || 'on view');
    host.replaceChildren(h('form', { class: 'set-grid', onsubmit: (e) => this.save(e) },
      h('fieldset', {}, h('legend', {}, 'Track history'),
        h('p', { class: 'small muted' }, 'Every position our receivers hear is kept. Leave these at 0 to keep everything, forever, at full detail.'),
        h('label', { class: 'fl' }, 'Keep for (days, 0 = forever)', h('input', { name: 'retention_days', type: 'number', min: 0, step: 1, value: t.retention_days ?? 0 })),
        h('label', { class: 'fl' }, 'Size cap (GB, 0 = no cap, oldest goes first)', h('input', { name: 'max_gb', type: 'number', min: 0, step: 0.5, value: t.max_gb ?? 0 })),
        h('label', { class: 'fl' }, 'Thin tracks older than (days, 0 = never)', h('input', { name: 'thin_after_days', type: 'number', min: 0, step: 1, value: t.thin_after_days ?? 0 }),
          h('small', { class: 'muted' }, 'Thinning drops points on straight, level legs to save space. It’s lossy and off by default.'))),
      h('fieldset', {}, h('legend', {}, 'Online extras'),
        h('p', { class: 'small muted' }, 'Fetched only when the station is online, and cached on disk so they keep working offline. Positions and tracks never come from the internet.'),
        h('div', { class: 'idle-opts' }, ...[['off', 'Off', 'Never fetch photos. The type silhouette is shown.'], ['on view', 'When viewed', 'Fetch a photo when you open an aircraft (Planespotters, then JetPhotos).'], ['precache', 'Precache', 'Fetch photos for every aircraft received, slowly in the background.']]
          .map(([v, n, d]) => h('label', { class: 'idle-opt' }, h('input', { type: 'radio', name: 'photos', value: v, checked: photos === v }), h('div', {}, h('b', {}, 'Aircraft photos: ' + n), h('div', { class: 'small muted' }, d)))))),
      h('div', { class: 'row gap' }, h('button', { class: 'btn primary' }, 'Save'), h('span', { class: 'small muted', id: 'set-msg' }))));
    this.stats();
  },
  async save(e) {
    e.preventDefault();
    const f = new FormData(e.target), photos = f.get('photos');
    const body = { ...this.s, tracks: { ...this.s.tracks, retention_days: +f.get('retention_days'), max_gb: +f.get('max_gb'), thin_after_days: +f.get('thin_after_days') },
      extras: { ...this.s.extras, photos, precache: photos === 'precache' } };
    try { this.s = await api('api/settings', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }); $('set-msg').textContent = 'Saved.'; }
    catch (err) { $('set-msg').textContent = 'Not saved: ' + err.message; }
  },
  async stats() {
    const [ts, ph] = await Promise.all([api('api/tracks/stats').catch(e => ({ err: e.message })), api('api/aircraft/photos').catch(() => null)]);
    const rows = [];
    if (ts.err) rows.push(h('div', { class: 'empty' }, /404/.test(ts.err) ? 'The track store isn’t available yet.' : ts.err));
    else {
      // A fix kept naively (time, lat, lon, alt, speed, track, vertical rate
      // as 8-byte numbers) is 56 bytes; the ratio shows what the store saves.
      const ratio = ts.bytes_per_point ? 56 / ts.bytes_per_point : null;
      rows.push(h('div', { class: 'statrow' },
        h('div', {}, h('div', { class: 'v' }, (ts.points || 0).toLocaleString()), h('div', { class: 'k' }, 'positions stored')),
        h('div', {}, h('div', { class: 'v' }, (ts.aircraft || 0).toLocaleString()), h('div', { class: 'k' }, 'aircraft')),
        h('div', {}, h('div', { class: 'v' }, fmtBytes(ts.bytes)), h('div', { class: 'k' }, `${ts.files ?? '—'} files`)),
        h('div', {}, h('div', { class: 'v' }, ts.bytes_per_point ? ts.bytes_per_point.toFixed(1) + ' B' : '—'), h('div', { class: 'k' }, 'per position')),
        h('div', {}, h('div', { class: 'v' }, ratio ? ratio.toFixed(1) + '×' : '—'), h('div', { class: 'k' }, 'smaller than 56 B raw'))),
        h('p', { class: 'small muted' }, ts.oldest ? `From ${fmtFull(ts.oldest)} to ${fmtFull(ts.newest)}.` : 'Nothing stored yet.'));
    }
    if (ph) rows.push(h('p', { class: 'small' }, `Photo cache: ${ph.photos} photos, ${fmtBytes(ph.bytes)}${ph.none_found ? `, ${ph.none_found} registrations with no photo anywhere` : ''}. Mode: ${ph.mode}. ${ph.online ? 'Online' : 'Offline: fetching waits until the station is online.'}${ph.queued ? ` ${ph.queued} queued.` : ''}`));
    $('set-stats').replaceChildren(...rows);
  },
});

loadNet();
setInterval(loadNet, 30000);
