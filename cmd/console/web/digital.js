// Digital and coded transmissions on the Scanner page and in the hit
// detail: what the classifier and the decoders made of a capture (family,
// confidence, metadata, encryption). Data: hit.digital, plus
// /api/scanner/digital/channels and /api/scanner/digital/status.

const DIGI_COLOR = {
  dmr: '#7c6cf0', p25: '#2f8fd8', nxdn: '#1fa392', dpmr: '#16a34a', ysf: '#d97706', dstar: '#0ea5e9', m17: '#a855f7',
  fsk4: '#6d7ae0', fsk2: '#3b9ad9', pocsag: '#e05d8a', flex: '#c2417a', afsk1200: '#22a06b', eas: '#dc2626', cw: '#a3a3a3', dtmf: '#8b8b5a', data: '#7a8796',
};

function digiShort(d) {
  const f = d.family || 'data';
  return { dmr: 'DMR', p25: d.label?.includes('Phase 2') ? 'P25 P2' : 'P25', nxdn: d.label?.startsWith('NXDN48') ? 'NXDN48' : 'NXDN', dpmr: 'dPMR', ysf: 'YSF', dstar: 'D-STAR', m17: 'M17',
    fsk4: '4FSK', fsk2: 'GMSK', pocsag: 'POCSAG', flex: 'FLEX', afsk1200: 'APRS/AFSK', eas: 'SAME', cw: 'CW', dtmf: 'DTMF', data: 'DATA' }[f] || f.toUpperCase();
}

// chip + encrypted badge for a hit row
function digiBadge(x) {
  const d = x.digital; if (!d) return '';
  const conf = Math.round((d.confidence || 0) * 100);
  return h('span', { class: 'digi-badge' },
    h('span', { class: 'chip', style: `--c:${DIGI_COLOR[d.family] || '#7a8796'}`, title: `${d.label} · ${conf}% confidence${d.decoder ? ' · confirmed by ' + d.decoder.split(' ')[0] : ''}` }, digiShort(d)),
    d.encrypted ? pill('encrypted', 'bad') : '',
    d.decoder && (d.calls?.length || d.msgs?.length) ? pill('decoded', 'ok') : '');
}

function digiCallsTable(calls) {
  const cols = [['Mode', c => c.mode], ['Slot', c => c.slot || ''], ['CC / NAC / RAN', c => c.color_code ?? c.nac ?? c.ran ?? ''], ['To', c => c.tg || ''],
    ['From', c => c.src || ''], ['Type', c => c.type || ''], ['Encryption', c => c.enc ? h('span', {}, pill('encrypted', 'bad'), ' ', c.alg_name || (c.alg_id ? 'ALG ' + c.alg_id : 'no algorithm id'), c.key_id ? ` · key ${c.key_id}` : '') : 'clear'],
    ['Text', c => c.text || ''], ['Frames', c => c.frames || '']];
  return h('table', { class: 'tbl small' }, h('thead', {}, h('tr', {}, ...cols.map(([k]) => h('th', {}, k)))),
    h('tbody', {}, ...calls.map(c => h('tr', {}, ...cols.map(([, f]) => h('td', { class: 'mono' }, f(c)))))));
}

function digiMsgs(msgs) {
  return h('div', { class: 'digi-msgs' }, ...msgs.slice(0, 60).map(m => h('div', { class: 'digi-msg' },
    h('b', { class: 'mono' }, m.kind.toUpperCase()), ' ', m.addr ? h('span', { class: 'mono' }, m.addr) : '', m.func ? h('span', { class: 'small muted' }, ` fn ${m.func}`) : '',
    m.text ? h('div', { class: 'mono small' }, m.text)
      : m.withheld ? h('div', { class: 'small muted' }, `${m.len || 0} characters, content not stored (a non-amateur pager: display-pager content is protected under 18 USC 2510/2511)`) : '',
    m.lat != null ? h('div', { class: 'small' }, `position ${m.lat.toFixed(4)}, ${m.lon.toFixed(4)}`) : '')));
}

// the "Digital" section of a hit's detail view
function digiSection(x) {
  const d = x.digital;
  if (!d) {
    const bits = [];
    if (x.ctcss_hz) bits.push(['CTCSS tone', `${x.ctcss_hz.toFixed(1)} Hz`]);
    if (x.dtmf) bits.push(['DTMF', x.dtmf]);
    return bits.length ? section('Tones', dl(bits), h('p', { class: 'small muted' }, 'Analog voice. Tones found with a Goertzel bank ', mathHelp('goertzel'))) : '';
  }
  const conf = Math.round((d.confidence || 0) * 100);
  return section('Digital', h('div', { class: 'row gap wrap' }, digiBadge(x), h('b', {}, d.label), h('span', { class: 'small muted' }, `${conf}% confidence`), mathHelp('classify'), mathHelp('cyclo')),
    dl([['Modulation', d.modulation], ['Symbol rate', d.symbol_rate ? `${d.symbol_rate} sym/s` : null], ['Deviation', d.deviation_hz ? `±${d.deviation_hz} Hz (outer)` : null],
      ['TDMA', d.tdma ? 'yes: 30 ms bursts' : null], ['Encrypted', d.encrypted ? 'yes. Reported, not decrypted.' : (d.calls?.length ? 'no' : null)],
      ['Decoder', d.decoder || null], ['Decoder note', d.decode_note || null]]),
    d.evidence?.length ? h('ul', { class: 'small digi-ev' }, ...d.evidence.map(e => h('li', {}, e))) : '',
    d.calls?.length ? digiCallsTable(d.calls) : '',
    d.msgs?.length ? digiMsgs(d.msgs) : '',
    d.voice_audio ? h('div', { class: 'row gap' }, playBtn('api/scanner/audio/' + encodeURIComponent(d.voice_audio), `${fmtF(x.freq_hz)} decoded voice`), h('span', { class: 'small muted' }, 'decoded voice (IMBE / D-STAR AMBE, unencrypted)')) : '');
}

// Scanner page card: digital channels heard, decoder status
const DIGI = { famFilter: '', at: 0 };
async function renderDigitalCard(force) {
  const el = $('sc-digital'); if (!el) return;
  if (!force && Date.now() - DIGI.at < 14000) return;
  DIGI.at = Date.now();
  const [ch, st, cz] = await Promise.allSettled([api('api/scanner/digital/channels'), api('api/scanner/digital/status'), api('api/scanner/channelizer')]);
  const rows = (ch.value || []).filter(c => !DIGI.famFilter || c.family === DIGI.famFilter || (DIGI.famFilter === 'enc' && c.encrypted_hits));
  const tools = st.value?.tools || {};
  const fams = [...new Set((ch.value || []).map(c => c.family))];
  const cpu = cz.value?.cpu_pct_of_one_core;
  const voice = Object.entries(cz.value?.devices || {}).map(([dev, v]) => `${dev}: ${v.windows?.length || 0} windows, ${v.windows?.reduce((n, w) => n + w.freqs_hz.length, 0) || 0} channels`).join(' · ');
  el.replaceChildren(
    h('div', { class: 'row between wrap' }, h('h2', {}, 'Digital and coded ', h('span', { class: 'small muted' }, `${(ch.value || []).length} channels`), ' ', mathHelp('classify')),
      h('div', { class: 'seg' }, h('button', { class: DIGI.famFilter ? '' : 'on', onclick: () => { DIGI.famFilter = ''; renderDigitalCard(true); } }, 'All'),
        ...fams.map(f => h('button', { class: DIGI.famFilter === f ? 'on' : '', onclick: () => { DIGI.famFilter = f; renderDigitalCard(true); } }, digiShort({ family: f }))),
        h('button', { class: DIGI.famFilter === 'enc' ? 'on' : '', onclick: () => { DIGI.famFilter = 'enc'; renderDigitalCard(true); } }, 'Encrypted'))),
    rows.length ? h('table', { class: 'tbl small' },
      h('thead', {}, h('tr', {}, ...['Frequency', 'Name', 'Mode', 'Heard', 'Clear / enc', 'Talkgroups', 'Sources', 'Codes'].map(k => h('th', {}, k)))),
      h('tbody', {}, ...rows.map(c => h('tr', { class: 'clickable', onclick: () => openDetail('hit', c.last_id) },
        h('td', { class: 'mono' }, fmtF(c.freq_hz)), h('td', {}, c.name || 'unlisted', ' ', catChip(c.category)),
        h('td', {}, h('span', { class: 'chip', style: `--c:${DIGI_COLOR[c.family] || '#7a8796'}` }, digiShort(c)), ' ', h('span', { class: 'small muted' }, `${Math.round(c.confidence * 100)}%`)),
        h('td', {}, `${c.hits}× · ${fmtDT(c.last)}`),
        h('td', {}, `${c.clear_hits} / `, c.encrypted_hits ? h('span', { style: 'color:var(--bad)' }, c.encrypted_hits) : '0', c.algs?.length ? h('div', { class: 'small muted' }, c.algs.join(', ')) : ''),
        h('td', { class: 'mono' }, (c.talkgroups || []).slice(0, 6).join(' ')), h('td', { class: 'mono' }, (c.sources || []).slice(0, 6).join(' ')),
        h('td', { class: 'mono small' }, [c.color_codes?.length ? 'CC ' + c.color_codes.join(',') : '', c.nacs?.length ? 'NAC ' + c.nacs.join(',') : '', c.rans?.length ? 'RAN ' + c.rans.join(',') : ''].filter(Boolean).join(' '))))))
      : h('div', { class: 'empty' }, 'Nothing digital heard yet. Every NFM capture is checked for symbol-rate lines when it ends.'),
    h('p', { class: 'small muted' }, 'Decoders: ', Object.entries(tools).map(([k, v]) => `${k} ${v === 'not installed' ? '(not installed)' : ''}`).join(' · '),
      st.value ? ` · ${st.value.decoded} decoded, ${st.value.queued} queued` : '',
      cpu != null ? ` · channelizer ${cpu}% of one core` : '', voice ? ` · voice watch ${voice}` : '', ' ', mathHelp('pfb')),
    h('p', { class: 'small muted' }, 'Encrypted traffic is reported (algorithm and key id where the radio sends them) and never decrypted. Amateur radio can\'t be encrypted (47 CFR 97.113(a)(4)), so ham digital modes are all in the clear. Pager content is kept only on the amateur bands.'));
}

// ---------------------------------------------------------------- voice watch
// The channelized voice watch: lock counters (what opened and what was
// kept), per-window revisits and listening share, retune dead time, and
// channels locked out automatically (with a Clear button).
const VW = { at: 0 };
async function renderVoiceWatch(force) {
  const el = $('sc-voicewatch'); if (!el) return;
  if (!force && Date.now() - VW.at < 14000) return;
  VW.at = Date.now();
  let cz;
  try { cz = await api('api/scanner/channelizer'); } catch (e) { el.replaceChildren(h('h2', {}, 'Voice watch'), h('div', { class: 'empty' }, 'Scanner unreachable: ' + e.message)); return; }
  const rt = cz.retune || {};
  const devs = Object.entries(cz.devices || {});
  const mhz = (f) => (f / 1e6).toFixed(4);
  el.replaceChildren(
    h('div', { class: 'row between wrap' }, h('h2', {}, 'Voice watch ', mathHelp('vad'), mathHelp('lock')),
      h('span', { class: 'small muted' }, cz.cpu_pct_of_one_core != null ? `channelizer ${cz.cpu_pct_of_one_core}% of one core · ` : '',
        Object.entries(rt).map(([r, x]) => x.retunes ? `retune at ${(r / 1e6).toFixed(3)} MS/s: ${x.p50_dead_ms} ms median (fixed discard was ${x.fixed_discard_ms} ms) · ` : '').join(''), mathHelp('retune'))),
    ...devs.map(([dev, d]) => {
      const c = d.counters || {}, ph = c.per_hour || {};
      return h('div', { class: 'vw-dev' },
        h('div', { class: 'small' }, h('b', {}, dev), ` · ${d.windows?.length || 0} windows · lock window ${d.lock_ms} ms · hang ${d.hang_s} s · primary dwell ${d.primary_dwell_s} s, others ${d.dwell_s} s, every window at least every ${d.max_revisit_s} s`),
        h('div', { class: 'small muted' }, `since ${fmtTime(c.since)} (${c.hours} h): ${c.candidates} openings → ${c.voice_locks} voice, ${c.tone_locks} tone-only, ${c.data_digital} digital kept; rejected ${c.bursts_rejected} bursts and ${c.data_carrier_rejected} carriers; ${c.ghosts_dropped} ghosts (intermod / neighbour skirts) and ${c.overload_events} overload events dropped; ${c.reverse_bursts} CTCSS reverse bursts trimmed; ${c.autolocks} autolocks; ${c.gain_steps} gain steps. Per hour: ${ph.candidates} openings, ${ph.recorded} kept, ${ph.rejected} rejected.`),
        d.gain ? h('div', { class: 'small muted' }, `Gain ${d.gain.current_db < 0 ? 'auto' : d.gain.current_db + ' dB'} (configured ${d.gain.configured_db < 0 ? 'auto' : d.gain.configured_db + ' dB'}), ADC clipping ${d.gain.clip_pct}%`,
          d.gain.next_up_s != null ? ` · next step back up in ${d.gain.next_up_s} s if it stays clean` : '', d.gain.holding ? ' · holding: turning it down wasn\u2019t reducing the clipping' : '', ' ', mathHelp('overload'),
          (d.gain.events || []).slice(-4).map(e => h('div', {}, `${fmtTime(e.t)}: ${{ up: 'up to', down: 'down to', hold: 'held at' }[e.dir] || ''} ${e.gain_db < 0 ? 'auto' : e.gain_db + ' dB'} (${e.why}, clipping ${e.clip_pct}%)`))) : '',
        d.schedule ? h('table', { class: 'tbl small' },
          h('thead', {}, h('tr', {}, ...['Window', 'Channels', 'Activity', 'Visits', 'Revisit avg / max', 'Listening'].map(k => h('th', {}, k)))),
          h('tbody', {}, ...d.schedule.map(w => h('tr', {},
            h('td', { class: 'mono' }, mhz(w.center_hz), w.primary ? ' ' : '', w.primary ? pill('primary', 'info') : ''),
            h('td', { class: 'mono small' }, (w.freqs_hz || []).map(mhz).join(' ')),
            h('td', {}, w.activity), h('td', {}, w.visits),
            h('td', {}, w.revisit_avg_s != null ? `${w.revisit_avg_s} / ${w.revisit_max_s} s` : '—'),
            h('td', {}, `${w.listening_pct}%`))))) : '');
    }),
    (cz.autolocks || []).length ? h('div', {},
      h('h3', { class: 'small' }, 'Locked out automatically ', mathHelp('autolock')),
      ...cz.autolocks.map(a => h('div', { class: 'row gap small' }, h('b', { class: 'mono' }, mhz(a.freq_hz)), a.name || '', h('span', { class: 'muted' }, `${a.reason} · until ${fmtTime(a.until)}${a.count > 1 ? ` · ${a.count}× so far` : ''}`),
        h('button', { class: 'btn', onclick: async () => { try { await api('api/scanner/autolock/' + a.freq_hz, { method: 'DELETE' }); } catch (e) { alert(e.message); } renderVoiceWatch(true); } }, 'Clear'))))
      : h('p', { class: 'small muted' }, 'No channels locked out automatically.'));
}

// voice-lock section of a hit's detail
function vadSection(x) {
  const v = x.vad; if (!v) return '';
  return section('Voice lock', dl([['Verdict', v.verdict], ['Locked after', `${v.lock_ms} ms`], ['Voiced frames', `${v.voiced_pct}%`],
    ['Spectral flatness', v.flatness], ['Syllabic modulation', v.syllabic], ['Quieting', `${v.quieting_db} dB`], ['CTCSS', v.tone_hz ? `${v.tone_hz} Hz` : null], ['DCS', v.dcs || null],
    ['Ended by', v.end_by], ['Tail trimmed', v.trimmed_ms ? `${v.trimmed_ms} ms` : null], ['Conversation', x.conversation && x.conversation !== x.id ? link('first turn', 'hit', x.conversation) : null]]),
    h('p', { class: 'small muted' }, 'Noise squelch, voice check and lock ', mathHelp('vad'), mathHelp('lock')));
}
