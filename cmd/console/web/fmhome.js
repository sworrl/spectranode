'use strict';
// FM on the home screen: while an FM listen is receiving (state.status
// "listening"), a compact card under the live spectrum shows the station, a
// signal bar (level, SNR, stereo, RDS) and a small RF waterfall, all from
// the same live row stream as the FM screen (FMS in fmviz.js). Hidden when
// FM isn't playing. The state is checked every 3 s only while home is on
// screen, and the row stream is open only while both are true.

const FMH = { el: null, timer: 0, unsub: null, fall: null, st: null, lastTxt: 0 };

function fmhBuild() {
  if (FMH.el) return FMH.el;
  const e = {};
  e.title = h('span', {});
  e.np = h('div', { class: 'small ell fmh-np' });
  e.lvl = h('span', { class: 'fm-bar big' }, h('i'));
  e.nums = h('div', { class: 'fmh-nums mono small' });
  e.chips = h('div', { class: 'chips' });
  e.wf = h('canvas', { class: 'fmh-wf', role: 'img', 'aria-label': 'FM signal waterfall, 256 kHz either side of the station, newest at the top' });
  e.note = h('div', { class: 'small muted' });
  e.root = h('div', { class: 'card fmh', hidden: true },
    h('h2', {}, 'FM ', e.title, h('a', { href: '#fm', class: 'h2link' }, 'open →')),
    e.np,
    h('div', { class: 'fmh-sig' }, h('span', { class: 'fm-ml' }, 'Level'), e.lvl, e.nums),
    e.chips,
    h('div', { class: 'fm-wfw' }, e.wf), e.note);
  FMH.fall = new FMRowFall(e.wf);
  FMH.el = e;
  const home = $('v-home'), after = home?.querySelector('.wfcard');
  if (after) after.after(e.root); else home?.append(e.root);
  return e;
}
function fmhRow(m) {
  const e = FMH.el; if (!e) return;
  if (!m) { e.note.textContent = FMS.status === 'error' ? `Live rows: ${FMS.err}. Retrying.` : ''; return; }
  if (m.rf) FMH.fall.push(m.rf, m.rf_lo, m.rf_hi);
  const now = performance.now();
  if (now - FMH.lastTxt < 250) return;   // numbers 4 times a second is plenty to read
  FMH.lastTxt = now;
  fmhSig(m);
}
function fmhSig(g) {
  const e = FMH.el; if (!e || !g) return;
  const f = g.rssi_dbfs == null ? 0 : Math.max(0, Math.min(100, (g.rssi_dbfs + 90) / 90 * 100));
  e.lvl.firstChild.style.width = f + '%';
  e.nums.textContent = [g.rssi_dbfs != null ? g.rssi_dbfs.toFixed(0) + ' dBFS' : null, g.snr_db != null ? 'SNR ' + g.snr_db.toFixed(0) + ' dB' : null].filter(Boolean).join(' · ') || '—';
  const chips = [
    g.stereo == null ? null : fmChip(g.stereo ? 'Stereo' : 'Mono', g.stereo ? 'var(--ok)' : 'var(--muted)'),
    g.rds_ok_pct != null ? fmChip(`RDS ${Math.round(g.rds_ok_pct)}%`, g.rds_ok_pct >= 80 ? 'var(--ok)' : 'var(--warn)') : null,
    g.class ? fmChip(g.class, 'var(--info)') : null,
  ].filter(Boolean);
  const sig = chips.map(c => c.textContent).join('|');
  if (e.chips._sig !== sig) { e.chips._sig = sig; e.chips.replaceChildren(...chips); }
  e.note.textContent = '';
}
async function fmhPoll() {
  if (!VIEWS.home?.on || document.hidden) return;
  let st = null;
  try { st = await api('api/scanner/fm/state'); } catch { st = null; }
  if (!VIEWS.home?.on) return;
  FMH.st = st;
  const on = st?.status === 'listening';
  const e = fmhBuild();
  e.root.hidden = !on;
  if (!on) { fmhOff(); return; }
  const r = st.rds || {}, s = st.station, np = st.now_playing;
  e.title.textContent = `${fmF(st.freq_hz)} MHz${r.ps?.trim() || s?.call ? ' · ' + (r.ps?.trim() || s.call) : ''}`;
  e.np.textContent = np?.title ? `${np.title}${np.artist ? ' · ' + np.artist : ''}` : r.rt || (s ? [s.city, s.state].filter(Boolean).join(', ') : '');
  if (!FMH.unsub) { FMH.fall.clear(); FMH.unsub = FMS.sub(fmhRow); fmhSig(st.signal); }
}
function fmhOff() { FMH.unsub?.(); FMH.unsub = null; }
function fmhStart() { fmhStop(); fmhPoll(); FMH.timer = setInterval(fmhPoll, 3000); }
function fmhStop() { clearInterval(FMH.timer); FMH.timer = 0; fmhOff(); }
// ride along with the home view's enter and leave (views.js)
if (VIEWS.home) {
  const enter = VIEWS.home.enter, leave = VIEWS.home.leave;
  VIEWS.home.enter = function (...a) { const r = enter?.apply(this, a); fmhStart(); return r; };
  VIEWS.home.leave = function (...a) { fmhStop(); return leave?.apply(this, a); };
  document.addEventListener('visibilitychange', () => { if (!VIEWS.home.on) return; if (document.hidden) fmhOff(); else fmhPoll(); });
}
