'use strict';
// One place's weather, the whole broadcast cycle by zone, and the listening
// schedule. Everything comes from what NOAA Weather Radio said on the air
// (the scanner's /api/weather/place/{id}, /areas, /zones, /schedule);
// sun and moon times are worked out here from the place's position, so
// it all works with no internet. Click a pin or a place on the weather
// page's region map or list to open a place.

const WXP = { zones: null, zonesAt: 0, areas: null, sched: null, tab: 'now' };
try { WXP.tab = localStorage.getItem('sn_wxp_tab') || 'now'; } catch { }
const wxpMotion = () => (typeof GFX === 'undefined' ? !matchMedia('(prefers-reduced-motion: reduce)').matches : GFX.motion);

// ---------- ids ----------
const WXP_ST = { 'Alabama': 'al', 'Connecticut': 'ct', 'Delaware': 'de', 'District of Columbia': 'dc', 'Georgia': 'ga', 'Illinois': 'il', 'Indiana': 'in', 'Kentucky': 'ky',
  'Maryland': 'md', 'Massachusetts': 'ma', 'Michigan': 'mi', 'New Jersey': 'nj', 'New York': 'ny', 'North Carolina': 'nc', 'Ohio': 'oh', 'Pennsylvania': 'pa',
  'South Carolina': 'sc', 'Tennessee': 'tn', 'Vermont': 'vt', 'Virginia': 'va', 'West Virginia': 'wv', 'Maine': 'me', 'New Hampshire': 'nh', 'Rhode Island': 'ri' };
function wxpId(name, state) {
  const s = (name || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '');
  const ab = WXP_ST[state] || (state && state.length === 2 ? state.toLowerCase() : '');
  return ab ? `${s}-${ab}` : s;
}
// the region map and list call this (wx.js)
function wxOpenPlace(r, i) {
  if (!r?.place) return openDetail('wx', 'regional', i ?? 0);
  openDetail('wxplace', wxpId(r.place, r.state));
}

// ---------- sun and moon (computed here) ----------
// Low-precision positions (Meeus / the Astronomical Almanac's short
// series): about a minute for the sun, a few for the moon. Rise and set
// are found by stepping the altitude through the local day.
const WXR = Math.PI / 180, WX_E = WXR * 23.4397;
const wxDays = (d) => d / 864e5 - 0.5 + 2440588 - 2451545;
const wxRA = (l, b) => Math.atan2(Math.sin(l) * Math.cos(WX_E) - Math.tan(b) * Math.sin(WX_E), Math.cos(l));
const wxDec = (l, b) => Math.asin(Math.sin(b) * Math.cos(WX_E) + Math.cos(b) * Math.sin(WX_E) * Math.sin(l));
function wxSunC(d) {
  const M = WXR * (357.5291 + 0.98560028 * d), C = WXR * (1.9148 * Math.sin(M) + 0.02 * Math.sin(2 * M) + 0.0003 * Math.sin(3 * M));
  const L = M + C + WXR * 102.9372 + Math.PI;
  return { ra: wxRA(L, 0), dec: wxDec(L, 0) };
}
function wxMoonC(d) {
  const L = WXR * (218.316 + 13.176396 * d), M = WXR * (134.963 + 13.064993 * d), F = WXR * (93.272 + 13.22935 * d);
  const l = L + WXR * 6.289 * Math.sin(M), b = WXR * 5.128 * Math.sin(F);
  return { ra: wxRA(l, b), dec: wxDec(l, b) };
}
function wxAlt(body, t, lat, lon) {
  const d = wxDays(t), c = body(d), H = WXR * (280.16 + 360.9856235 * d) + WXR * lon - c.ra, p = WXR * lat;
  return Math.asin(Math.sin(p) * Math.sin(c.dec) + Math.cos(p) * Math.cos(c.dec) * Math.cos(H)) / WXR;
}
// crossings of altitude h0 through the local day of `day`
function wxCross(body, day, lat, lon, h0) {
  const t0 = new Date(day.getFullYear(), day.getMonth(), day.getDate()).getTime(), step = 5 * 60000;
  let prev = wxAlt(body, t0, lat, lon) - h0, rise = null, set = null, peak = { t: t0, a: -99 };
  for (let t = t0 + step; t <= t0 + 864e5; t += step) {
    const a = wxAlt(body, t, lat, lon) - h0;
    if (a + h0 > peak.a) peak = { t, a: a + h0 };
    if (prev < 0 && a >= 0 && !rise) rise = new Date(t - step * a / (a - prev));
    if (prev >= 0 && a < 0 && !set) set = new Date(t - step * a / (a - prev));
    prev = a;
  }
  return { rise, set, peak: new Date(peak.t), peakAlt: peak.a };
}
function wxSky(lat, lon, day = new Date()) {
  const sun = wxCross(wxSunC, day, lat, lon, -0.833), civ = wxCross(wxSunC, day, lat, lon, -6), moon = wxCross(wxMoonC, day, lat, lon, 0.133);
  return { sunrise: sun.rise, sunset: sun.set, noon: sun.peak, noonAlt: sun.peakAlt, dawn: civ.rise, dusk: civ.set, moonrise: moon.rise, moonset: moon.set,
    sunAltNow: wxAlt(wxSunC, Date.now(), lat, lon), moonAltNow: wxAlt(wxMoonC, Date.now(), lat, lon) };
}

// ---------- derived readings ----------
function wxpFeels(t, rh, mph) {
  if (t == null) return null;
  if (t <= 50 && mph != null && mph >= 3) return 35.74 + 0.6215 * t - 35.75 * mph ** 0.16 + 0.4275 * t * mph ** 0.16;
  if (t >= 80 && rh != null) {
    let hi = -42.379 + 2.04901523 * t + 10.14333127 * rh - 0.22475541 * t * rh - 6.83783e-3 * t * t - 5.481717e-2 * rh * rh + 1.22874e-3 * t * t * rh + 8.5282e-4 * t * rh * rh - 1.99e-6 * t * t * rh * rh;
    if (rh < 13 && t <= 112) hi -= ((13 - rh) / 4) * Math.sqrt((17 - Math.abs(t - 95)) / 17);
    return hi;
  }
  return t;
}
const wxpC = (f) => (f - 32) * 5 / 9, wxpF = (c) => c * 9 / 5 + 32;
function wxpDew(t, rh) { if (t == null || rh == null || rh <= 0) return null; const a = 17.625, b = 243.04, c = wxpC(t), g = Math.log(rh / 100) + a * c / (b + c); return wxpF(b * g / (a - g)); }
function wxpRH(t, dew) { if (t == null || dew == null) return null; const a = 17.625, b = 243.04, c = wxpC(t), d = wxpC(dew); return 100 * Math.exp(a * d / (b + d)) / Math.exp(a * c / (b + c)); }
const wxpT = (v) => v == null || !isFinite(v) ? '—' : Math.round(v) + '°';
const wxpHM = (d) => d ? d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' }) : '—';
const wxpConf = (c) => c == null ? '' : c >= 0.8 ? 'high' : c >= 0.5 ? 'medium' : 'low';
const wxpDay = new Intl.DateTimeFormat([], { weekday: 'short' });
const wxpNightNow = (lat, lon) => (lat != null && lon != null ? wxAlt(wxSunC, Date.now(), lat, lon) < -0.833 : (typeof isNightNow === 'function' ? isNightNow(WX?.sun) : false));

// ---------- the place screen ----------
DETAIL.wxplace = async (id, tab) => { // #d/wxplace/<id>[/<tab>]
  wxpDropMap();
  let v;
  try { v = await api('api/weather/place/' + encodeURIComponent(id)); }
  catch (e) {
    if (/404/.test(e.message)) throw new Error('nothing has been heard on the air for this place yet');
    throw e;
  }
  const p = v.place || {}, night = wxpNightNow(p.lat, p.lon), c = v.current;
  $('d-title').replaceChildren(wxGlyph(c?.sky, night, 28), ' ', p.name || id, p.abbr ? h('span', { class: 'small muted wxp-st' }, ' ' + p.abbr) : '');
  const tabs = [['now', 'Now'], ['fc', 'Forecast'], ['7day', '7-Day'], ['haz', 'Hazards'], ['sky', 'Sun & Moon'], ['trend', 'Trends'], ['river', 'Rivers'], ['how', 'How we know']];
  const panes = {};
  const bar = h('div', { class: 'wxp-tabs', role: 'tablist', 'aria-label': 'Weather for ' + (p.name || '') });
  const body = h('div', { class: 'wxp-panes' });
  const show = (k) => {
    WXP.tab = k; try { localStorage.setItem('sn_wxp_tab', k); } catch { }
    for (const b of bar.children) { const on = b.dataset.k === k; b.setAttribute('aria-selected', on); b.tabIndex = on ? 0 : -1; }
    if (!panes[k]) { panes[k] = wxpPane(k, v, night); panes[k].id = 'wxp-p-' + k; panes[k].setAttribute('role', 'tabpanel'); body.append(panes[k]); }
    for (const [kk, el] of Object.entries(panes)) el.hidden = kk !== k;
    panes[k]._shown?.();
  };
  for (const [k, label] of tabs) {
    bar.append(h('button', { type: 'button', role: 'tab', class: 'wxp-tab', 'data-k': k, 'aria-controls': 'wxp-p-' + k, onclick: () => show(k),
      onkeydown: (ev) => {
        const i = tabs.findIndex(t => t[0] === k), n = ev.key === 'ArrowRight' ? i + 1 : ev.key === 'ArrowLeft' ? i - 1 : -9;
        if (n !== -9) { ev.preventDefault(); const t = tabs[(n + tabs.length) % tabs.length][0]; show(t); bar.querySelector(`[data-k="${t}"]`).focus(); }
      } }, label));
  }
  $('d-body').replaceChildren(h('div', { class: 'wxp' }, wxpHeard(v), bar, body));
  show(tabs.some(t => t[0] === tab) ? tab : tabs.some(t => t[0] === WXP.tab) ? WXP.tab : 'now');
};

// "heard 12 min ago from KWN35, confidence high"
function wxpHeard(v) {
  const s = v.sources || [], st = v.station || {};
  const newest = s.reduce((m, x) => (x.heard > m ? x.heard : m), '');
  const tx = [...new Set(s.map(x => x.tx).filter(Boolean))];
  const conf = s.length ? s.reduce((a, x) => a + (x.confidence || 0), 0) / s.length : null;
  return h('div', { class: 'wxp-heard' },
    newest ? fresh(newest, 90, 360) : pill('not heard', 'bad'),
    h('span', {}, ` from ${tx.join(', ') || st.call || 'NOAA Weather Radio'}`),
    conf != null ? h('span', { class: 'wxp-conf ' + wxpConf(conf) }, `confidence ${wxpConf(conf)} (${Math.round(conf * 100)}%)`) : '',
    v.zone ? h('span', { class: 'small muted' }, ` · zone ${v.zone.id} ${v.zone.name}`) : '');
}

function wxpPane(k, v, night) {
  switch (k) {
    case 'now': return wxpNow(v, night);
    case 'fc': return wxpForecast(v);
    case '7day': return wxp7(v);
    case 'haz': return wxpHaz(v);
    case 'sky': return wxpSkyPane(v);
    case 'trend': return wxpTrend(v);
    case 'river': return wxpRivers(v);
    case 'how': return wxpHow(v);
  }
  return h('div');
}

function wxpNow(v, night) {
  const c = v.current, p = v.place;
  const box = h('div', { class: 'wxp-now' });
  if (!c) {
    box.append(h('div', { class: 'wxp-card' }, h('h3', {}, 'Current conditions'), h('p', { class: 'muted' }, 'No observation within 80 km heard in the last 3 hours.')));
  } else {
    const rh = c.rh_pct ?? wxpRH(c.temp_f, c.dewpoint_f), dew = c.dewpoint_f ?? wxpDew(c.temp_f, c.rh_pct), feels = wxpFeels(c.temp_f, rh, c.wind_mph);
    const ser = (v.series || []).filter(o => o.pressure_inhg != null), pser = ser.length ? ser : (v.pressure_series || []).filter(o => o.pressure_inhg != null);
    let ptr = c.pressure_trend, pchg = null;
    if (pser.length > 1) {
      const last = pser.at(-1), t3 = +new Date(last.obs_time) - 3 * 3600e3, back = pser.filter(o => +new Date(o.obs_time) <= t3).at(-1);
      if (back) { pchg = last.pressure_inhg - back.pressure_inhg; ptr ||= pchg > 0.02 ? 'rising' : pchg < -0.02 ? 'falling' : 'steady'; }
    }
    const press = c.pressure_inhg ?? pser.at(-1)?.pressure_inhg;
    const where = v.current_from === 'here' ? `at ${p.name}` : `at ${v.current_from}, ${v.current_dist_km} km away`;
    box.append(h('div', { class: 'wxp-card wxp-cc' },
      h('h3', {}, 'Current Conditions'),
      h('div', { class: 'wxp-cc-main' },
        h('div', { class: 'wxp-cc-ic' }, wxGlyph(c.sky, night, 92)),
        h('div', {},
          h('div', { class: 'wxp-temp' }, wxpT(c.temp_f), h('small', {}, 'F')),
          h('div', { class: 'wxp-sky' }, c.sky || 'sky not reported'),
          h('div', { class: 'small' }, `Feels like ${wxpT(feels)}`),
          h('div', { class: 'small muted' }, `${c.regional ? 'roundup' : 'hourly report'} ${where}, observed ${fmtTime(c.obs_time)}`))),
      h('div', { class: 'wxp-cc-grid' },
        h('div', { class: 'wxp-stat' }, windRose(c.wind_dir, c.wind_mph), h('div', {}, h('small', {}, 'Wind'), h('b', {}, c.wind_dir === 'calm' ? 'Calm' : c.wind_dir ? `${c.wind_dir} ${c.wind_mph ?? ''} mph` : '—'))),
        h('div', { class: 'wxp-stat' }, h('small', {}, 'Humidity'), h('b', {}, rh != null ? Math.round(rh) + '%' : '—'), c.rh_pct == null && rh != null ? h('i', { class: 'small muted' }, 'worked out') : ''),
        h('div', { class: 'wxp-stat' }, h('small', {}, 'Dew point'), h('b', {}, wxpT(dew)), c.dewpoint_f == null && dew != null ? h('i', { class: 'small muted' }, 'worked out') : ''),
        h('div', { class: 'wxp-stat' }, h('small', {}, 'Pressure'), h('b', {}, press != null ? press.toFixed(2) + '"' : '—'),
          h('span', { class: 'wxp-ptr ' + (ptr || '') }, { rising: '↗ rising', falling: '↘ falling', steady: '→ steady' }[ptr] || ''),
          pchg != null ? h('i', { class: 'small muted' }, `${pchg >= 0 ? '+' : ''}${pchg.toFixed(2)} in 3 h`) : ''))));
  }
  box.append(wxpInset(v));
  const nb = (v.nearby || []).filter(q => q.latest);
  if (nb.length) box.append(h('div', { class: 'wxp-card wxp-near' }, h('h3', {}, 'Nearby'),
    h('div', { class: 'wxp-near-l' }, ...nb.map(q => h('button', { type: 'button', class: 'wxp-nb', onclick: () => openDetail('wxplace', q.id) },
      wxGlyph(q.latest.sky, night, 28), h('b', {}, q.name), h('span', { class: 'wxp-nb-t' }, wxpT(q.latest.temp_f)), h('small', {}, fmtTime(q.latest.obs_time)))))));
  return box;
}

// small map: the zone outline and the place
function wxpInset(v) {
  const p = v.place, z = v.zone;
  const card = h('div', { class: 'wxp-card wxp-inset' }, h('h3', {}, z ? `Zone ${z.id}: ${z.name}` : 'Where'));
  if (p.lat == null || p.lon == null || typeof L === 'undefined') { card.append(h('p', { class: 'muted' }, 'No position known.')); return card; }
  const el = h('div', { class: 'wxp-map', role: 'img', 'aria-label': `map of ${z ? z.name + ' zone' : p.name}` });
  card.append(el, h('p', { class: 'small muted' }, z?.rings?.length ? 'Zone outline: NWS public forecast zones (public domain), kept on this station.' : 'Zone outline not on this station yet; the zone is placed at its county.'));
  // its own map, not the panel's shared D.map: showDetail removes that one
  // unguarded, and a half-built inset must not stop the next place opening
  const start = () => {
    if (!el.isConnected || !el.clientWidth) return false;
    wxpDropMap();
    const m = WXP.map = L.map(el, { zoomControl: false, attributionControl: false, zoomAnimation: wxpMotion(), fadeAnimation: wxpMotion(), dragging: true, scrollWheelZoom: false });
    try { addBaseMaps(m, 'detail'); } catch (e) { console.warn('inset base map', e); }
    const pts = [[p.lat, p.lon]];
    for (const r of z?.rings || []) {
      const ll = r.map(([x, y]) => [y, x]);
      L.polygon(ll, { className: 'wxp-zone', weight: 2, fillOpacity: 0.12 }).addTo(m);
      pts.push(...ll);
    }
    L.circleMarker([p.lat, p.lon], { radius: 6, className: 'wxp-dot', weight: 2, fillOpacity: 1 }).addTo(m).bindTooltip(p.name);
    m.fitBounds(L.latLngBounds(pts), { padding: [12, 12], maxZoom: 10 });
    return true;
  };
  // wait until the panel has laid it out (a phone's full-screen dialog sizes late)
  const ro = new ResizeObserver(() => { if (WXP.map && WXP.map.getContainer() === el) { try { WXP.map.invalidateSize(); } catch { } } else start(); });
  requestAnimationFrame(() => { start(); ro.observe(el); });
  return card;
}
function wxpDropMap() { if (WXP.map) { try { WXP.map.remove(); } catch { } WXP.map = null; } }
document.getElementById('detail')?.addEventListener('close', wxpDropMap);

function wxpPeriodCol(pr) {
  return h('div', { class: 'wxp-col' + (pr.night ? ' night' : ''), title: pr.text || '' },
    h('div', { class: 'wxp-col-n' }, ot8Short ? ot8Short(pr.name) : pr.name),
    wxGlyph(pr.sky || pr.text, pr.night, 52, pr.text),
    h('div', { class: 'wxp-col-sky' }, (pr.sky || '').replace(/^(.{0,26}).*$/, '$1')),
    h('div', { class: 'wxp-col-t ' + (pr.night ? 'lo' : 'hi') }, pr.night ? 'Lo ' + wxpT(pr.temp_f_min ?? pr.temp_f_max) : 'Hi ' + wxpT(pr.temp_f_max ?? pr.temp_f_min)),
    pr.pop_pct != null ? h('div', { class: 'wxp-col-pop' }, `${pr.pop_pct}%`) : '');
}

function wxpFcHead(v) {
  const f = v.forecast;
  if (!f) return h('p', { class: 'muted' }, 'No zone forecast heard that covers this place yet.');
  return h('div', { class: 'wxp-fc-h' },
    h('b', {}, f.label), ' ', h('span', { class: 'small muted' }, (f.zone_ids || []).join(' ')),
    h('div', { class: 'small muted' }, v.forecast_match === 'zone' ? `This place's own zone forecast, read by ${f.tx}.` : `No forecast heard for this place's zone; this is the nearest heard (${v.forecast_dist_km} km), from ${f.tx}.`,
      ` ${f.takes} takes (${f.complete_takes} complete), confidence ${wxpConf(f.confidence)}. `, fresh(f.heard, 360, 720),
      f.changed ? ` · last changed ${ago(f.changed)}` : ''));
}

function wxpForecast(v) {
  const f = v.forecast, ps = f?.periods || [];
  return h('div', { class: 'wxp-card' }, h('h3', {}, 'Local Forecast'), wxpFcHead(v),
    ps.length ? h('div', { class: 'wxp-strip' }, ...ps.slice(0, 8).map(wxpPeriodCol)) : '',
    ps.length ? h('div', { class: 'wxp-fc-text' }, ...ps.slice(0, 6).map(pr => h('p', {}, h('b', {}, pr.name + ': '), pr.text || '',
      pr.wind ? h('span', { class: 'small muted' }, ` (wind ${pr.wind})`) : '', pr.partial ? h('span', { class: 'small muted' }, ' (cut off on the air)') : ''))) : '',
    v.synopsis?.text ? h('div', { class: 'wxp-syn' }, h('small', {}, 'Synopsis'), h('p', {}, v.synopsis.text)) : '');
}

function wxp7(v) {
  const ps = v.forecast?.periods || [];
  const days = new Map();
  for (const pr of ps) { const d = days.get(pr.date) || {}; d[pr.night ? 'n' : 'd'] = pr; days.set(pr.date, d); }
  if (!days.size) return h('div', { class: 'wxp-card' }, h('h3', {}, 'Extended Forecast'), h('p', { class: 'muted' }, 'No forecast heard yet.'));
  const lo = Math.min(...ps.map(x => x.temp_f_min ?? x.temp_f_max).filter(x => x != null)), hi = Math.max(...ps.map(x => x.temp_f_max ?? x.temp_f_min).filter(x => x != null));
  const span = (hi - lo) || 1;
  return h('div', { class: 'wxp-card' }, h('h3', {}, 'Extended Forecast'), wxpFcHead(v),
    h('div', { class: 'wxp-7' }, ...[...days.entries()].map(([date, d]) => {
      const dt = new Date(date + 'T12:00'), H = d.d?.temp_f_max ?? d.d?.temp_f_min, Lw = d.n?.temp_f_min ?? d.n?.temp_f_max;
      const a = Lw != null ? (Lw - lo) / span : 0, b = H != null ? (H - lo) / span : a;
      return h('div', { class: 'wxp-7r' },
        h('b', { class: 'wxp-7d' }, wxpDay.format(dt)),
        h('span', { class: 'wxp-7i' }, d.d ? wxGlyph(d.d.sky || d.d.text, false, 34, d.d.text) : '', d.n ? wxGlyph(d.n.sky || d.n.text, true, 26, d.n.text) : ''),
        h('span', { class: 'wxp-7t lo' }, wxpT(Lw)),
        h('span', { class: 'wxp-7bar', 'aria-hidden': 'true' }, h('i', { style: `left:${Math.min(a, b) * 100}%;right:${(1 - Math.max(a, b)) * 100}%` })),
        h('span', { class: 'wxp-7t hi' }, wxpT(H)),
        h('span', { class: 'wxp-7x small' }, (d.d?.text || d.n?.text || '').slice(0, 140)));
    })));
}

function wxpHaz(v) {
  const o = v.outlook, p = v.place;
  const kids = [h('h3', {}, 'Hazards')];
  // SAME alerts decoded off the air (wxalerts.js) for this county
  const same = (typeof SAME !== 'undefined' ? SAME.d?.alerts || [] : []).filter(a => a.status === 'active' && (a.locations || []).some(l =>
    (l.whole_state && l.state === p.abbr) || (l.state === p.abbr && p.county && (l.county || '').toLowerCase().replace(/ county$/, '') === p.county.toLowerCase())));
  kids.push(same.length ? h('div', { class: 'wxp-same' }, ...same.map(a => typeof sameCard === 'function' ? sameCard(a, false) : h('p', {}, a.event_name)))
    : h('p', { class: 'wxp-ok' }, `No NOAA alert (SAME) in force for ${p.county ? p.county + ' County' : 'this county'}.`));
  if (o) {
    kids.push(h('div', { class: 'wxp-hwo' }, h('small', {}, `Hazardous weather outlook, ${o.tx}`), o.area ? h('div', { class: 'small muted' }, 'for ' + o.area) : '',
      h('p', {}, h('b', {}, 'Today and tonight: '), o.day1_none ? 'No hazardous weather is expected.' : (o.day1 || 'not heard')),
      h('p', {}, h('b', {}, 'Extended: '), o.extended_none ? 'No hazardous weather is expected.' : (o.extended || 'not heard')),
      o.spotter ? h('p', { class: 'small muted' }, o.spotter) : '',
      h('div', { class: 'small muted' }, 'heard ', fresh(o.heard, 720, 1440), `, confidence ${wxpConf(o.confidence)}`)));
  } else kids.push(h('p', { class: 'muted' }, 'No hazardous weather outlook heard yet. It is read only in some hours of the loop.'));
  for (const s of v.statements || []) kids.push(h('div', { class: 'wxp-stmt' }, h('small', {}, 'Statement'), h('p', {}, s.text), fresh(s.heard, 60, 240)));
  return h('div', { class: 'wxp-card' }, ...kids);
}

function wxpSkyPane(v) {
  const p = v.place;
  if (p.lat == null) return h('div', { class: 'wxp-card' }, h('p', { class: 'muted' }, 'No position known.'));
  const s = wxSky(p.lat, p.lon), mn = typeof ot8MoonNow === 'function' ? ot8MoonNow() : null, nx = typeof ot8MoonPhases === 'function' ? ot8MoonPhases(new Date(), 4) : [];
  const dl = s.sunrise && s.sunset ? (s.sunset - s.sunrise) / 60000 : null;
  const tom = wxSky(p.lat, p.lon, new Date(Date.now() + 864e5)), dl2 = tom.sunrise && tom.sunset ? (tom.sunset - tom.sunrise) / 60000 : null;
  const kv = (k, val) => h('div', { class: 'wxp-kv' }, h('small', {}, k), h('b', {}, val));
  return h('div', { class: 'wxp-sky' },
    h('div', { class: 'wxp-card' }, h('h3', {}, 'Sun'),
      wxpArc(s),
      h('div', { class: 'wxp-kvs' }, kv('Sunrise', wxpHM(s.sunrise)), kv('Sunset', wxpHM(s.sunset)), kv('Dawn', wxpHM(s.dawn)), kv('Dusk', wxpHM(s.dusk)),
        kv('Solar noon', `${wxpHM(s.noon)} · ${Math.round(s.noonAlt)}°`), kv('Daylight', dl ? `${Math.floor(dl / 60)} h ${Math.round(dl % 60)} min` : '—'),
        kv('Tomorrow', dl && dl2 ? `${dl2 - dl >= 0 ? '+' : '−'}${Math.abs(Math.round(dl2 - dl))} min` : '—'), kv('Sun now', `${Math.round(s.sunAltNow)}° up`))),
    h('div', { class: 'wxp-card' }, h('h3', {}, 'Moon'),
      mn ? h('div', { class: 'wxp-moonnow' }, ot8MoonImg(mn.icon, 54, mn.name), h('div', {}, h('b', {}, mn.name), h('div', { class: 'small' }, `${mn.lit}% lit · ${mn.age.toFixed(1)} days old`))) : '',
      h('div', { class: 'wxp-kvs' }, kv('Moonrise', wxpHM(s.moonrise)), kv('Moonset', wxpHM(s.moonset)), kv('Moon now', `${Math.round(s.moonAltNow)}° ${s.moonAltNow > 0 ? 'up' : 'below'}`)),
      nx.length ? h('div', { class: 'wxp-moons' }, ...nx.map(m => h('div', {}, h('small', {}, m.name), ot8MoonImg(m.icon, 40, m.name + ' moon'), h('span', {}, ot8Day.format(m.at))))) : '',
      h('p', { class: 'small muted' }, `Worked out on this device for ${p.lat.toFixed(2)}, ${p.lon.toFixed(2)}; no internet needed.`)));
}
function wxpArc(s) {
  if (!s.sunrise || !s.sunset) return h('p', { class: 'muted' }, 'No sunrise today here.');
  const now = Date.now(), f = Math.max(0, Math.min(1, (now - s.sunrise) / (s.sunset - s.sunrise)));
  const a = Math.PI * (1 - f), x = 100 + Math.cos(a) * 80, y = 90 - Math.sin(a) * 70;
  const g = svg('svg', { viewBox: '0 0 200 112', class: 'sunarc wxp-arc', role: 'img', 'aria-label': 'sun path today' },
    svg('path', { d: 'M20 90A80 70 0 0 1 180 90', class: 'sa-path' }), svg('line', { x1: 8, y1: 90, x2: 192, y2: 90, class: 'sa-hz' }));
  if (now > s.sunrise && now < s.sunset) g.append(svg('circle', { cx: x, cy: y, r: 7, class: 'sa-sun' }));
  g.append(svg('text', { x: 20, y: 106, 'text-anchor': 'middle' }, wxpHM(s.sunrise)), svg('text', { x: 180, y: 106, 'text-anchor': 'middle' }, wxpHM(s.sunset)));
  return g;
}

function wxpTrend(v) {
  const ser = v.series || [], ps = (v.pressure_series || []);
  const card = h('div', { class: 'wxp-card' }, h('h3', {}, 'Trends'),
    h('p', { class: 'small muted' }, `${ser.length} observations heard${v.series_from ? ' at ' + v.series_from : ''}, one per hour of the broadcast. Each point is the reading the takes agreed on.`));
  const row = (label, pts, fmt, color, from) => {
    const vals = pts.map(x => x[1]);
    if (vals.filter(x => x != null).length < 2) return h('div', { class: 'wxp-tr' }, h('small', {}, label), h('span', { class: 'muted small' }, 'not enough heard yet'));
    const last = vals.filter(x => x != null).at(-1), lo = Math.min(...vals.filter(x => x != null)), hi = Math.max(...vals.filter(x => x != null));
    const t0 = pts[0][0], t1 = pts.at(-1)[0];
    return h('div', { class: 'wxp-tr' }, h('small', {}, label, from ? h('i', {}, ' at ' + from) : ''),
      sparkline(vals, { w: 220, h: 44, color }), h('b', {}, fmt(last)), h('span', { class: 'small muted' }, `${fmt(lo)}–${fmt(hi)} · ${Math.round((t1 - t0) / 3600e3)} h`));
  };
  const P = (arr, k) => arr.filter(o => o[k] != null).map(o => [+new Date(o.obs_time), o[k]]);
  const css = (n, d) => (typeof window.css === 'function' ? window.css(n) : '') || d;
  card.append(
    row('Temperature', P(ser, 'temp_f'), (x) => Math.round(x) + '°', css('--chart-1', '#faa81a')),
    row('Dew point', P(ser, 'dewpoint_f'), (x) => Math.round(x) + '°', css('--chart-2', '#38bdf8')),
    row('Humidity', P(ser, 'rh_pct'), (x) => Math.round(x) + '%', css('--chart-3', '#8ec5ff')),
    P(ser, 'pressure_inhg').length > 1 ? row('Pressure', P(ser, 'pressure_inhg'), (x) => x.toFixed(2) + '"', css('--chart-4', '#b58cf0'))
      : row('Pressure', P(ps, 'pressure_inhg'), (x) => x.toFixed(2) + '"', css('--chart-4', '#b58cf0'), v.pressure_from),
    row('Wind', P(ser, 'wind_mph'), (x) => Math.round(x) + ' mph', css('--chart-5', '#2bb3bf')));
  return card;
}

function wxpRivers(v) {
  const rs = v.rivers || [];
  return h('div', { class: 'wxp-card' }, h('h3', {}, 'Rivers nearby'),
    rs.length ? h('div', { class: 'wxp-rivers' }, ...rs.map(r => {
      const hs = (r.history || []).map(x => x[1]), d = hs.length > 1 ? hs.at(-1) - hs.at(-2) : null;
      return h('div', { class: 'wxp-rv' }, h('div', {}, h('b', {}, r.gauge), h('div', { class: 'small muted' }, `${r.dist_km} km · `, fresh(r.heard, 1440, 2880))),
        hs.length > 1 ? sparkline(hs, { w: 90, h: 28 }) : h('span'),
        h('div', { class: 'wxp-rv-v' }, h('b', {}, r.stage_ft.toFixed(1)), ' ft', d != null ? h('span', { class: 'wxp-ptr ' + (d > 0.05 ? 'rising' : d < -0.05 ? 'falling' : 'steady') }, d > 0.05 ? ' ↗' : d < -0.05 ? ' ↘' : ' →') : ''));
    })) : h('p', { class: 'muted' }, 'No river gauge within 60 km was read in the river report.'));
}

function wxpHow(v) {
  const card = h('div', { class: 'wxp-card wxp-how' }, h('h3', {}, 'How we know'),
    h('p', { class: 'small' }, 'Every value here was read on NOAA Weather Radio and transcribed on this station. The broadcast repeats every few minutes; each repeat (a take) votes on each fact, so a misheard word loses to the takes that heard it right. These are the sections used for this place and the takes they came from.'));
  for (const s of v.sources || []) {
    const hist = (s.history || []).slice(-6).reverse();
    card.append(h('details', { class: 'wxp-src', open: (v.sources || []).indexOf(s) === 0 },
      h('summary', {}, h('b', {}, s.label), ` · ${s.tx} ${fmtF(s.freq_hz)} · ${s.takes} takes · confidence ${wxpConf(s.confidence)} · heard ${ago(s.heard)}`),
      hist.length ? h('div', { class: 'wxp-vers' }, h('small', {}, 'Versions heard'), ...hist.map(x => h('div', { class: 'small' },
        h('span', { class: 'mono' }, `${fmtDT(x.from)} → ${fmtTime(x.to)}`), ' ', x.summary || ''))) : '',
      ...(s.lines || []).slice().reverse().map(l => h('div', { class: 'wxp-line' + (l.changed ? ' changed' : '') },
        h('div', { class: 'small muted' }, fmtFull(l.heard), l.complete ? ' · complete' : ' · cut off by the clip', l.changed ? ' · this take changed it' : '', ' · ',
          h('a', { href: '#d/hit/' + encodeURIComponent(l.hit), onclick: (ev) => { ev.preventDefault(); openDetail('hit', l.hit); } }, 'recording')),
        h('blockquote', { class: 'tx' }, l.text)))));
  }
  if (!(v.sources || []).length) card.append(h('p', { class: 'muted' }, 'Nothing heard for this place yet.'));
  return card;
}

// ---------- weather page: zone outlines on the region map ----------
let WXP_SHOW_ZONES = true;
try { WXP_SHOW_ZONES = localStorage.getItem('sn_wxp_zones') !== '0'; } catch { }
async function wxpLoadZones() {
  if (WXP.zones && Date.now() - WXP.zonesAt < 3600e3) return WXP.zones;
  try { const d = await api('api/weather/zones'); WXP.zones = d.zones || []; WXP.zonesAt = Date.now(); } catch { WXP.zones ||= []; }
  return WXP.zones;
}
async function wxpRegionHook(map) {
  if (!map) return;
  const card = $('wx-map')?.closest('.card');
  if (card && !card.querySelector('.wxp-ztog')) {
    const t = h('label', { class: 'wxp-ztog small' }, h('input', { type: 'checkbox', checked: WXP_SHOW_ZONES || null, onchange: (ev) => {
      WXP_SHOW_ZONES = ev.target.checked; try { localStorage.setItem('sn_wxp_zones', WXP_SHOW_ZONES ? '1' : '0'); } catch { }
      wxpRegionHook(map);
    } }), ' Forecast zones');
    card.querySelector('h2')?.append(t);
  }
  map._wxpZones?.remove(); map._wxpZones = null;
  if (!WXP_SHOW_ZONES) return;
  const [zs, ar] = await Promise.all([wxpLoadZones(), wxpLoadAreas()]);
  const cover = new Map();
  for (const f of ar?.forecasts || []) for (const id of f.zone_ids || []) cover.set(id, f);
  const g = L.layerGroup();
  for (const z of zs) {
    if (!z.rings?.length) continue;
    const f = cover.get(z.id);
    const poly = L.polygon(z.rings.map(r => r.map(([x, y]) => [y, x])), { className: 'wxp-zl' + (f ? ' heard' : ''), weight: f ? 1.6 : 0.8, fillOpacity: f ? 0.1 : 0, interactive: true });
    poly.bindTooltip(`${z.id} ${z.name}${f ? ' · forecast heard from ' + f.tx : ''}`, { sticky: true });
    poly.on('click', () => openDetail('wxplace', 'zone-' + z.id));
    g.addLayer(poly);
  }
  g.addTo(map);
  // under the pins
  g.eachLayer(l => l.bringToBack?.());
  map._wxpZones = g;
}

// ---------- weather page: area forecasts, schedule ----------
async function wxpLoadAreas() {
  try { WXP.areas = await api('api/weather/areas'); } catch { }
  return WXP.areas;
}
async function wxpLoadSched() {
  try { WXP.sched = await api('api/weather/schedule'); } catch { }
  return WXP.sched;
}
function wxpAreaCard() {
  const host = h('div', { class: 'card wxp-areas', id: 'wxp-areas' });
  const draw = () => {
    const a = WXP.areas;
    if (!a) { host.replaceChildren(h('h2', {}, 'Area forecasts'), h('div', { class: 'empty' }, 'Loading…')); return; }
    const fs = a.forecasts || [];
    host.replaceChildren(h('h2', {}, 'Area forecasts', h('span', { class: 'small muted' }, `${fs.length} zone forecasts · ${(a.places || []).length} places heard`)),
      fs.length ? h('div', { class: 'wxp-al' }, ...fs.map(f => {
        const first = f.zone_ids?.[0];
        return h('button', { type: 'button', class: 'wxp-af', onclick: () => first ? openDetail('wxplace', 'zone-' + first) : null },
          h('div', { class: 'wxp-af-h' }, h('b', {}, f.label), h('span', { class: 'small muted' }, `${f.tx} · ${(f.zone_ids || []).join(' ') || 'zones not resolved'}`)),
          h('div', { class: 'wxp-af-s' }, ...(f.periods || []).slice(0, 4).map(pr => h('span', { class: 'wxp-af-p' + (pr.night ? ' night' : '') },
            h('small', {}, ot8Short(pr.name)), wxGlyph(pr.sky || pr.text, pr.night, 24, pr.text), h('b', { class: pr.night ? 'lo' : 'hi' }, wxpT(pr.night ? pr.temp_f_min ?? pr.temp_f_max : pr.temp_f_max ?? pr.temp_f_min))))),
          h('div', { class: 'small muted' }, `heard ${ago(f.heard)}${f.changed ? ', changed ' + ago(f.changed) : ''} · confidence ${wxpConf(f.confidence)}`));
      })) : h('p', { class: 'muted' }, 'No zone forecast heard yet.'),
      (a.changes || []).length ? h('details', { class: 'wxp-changes' }, h('summary', {}, `Recent section changes (${Math.min(a.changes.length, 30)})`),
        h('div', {}, ...a.changes.filter(c => c.kind !== 'new').slice(0, 30).map(c => h('div', { class: 'small' },
          h('span', { class: 'mono' }, fmtTime(c.at)), ` ${c.tx} · ${c.label} ${c.kind}`, c.summary ? h('span', { class: 'muted' }, ': ' + c.summary.slice(0, 90)) : '')))) : '');
  };
  host._draw = draw;
  draw();
  return host;
}
function wxpSchedCard() {
  const host = h('div', { class: 'card wxp-sched', id: 'wxp-sched' });
  const draw = () => {
    const s = WXP.sched;
    if (!s) { host.replaceChildren(h('h2', {}, 'Listening schedule'), h('div', { class: 'empty' }, 'Loading…')); return; }
    const p = (s.plans || []).find(x => x.freq_hz === s.listening_to?.freq_hz) || (s.plans || [])[0];
    const secs = (p?.sections || []).slice().sort((a, b) => (a.expect || '9') < (b.expect || '9') ? -1 : 1);
    host.replaceChildren(h('h2', {}, 'Listening schedule', s.escalated ? pill('bad weather likely', 'bad') : ''),
      h('p', { class: 'wxp-next' }, s.due_now ? h('b', {}, 'Listening now or next: ') : h('b', {}, `Next weather listen ${s.next ? 'at ' + fmtTime(s.next) : 'not planned'}: `),
        s.due_now ? s.due_why : (s.reason || '')),
      h('p', { class: 'small muted' }, `Last listen ${s.last_listen && !isZero(s.last_listen) ? ago(s.last_listen) : 'not yet'}. The radio listens when a section is due to change on the air, learned from when each one has changed, and stops once what was due has been heard; never more than every 10 min, at least every 2 h, every 15 min while bad weather is likely.`,
        p?.learned ? ` New observations are first on the air about ${Math.round(p.learned.obs_minute)} min past the hour (${p.learned.obs_basis}).` : ''),
      secs.length ? h('div', { class: 'wxp-tbl', role: 'table' },
        h('div', { class: 'wxp-tr0', role: 'row' }, ...['Section', 'Heard', 'Changed', '24 h', 'Expected'].map(x => h('span', { role: 'columnheader' }, x))),
        ...secs.map(x => h('div', { class: 'wxp-trw' + (x.due ? ' due' : ''), role: 'row', title: x.why || '' },
          h('span', { role: 'cell' }, x.label), h('span', { role: 'cell' }, x.last_heard ? ago(x.last_heard) : '—'), h('span', { role: 'cell' }, x.last_changed && !isZero(x.last_changed) ? ago(x.last_changed) : '—'),
          h('span', { role: 'cell' }, String(x.changes_24h)), h('span', { role: 'cell' }, x.due ? 'due now' : x.expect && !isZero(x.expect) ? fmtTime(x.expect) : '—')))) : '');
  };
  host._draw = draw;
  draw();
  return host;
}
// wx.js calls this from draw(): the two cards, kept between redraws
function wxpCards() {
  WXP.cardA ||= wxpAreaCard();
  WXP.cardS ||= wxpSchedCard();
  WXP.cardA._draw(); WXP.cardS._draw();
  if (!WXP.timer) {
    const tick = async () => { if (document.hidden || !VIEWS.weather?.on) return; await Promise.all([wxpLoadAreas(), wxpLoadSched()]); WXP.cardA._draw(); WXP.cardS._draw(); };
    WXP.timer = setInterval(tick, 60000);
    tick();
  }
  return [WXP.cardA, WXP.cardS];
}
