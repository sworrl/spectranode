'use strict';
// Transmit tests: key up a handheld and check the station hears it, how
// strong, and what whisper makes of it. The scanner does the work
// (/api/scanner/test): it borrows a dongle for a few minutes, scans the
// service or holds the frequency, records and transcribes every hit, then
// puts the scanner and the dongle's task back the way they were.

const TT = { presets: [], data: null, pick: 'frs', err: null };

view('tests', {
  enter() {
    if (!TT.presets.length) api('api/scanner/test/presets').then(p => { TT.presets = p; this.draw(); }).catch(e => { TT.err = e.message; this.draw(); });
    this.every(() => this.poll(), 2000);
    this.every(async () => { await loadSched(); }, 60000);
  },
  async poll() {
    // fast while a test runs, every 15 s otherwise
    if (!TT.data?.active && this.lastSlow && Date.now() - this.lastSlow < 15000) { this.tick(); return; }
    this.lastSlow = Date.now();
    try { [TT.data] = await Promise.all([api('api/scanner/test'), loadSDR()]); TT.err = null; } catch (e) { TT.err = e.message; }
    this.draw();
  },
  // between polls only the countdown moves
  tick() { const c = $('tt-left'); if (c && TT.data?.active) c.textContent = left(TT.data.active.ends); },
  draw() {
    if (!$('tt-body')) return;
    const a = TT.data?.active;
    $('tt-body').replaceChildren(a ? this.running(a) : this.setup(), this.results());
  },
  setup() {
    const ds = LIVE.sdr?.dongles || [];
    const p = TT.presets.find(x => x.id === TT.pick) || TT.presets[0];
    const form = h('form', { class: 'tt-form', onsubmit: (ev) => { ev.preventDefault(); this.start(new FormData(ev.target)); } },
      h('div', { class: 'tt-presets', role: 'radiogroup', 'aria-label': 'What to test' }, ...TT.presets.map(x => h('label', { class: 'tt-preset' + (x.id === TT.pick ? ' on' : '') },
        h('input', { type: 'radio', name: 'preset', value: x.id, checked: x.id === TT.pick, onchange: () => { TT.pick = x.id; this.draw(); } }),
        h('b', {}, x.name), h('span', { class: 'small muted' }, x.categories ? `scans ${x.categories.map(c => c.toUpperCase()).join(' and ')}` : x.freq_hz ? `holds ${fmtF(x.freq_hz)}` : 'you pick the frequency')))),
      p ? h('div', { class: 'tt-tip' }, h('p', {}, p.tip), h('p', { class: 'small muted' }, p.licence)) : '',
      TT.pick === 'custom' ? h('div', { class: 'row gap wrap tt-custom' },
        h('label', {}, h('span', { class: 'small muted' }, 'Frequency, MHz'), h('input', { name: 'mhz', type: 'number', inputmode: 'decimal', step: '0.0001', min: 24, max: 1766, required: true, placeholder: '462.5625' })),
        h('label', {}, h('span', { class: 'small muted' }, 'Mode'), h('select', { name: 'mode' }, ...['NFM', 'WFM', 'AM', 'USB', 'LSB'].map(m => h('option', { value: m }, m))))) : '',
      typeof hwTxPicker === 'function' ? hwTxPicker() : '', // which handheld is transmitting (hardware.js)
      h('div', { class: 'row gap wrap tt-opts' },
        h('label', {}, h('span', { class: 'small muted' }, 'Radio'), h('select', { name: 'device' }, ...ds.map(d => h('option', { value: d.id, selected: d.assign?.passes }, `${d.assign?.label || d.id} (${d.id})`)))),
        h('label', {}, h('span', { class: 'small muted' }, 'How long'), h('select', { name: 'minutes' }, ...[2, 5, 10, 15, 30].map(m => h('option', { value: m, selected: m === 10 }, `${m} min`))))),
      this.passWarning(),
      h('div', { class: 'row gap' }, h('button', { class: 'btn primary', type: 'submit' }, 'Start the test'), h('span', { class: 'small muted', id: 'tt-msg' }, TT.err || '')));
    return h('div', { class: 'card' }, h('h2', {}, 'New test'), form);
  },
  // a pass inside the test window takes the radio away for its duration
  passWarning() {
    const now = Date.now(), soon = now + 30 * 60e3;
    const p = (LIVE.sched || []).find(x => { const s = new Date(x.start || x.aos); return s > now && s < soon; });
    return p ? h('p', { class: 'tt-warn small' }, `Heads up: the ${p.name} pass at ${fmtTime(p.start || p.aos)} takes the satellite radio for about ${Math.round((new Date(p.stop || p.los) - new Date(p.start || p.aos)) / 60e3)} min. Test on the other radio, or before or after it.`) : '';
  },
  async start(fd) {
    const body = { preset: fd.get('preset') || TT.pick, device: fd.get('device'), minutes: +fd.get('minutes') };
    if (body.preset === 'custom') { body.freq_hz = Math.round(parseFloat(fd.get('mhz')) * 1e6); body.mode = fd.get('mode'); }
    try {
      await api('api/scanner/test', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      this.lastSlow = 0; await this.poll();
    } catch (e) { const m = $('tt-msg'); if (m) m.textContent = 'Could not start: ' + e.message; }
  },
  async stop() {
    try { await api('api/scanner/test', { method: 'DELETE' }); } catch (e) { toast('Could not stop: ' + e.message, '#ed4245'); }
    this.lastSlow = 0; await this.poll();
  },
  running(a) {
    const d = (LIVE.sdr?.dongles || []).find(x => x.id === a.device), w = d?.worker || {};
    const hits = TT.data?.hits || [];
    const what = a.categories?.length ? `${a.name}, scanning every channel` : `holding ${fmtF(a.freq_hz)} ${a.mode || ''}`;
    const tuned = w.channel?.name ? `${w.channel.name} ${fmtF(w.freq_hz)}` : w.freq_hz ? fmtF(w.freq_hz) : '—';
    return h('div', { class: 'card tt-live' },
      h('div', { class: 'row between' }, h('h2', {}, 'Listening'), h('button', { class: 'btn', type: 'button', onclick: () => this.stop() }, 'Stop the test')),
      h('div', { class: 'tt-now' },
        h('div', {}, h('small', {}, 'Test'), h('b', {}, what)),
        h('div', {}, h('small', {}, 'Radio'), h('b', {}, d?.assign?.label || a.device)),
        typeof hwTxRadio === 'function' && HW[hwTxRadio()] ? h('div', {}, h('small', {}, 'Keying'), h('b', { class: 'hw-tt-key' }, hwIcon(HW[hwTxRadio()].icon, 'g'), ' ', HW[hwTxRadio()].short)) : '',
        h('div', {}, h('small', {}, 'Time left'), h('b', { id: 'tt-left' }, left(a.ends))),
        h('div', {}, h('small', {}, w.state === 'capturing' ? 'Locked on' : 'Tuned to'), h('b', {}, tuned)),
        h('div', {}, h('small', {}, 'Signal'), w.snr_db ? h('b', {}, `${w.snr_db.toFixed(1)} dB`) : h('b', { class: 'muted' }, 'quiet')),
        h('div', {}, h('small', {}, 'Heard so far'), h('b', {}, hits.length))),
      h('div', { class: 'tt-meter', style: `--v:${Math.min(1, (w.snr_db || 0) / 40)}`, 'aria-hidden': 'true' }, h('i')),
      typeof ttLiveFFT === 'function' ? ttLiveFFT(a) : '',
      h('p', { class: 'small muted' }, 'Key up and talk for about 10 seconds. Each catch shows below as soon as it ends, and the transcript follows a few seconds later.'));
  },
  results() {
    const d = TT.data, t = d?.active || d?.last, hits = d?.hits || [];
    if (!t) return h('div', { class: 'card' }, h('h2', {}, 'Results'), h('div', { class: 'empty' }, 'No test run yet. Pick one above, then key up your radio.'));
    const best = hits.reduce((m, x) => Math.max(m, x.peak_snr_db || 0), 0);
    const short = hits.filter(x => x.duration_s < 3).length;
    const chans = [...new Set(hits.map(x => x.name || fmtF(x.freq_hz)))];
    const done = !d.active;
    return h('div', { class: 'card' },
      h('h2', {}, done ? 'Last test' : 'Catches', h('span', { class: 'small muted' }, `${t.name} on ${t.device} · ${fmtTime(t.started)}${t.stopped ? '–' + fmtTime(t.stopped) + ' · ' + t.stop_reason : ''}`)),
      hits.length ? h('div', { class: 'tt-sum' },
        h('span', {}, h('b', {}, hits.length), ' caught'), h('span', {}, 'best ', h('b', {}, best.toFixed(0) + ' dB')), h('span', {}, chans.join(', '))) : '',
      short ? h('p', { class: 'tt-warn small' }, `${short} catch${short > 1 ? 'es were' : ' was'} under 3 seconds. That usually means the radio unkeyed early, or the battery sagged and it dropped out on transmit.`) : '',
      hits.length ? h('div', { class: 'tt-hits' }, ...hits.map(x => h('div', { class: 'tt-hit' },
        h('div', { class: 'row between' }, h('b', {}, x.name || fmtF(x.freq_hz)), h('span', { class: 'mono small' }, fmtTimeS(x.start))),
        h('div', { class: 'small muted mono' }, `${fmtF(x.freq_hz)} · ${x.duration_s.toFixed(1)} s · ${x.snr_db.toFixed(1)} dB avg, ${x.peak_snr_db.toFixed(1)} peak · ${endWhy(x.end_reason)}`),
        typeof ttHitFFT === 'function' ? ttHitFFT(x) : '',
        typeof cleanBlock === 'function' ? cleanBlock(x) : '',
        x.audio ? h('audio', { controls: true, preload: 'none', src: 'api/scanner/audio/' + encodeURIComponent(x.audio) }) : '',
        h('p', { class: 'tt-tx' + (x.transcript ? '' : ' muted') }, x.transcript || { queued: 'Transcribing…', failed: 'Transcription failed.', off: 'Transcription is off.' }[x.transcript_status] || (x.duration_s < 1.5 ? 'Too short to transcribe.' : 'Waiting for the transcript…')),
        h('a', { class: 'small', href: '#d/hit/' + encodeURIComponent(x.id), onclick: (e) => { e.preventDefault(); openDetail('hit', x.id); } }, 'spectrum, audio FFT and measurements'))))
        : h('div', { class: 'empty' }, done ? 'Nothing was heard during that test. Check the radio is on the right channel and the antenna is on, and that it actually keys (the TX light).' : 'Nothing yet.'));
  },
});

function left(t) {
  const s = Math.max(0, Math.round((new Date(t) - Date.now()) / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
}
// end reasons as people say them
function endWhy(r) {
  return { quiet: 'stopped when the signal went away', 'max duration': 'hit the length cap', 'dongle error': 'the test ended or the radio was needed', preempted: 'a pass needed the radio' }[r] || r || '';
}
