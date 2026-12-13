'use strict';
// The On the 8's look (WeatherStar 4000 style, from the author's own
// On the 8's app) and the offline weather bar that sits under the banner on
// every screen. Everything here comes from this station: the NOAA Weather
// Radio report the scanner builds (/api/weather) and the rtl_433 weather
// sensors it hears (the same report carries those). No internet sources.
// Assets and their licences: ot8/CREDITS.txt.

const OT8 = { wx: null, err: null, open: false, loaded: false };
try { OT8.open = localStorage.getItem('sn_ot8_open') === '1'; } catch { }
const ot8Motion = () => (typeof GFX === 'undefined' ? !matchMedia('(prefers-reduced-motion: reduce)').matches : GFX.motion);

// ---------- icons ----------
// The animated GIFs have a still first frame for reduced motion.
const OT8_ANIM = new Set(['Freezing-Rain-Sleet', 'Freezing-Rain-Snow', 'Freezing-Rain', 'Ice-Snow', 'Mostly-Cloudy', 'Partly-Cloudy', 'Rain-Sleet',
  'Rain-Snow', 'Rain', 'Scattered-Thunderstorms-Day', 'Scattered-Thunderstorms-Night', 'Shower', 'Sunny', 'Thunderstorm', 'Wintry-Mix']);
// Broadcast wording → icon. Precipitation counts anywhere in the wording
// (sky plus forecast text); clouds and sun only from the sky words, so
// "clear, areas of fog after midnight" stays clear rather than fog.
function ot8IconName(sky, night, text) {
  const s = (sky || '').toLowerCase(), t = (s + ' ' + (text || '')).toLowerCase();
  if (/thunder|t-?storm/.test(t)) return /snow/.test(t) ? 'ThunderSnow' : /scattered|isolated|chance|slight/.test(t) ? (night ? 'Scattered-Thunderstorms-Night' : 'Scattered-Thunderstorms-Day') : 'Thunderstorm';
  if (/freezing (rain|drizzle)/.test(t)) return /snow/.test(t) ? 'Freezing-Rain-Snow' : /sleet|ice pellet/.test(t) ? 'Freezing-Rain-Sleet' : 'Freezing-Rain';
  if (/wintry mix/.test(t)) return 'Wintry-Mix';
  if (/blowing snow|blizzard/.test(t)) return 'Blowing-Snow';
  const rain = /rain|shower|drizzle|sprinkle/.test(t), snow = /snow|flurr/.test(t), sleet = /sleet|ice pellet/.test(t);
  if (rain && snow) return 'Rain-Snow';
  if (rain && sleet) return 'Rain-Sleet';
  if (snow && sleet) return 'Snow-Sleet';
  if (sleet) return 'Sleet';
  if (snow) return /heavy/.test(t) ? 'Heavy-Snow' : 'Light-Snow';
  if (rain) return /shower|drizzle|sprinkle/.test(t) ? 'Shower' : 'Rain';
  if (/fog|mist|haze/.test(s)) return 'Fog';
  if (/smoke|ash|dust/.test(s)) return 'Smoke';
  if (/overcast|cloudy|clouds/.test(s) && !/mostly|partly|mainly|few/.test(s)) return 'Cloudy';
  if (/mostly cloudy|considerable cloud/.test(s)) return night ? 'Partly-Clear' : 'Mostly-Cloudy';
  if (/partly (cloudy|sunny|clear)/.test(s)) return night ? 'Partly-Clear' : 'Partly-Cloudy';
  if (/mostly (sunny|clear)|mainly (sunny|clear)|few clouds|fair/.test(s)) return night ? 'Mostly-Clear' : 'Partly-Cloudy';
  if (/sunny|clear/.test(s)) return night ? 'Clear' : 'Sunny';
  if (/wind|breez|blustery|gust/.test(t)) return 'Windy';
  return s ? (night ? 'Mostly-Clear' : 'Partly-Cloudy') : 'No-Data';
}
function ot8IconSrc(name) {
  return OT8_ANIM.has(name) && !ot8Motion() ? `ot8/icons/still/${name}.webp` : `ot8/icons/${name}.gif`;
}
// size is the box; the icon keeps its own shape inside it.
function ot8Icon(sky, night, size = 48, text) {
  const name = ot8IconName(sky, night, text);
  return h('span', { class: 'ot8-ic', style: `--s:${size}px`, role: 'img', 'aria-label': sky || 'sky not reported', 'data-icon': name },
    h('img', { src: ot8IconSrc(name), alt: '', decoding: 'async', draggable: 'false' }));
}

// ---------- moon (computed here, Meeus ch. 49 main terms) ----------
const OT8_SYN = 29.530588853;
const ot8JD = (d) => d / 86400000 + 2440587.5;
const ot8FromJD = (jd) => new Date((jd - 2440587.5) * 86400000);
function ot8PhaseJD(k) {
  const T = k / 1236.85, r = Math.PI / 180, sin = Math.sin, cos = Math.cos;
  const E = 1 - 0.002516 * T - 0.0000074 * T * T;
  const M = (2.5534 + 29.1053567 * k) * r, Mp = (201.5643 + 385.81693528 * k + 0.0107582 * T * T) * r, F = (160.7108 + 390.67050284 * k - 0.0016118 * T * T) * r;
  const q = ((k % 1) + 1) % 1;
  let c;
  if (q === 0 || q === 0.5) {
    const n = q === 0;
    c = (n ? -0.4072 : -0.40614) * sin(Mp) + (n ? 0.17241 : 0.17302) * E * sin(M) + (n ? 0.01608 : 0.01614) * sin(2 * Mp) + (n ? 0.01039 : 0.01043) * sin(2 * F)
      + (n ? 0.00739 : 0.00734) * E * sin(Mp - M) - (n ? 0.00514 : 0.00515) * E * sin(Mp + M) + (n ? 0.00208 : 0.00209) * E * E * sin(2 * M)
      - 0.00111 * sin(Mp - 2 * F) - 0.00057 * sin(Mp + 2 * F) + 0.00056 * E * sin(2 * Mp + M) - 0.00042 * sin(3 * Mp);
  } else {
    c = -0.62801 * sin(Mp) + 0.17172 * E * sin(M) - 0.01183 * E * sin(Mp + M) + 0.00862 * sin(2 * Mp) + 0.00804 * sin(2 * F) + 0.00454 * E * sin(Mp - M)
      + 0.00204 * E * E * sin(2 * M) - 0.0018 * sin(Mp - 2 * F) - 0.0007 * sin(Mp + 2 * F);
    const W = 0.00306 - 0.00038 * E * cos(M) + 0.00026 * cos(Mp) - 0.00002 * cos(Mp - M) + 0.00002 * cos(Mp + M) + 0.00002 * cos(2 * F);
    c += q === 0.25 ? W : -W;
  }
  return 2451550.09766 + OT8_SYN * k + 0.00015437 * T * T + c - 69 / 86400; // TT → UTC, near enough
}
const OT8_PHASE = { 0: ['New', 'New-Moon'], 0.25: ['First', 'First-Quarter'], 0.5: ['Full', 'Full-Moon'], 0.75: ['Last', 'Last-Quarter'] };
// The next n principal phases after `from`, in order.
function ot8MoonPhases(from = new Date(), n = 4) {
  let k = Math.floor((ot8JD(+from) - 2451550.09766) / OT8_SYN) - 1;
  const out = [];
  for (; out.length < n; k += 0.25) {
    const at = ot8FromJD(ot8PhaseJD(k));
    if (at > from) out.push({ q: ((k % 1) + 1) % 1, at });
  }
  return out.map(p => ({ ...p, name: OT8_PHASE[p.q][0], icon: OT8_PHASE[p.q][1] }));
}
function ot8MoonNow(now = new Date()) {
  const age = (((ot8JD(+now) - 2451550.09766) % OT8_SYN) + OT8_SYN) % OT8_SYN;
  const lit = Math.round((1 - Math.cos(2 * Math.PI * age / OT8_SYN)) / 2 * 100);
  // principal phases get about a day either side; the rest is in between
  const q = OT8_SYN / 4, near = (x) => Math.abs(age - x) <= 1;
  const name = near(0) || near(OT8_SYN) ? 'new moon' : near(q) ? 'first quarter' : near(2 * q) ? 'full moon' : near(3 * q) ? 'last quarter'
    : age < q ? 'waxing crescent' : age < 2 * q ? 'waxing gibbous' : age < 3 * q ? 'waning gibbous' : 'waning crescent';
  const icon = age < 3.69 || age > 25.84 ? 'New-Moon' : age < 11.07 ? 'First-Quarter' : age < 18.46 ? 'Full-Moon' : 'Last-Quarter';
  return { age, lit, name, icon };
}
const ot8MoonImg = (icon, size = 40, label = '') => h('span', { class: 'ot8-ic moon', style: `--s:${size}px`, role: 'img', 'aria-label': label || icon.replace(/-/g, ' ') },
  h('img', { src: `ot8/moon/${icon}.gif`, alt: '', decoding: 'async', draggable: 'false' }));
const ot8Day = new Intl.DateTimeFormat([], { weekday: 'short', month: 'short', day: 'numeric' });

// Almanac card for the weather page: sun from the broadcast, moon computed here.
function ot8Almanac(sun) {
  const now = ot8MoonNow(), next = ot8MoonPhases();
  return h('div', { class: 'card ot8-alm' },
    h('h2', {}, 'Almanac', sun ? h('span', { class: 'h2link' }, fresh(sun.heard, 1440, 2880)) : ''),
    h('div', { class: 'ot8-alm-sun' },
      h('div', {}, h('small', {}, 'Sunrise'), h('b', {}, sun?.sunrise || '—')),
      h('div', {}, h('small', {}, 'Sunset'), h('b', {}, sun?.sunset || '—')),
      h('div', { class: 'ot8-alm-now' }, ot8MoonImg(now.icon, 34, now.name), h('span', {}, `${now.name}, ${now.lit}% lit`))),
    h('div', { class: 'ot8-moons' }, ...next.map(p => h('div', { class: 'ot8-moon' },
      h('b', {}, p.name), ot8MoonImg(p.icon, 54, `${p.name} moon`), h('span', {}, ot8Day.format(p.at))))),
    h('p', { class: 'small muted' }, sun?.sunrise ? 'Sunrise and sunset as read on NOAA Weather Radio. Moon phases are worked out on this device from the date.' : 'Moon phases are worked out on this device from the date. Sunrise and sunset fill in once the broadcast reads them.'));
}

// ---------- banner clock ----------
(() => {
  const el = $('ot8-clock'); if (!el) return;
  const hm = el.querySelector('.ot8-hm'), ss = el.querySelector('.ot8-ss'), dd = el.querySelector('.ot8-d');
  const fHM = new Intl.DateTimeFormat([], { hourCycle: 'h23', hour: '2-digit', minute: '2-digit' });
  const fD = new Intl.DateTimeFormat([], { weekday: 'short', month: 'short', day: 'numeric' });
  const tick = () => {
    if (document.hidden) return;
    const now = new Date();
    hm.textContent = fHM.format(now);
    ss.textContent = ':' + String(now.getSeconds()).padStart(2, '0');
    dd.textContent = fD.format(now).replace(/,/g, '').toUpperCase();
    el.setAttribute('datetime', now.toISOString());
  };
  tick();
  setTimeout(() => { tick(); setInterval(tick, 1000); }, 1000 - (Date.now() % 1000));
  document.addEventListener('visibilitychange', tick);
})();

// ---------- the weather bar ----------
const ot8F = (v) => v == null || !Number.isFinite(+v) ? '—' : String(Math.round(v));
const ot8Short = (n) => (n || '').replace(/^(Mon|Tues?|Wed(nes)?|Thu(rs)?|Fri|Sat(ur)?|Sun)[a-z]*day/i, (m) => m.slice(0, 3)).replace(/ Night$/i, ' night').replace(/^This /i, '');
function ot8Night(sun) { return typeof isNightNow === 'function' ? isNightNow(sun) : (new Date().getHours() < 7 || new Date().getHours() >= 19); }
// readings from an rtl_433 weather sensor, in °F / mph / inches
function ot8Read(s) {
  const r = s.readings || {}, pick = (...ks) => ks.find(k => r[k] != null);
  const tk = pick('temperature_F', 'temperature_C', 'temperature_1_C'), hk = pick('humidity', 'humidity_1');
  const wk = pick('wind_avg_mi_h', 'wind_avg_km_h', 'wind_avg_m_s'), rk = pick('rain_in', 'rain_mm');
  return {
    temp: tk == null ? null : tk.endsWith('_F') ? r[tk] : r[tk] * 9 / 5 + 32,
    rh: hk ? r[hk] : null,
    wind: wk == null ? null : wk.endsWith('mi_h') ? r[wk] : wk.endsWith('km_h') ? r[wk] * 0.621371 : r[wk] * 2.23694,
    dir: r.wind_dir_deg != null ? compass(r.wind_dir_deg) : null,
    rain: rk == null ? null : rk === 'rain_in' ? r[rk] : r[rk] / 25.4,
    at: s.last_seen, name: s.user?.name || `${s.model || 'sensor'} ${s.id || ''}`.trim(), owner: s.user?.owner || '',
  };
}
const ot8Rank = (s) => ({ mine: 0, 'mine?': 1 })[s.user?.owner] ?? 2;
function ot8Sensors(wx) {
  return (wx?.sensors || []).filter(s => s.category === 'weather' && s.user?.owner !== 'ignore' && s.user?.owner !== 'passing')
    .sort((a, b) => ot8Rank(a) - ot8Rank(b) || new Date(b.last_seen) - new Date(a.last_seen));
}
const ot8Alerts = (wx) => (wx?.alerts || []).map((a, i) => ({ ...a, i })).filter(a => !a.expires || new Date(a.expires) > Date.now());

async function ot8Load() {
  try {
    const d = await api('api/weather');
    OT8.wx = d; OT8.err = null;
    // keep the weather detail panel's list in step with what the bar shows
    if (typeof WX !== 'undefined' && !VIEWS.weather?.on) WX = d;
  } catch (e) {
    OT8.err = /404/.test(e.message) ? 'This node’s scanner doesn’t build the weather report yet.' : 'Weather report not reachable right now.';
  }
  OT8.loaded = true;
  ot8Draw();
}

function ot8Draw() {
  const bar = $('ot8-bar'); if (!bar) return;
  const W = OT8.wx, st = W?.station, c = W?.current;
  const sub = $('ot8-band-s');
  if (sub) sub.textContent = [c?.place, st?.call].filter(Boolean).join(' · ');
  bar.hidden = !OT8.loaded || curName() === 'weather';
  if (!OT8.loaded) return;
  if (!W || !st || !c) {
    bar.className = 'ot8-bar empty';
    bar.replaceChildren(h('a', { class: 'ot8-now', href: '#weather' }, ot8Icon('', false, 40),
      h('span', { class: 'ot8-cond' }, h('b', {}, 'No weather yet'),
        h('small', {}, OT8.err || (W?.note ? 'Nothing heard from NOAA Weather Radio yet.' : 'Waiting for the first broadcast.')))));
    return;
  }
  const night = ot8Night(W.sun);
  const age = ageMin(c.heard || st.last_heard);
  const state = age <= 90 ? 'ok' : age <= 360 ? 'stale' : 'old';
  const sens = ot8Sensors(W), mine = sens.find(s => ot8Rank(s) < 2), my = mine ? ot8Read(mine) : null;
  const myFresh = my && my.temp != null && ageMin(my.at) <= 30;
  // The station's own sensor wins for the headline while it's fresh; it's
  // right outside the door and the broadcast observation is up to an hour old.
  const temp = myFresh ? my.temp : c.temp_f;
  const rh = myFresh && my.rh != null ? my.rh : c.rh_pct;
  const wind = myFresh && my.wind != null ? `${my.dir || ''} ${Math.round(my.wind)} mph`.trim() : c.wind_dir === 'calm' ? 'calm' : c.wind_mph != null ? `${c.wind_dir || ''} ${c.wind_mph} mph`.trim() : '—';
  const freshTxt = `${state === 'ok' ? 'heard' : 'last heard'} ${ago(c.heard || st.last_heard)} from ${st.call || 'NOAA Weather Radio'}`;
  const al = ot8Alerts(W);
  const per = (W.forecast?.periods || []).slice(0, 4);
  bar.className = `ot8-bar ${state}${OT8.open ? ' open' : ''}${al.length ? ' alerting' : ''}${ot8Motion() ? '' : ' still'}`;

  const numEl = (k, v, cls) => { const e = h('b', { class: cls, 'data-num': k, 'data-val': v }, ot8F(v)); e._fmt = (x) => String(Math.round(x)); return e; };
  const row = h('div', { class: 'ot8-row' },
    h('a', { class: 'ot8-now', href: '#weather', title: 'Open the weather page', 'aria-label': `${ot8F(temp)} degrees, ${c.sky || 'sky not reported'}${myFresh ? ' at the station' : ' at ' + (c.place || 'the NWS site')}. Open the weather page.` },
      ot8Icon(c.sky, night, 44),
      h('span', { class: 'ot8-temp' }, numEl('t', temp != null ? Math.round(temp) : null), h('i', {}, '°')),
      h('span', { class: 'ot8-cond' }, h('b', {}, c.sky || 'Sky not reported'),
        h('small', { class: 'ot8-fresh ' + state }, state === 'old' ? 'old report · ' + freshTxt : freshTxt))),
    h('div', { class: 'ot8-stats' },
      h('span', {}, h('small', {}, 'Wind'), h('b', {}, wind)),
      h('span', {}, h('small', {}, 'Humidity'), h('b', {}, rh != null ? h('span', {}, numEl('rh', Math.round(rh)), '%') : '—')),
      myFresh ? h('span', { class: 'ot8-mine', title: `${my.name}, read ${ago(my.at)}` }, h('small', {}, 'Station'), h('b', {}, 'own sensor'))
        : c.place ? h('span', {}, h('small', {}, 'At'), h('b', {}, c.place)) : ''),
    per.length ? h('div', { class: 'ot8-next', 'aria-label': 'Next forecast periods' }, ...per.map(p => h('a', { class: 'ot8-p' + (p.night ? ' night' : ''), href: '#weather', title: p.text || p.name },
      h('small', {}, ot8Short(p.name)), ot8Icon(p.sky || p.text, p.night, 26, p.text),
      h('b', { class: p.night ? 'lo' : 'hi' }, ot8F(p.night ? (p.temp_f_min ?? p.temp_f_max) : (p.temp_f_max ?? p.temp_f_min)) + '°')))) : '',
    h('button', { class: 'ot8-more', type: 'button', 'aria-expanded': String(OT8.open), 'aria-controls': 'ot8-panel', title: OT8.open ? 'Less' : 'More weather',
      onclick: () => { OT8.open = !OT8.open; try { localStorage.setItem('sn_ot8_open', OT8.open ? '1' : '0'); } catch { } ot8Draw(); } },
      h('span', { class: 'ot8-chev', 'aria-hidden': 'true' }), h('span', { class: 'sr' }, OT8.open ? 'Show less weather' : 'Show more weather')));

  const alerts = al.length ? h('div', { class: 'ot8-alerts', role: 'alert' }, ...al.slice(0, 3).map(a => h('button', { type: 'button', class: 'ot8-alert', onclick: () => openDetail('wx', 'alerts', a.i) },
    h('b', {}, 'Weather alert'), h('span', {}, a.event || 'weather', a.expires ? ` until ${fmtDT(a.expires)}` : ''), h('small', {}, 'heard ' + ago(a.heard))))) : '';

  const kids = [typeof sameBanner === 'function' ? sameBanner() : '', alerts, row]; // NOAA alerts decoded off the air (wxalerts.js)
  if (OT8.open) kids.push(ot8Panel(W, c, st, sens, night));
  const prevOpen = bar.querySelector('.ot8-panel') != null;
  bar.replaceChildren(...kids.filter(Boolean));
  keepNumbers(bar, 'ot8');
  if (OT8.open && !prevOpen && ot8Motion()) bar.querySelector('.ot8-panel')?.animate([{ opacity: 0, transform: 'translateY(-6px)' }, { opacity: 1, transform: 'none' }], { duration: 220, easing: 'cubic-bezier(.2,.8,.2,1)' });
}

function ot8Panel(W, c, st, sens, night) {
  const moon = ot8MoonNow(), next = ot8MoonPhases(new Date(), 2);
  const kv = (k, v) => h('div', { class: 'ot8-kv' }, h('small', {}, k), h('b', {}, v ?? '—'));
  return h('div', { class: 'ot8-panel', id: 'ot8-panel' },
    h('section', {},
      h('h3', {}, `Conditions at ${c.place || 'the NWS site'}`),
      h('div', { class: 'ot8-kvs' },
        kv('Temp', c.temp_f != null ? c.temp_f + '°F' : null), kv('Dew point', c.dewpoint_f != null ? c.dewpoint_f + '°F' : null),
        kv('Humidity', c.rh_pct != null ? c.rh_pct + '%' : null), kv('Wind', c.wind_dir === 'calm' ? 'calm' : c.wind_mph != null ? `${c.wind_dir || ''} ${c.wind_mph} mph` : null),
        kv('Pressure', c.pressure_inhg != null ? `${c.pressure_inhg.toFixed(2)}" ${c.pressure_trend || ''}`.trim() : null),
        kv('Observed', c.obs_time ? fmtTime(c.obs_time) : null)),
      h('p', { class: 'ot8-src' }, `${st.call || ''} ${st.freq_hz ? fmtF(st.freq_hz) : ''}${st.name ? ' · ' + st.name : ''}`)),
    h('section', {},
      h('h3', {}, 'Sensors heard here'),
      sens.length ? h('div', { class: 'ot8-sens' }, ...sens.slice(0, 4).map(s => {
        const r = ot8Read(s);
        return h('button', { type: 'button', class: 'ot8-sen', onclick: () => openDetail('sensor', s.key) },
          h('b', {}, r.name), h('small', {}, ot8Rank(s) === 0 ? 'yours' : ot8Rank(s) === 1 ? 'probably yours' : 'nearby'),
          h('span', {}, [r.temp != null ? Math.round(r.temp) + '°F' : null, r.rh != null ? Math.round(r.rh) + '%' : null, r.wind != null ? `${r.dir || ''} ${Math.round(r.wind)} mph`.trim() : null, r.rain != null ? r.rain.toFixed(2) + '" rain' : null].filter(Boolean).join(' · ') || 'no readings'),
          h('small', {}, 'read ' + ago(r.at)));
      })) : h('p', { class: 'ot8-none' }, 'No weather sensors heard in the last two hours. Mark yours as Mine on the Sensors page and it leads here.')),
    h('section', { class: 'ot8-fc' },
      h('h3', {}, 'Forecast'),
      (W.forecast?.periods || []).length ? h('div', { class: 'ot8-fcl' }, ...W.forecast.periods.slice(0, 6).map((p, i) => h('button', { type: 'button', class: 'ot8-fcp', onclick: () => openDetail('wx', 'forecast', i) },
        ot8Icon(p.sky || p.text, p.night, 30, p.text), h('b', {}, p.name), h('span', { class: p.night ? 'lo' : 'hi' }, ot8F(p.night ? (p.temp_f_min ?? p.temp_f_max) : (p.temp_f_max ?? p.temp_f_min)) + '°'),
        h('small', {}, p.text || '')))) : h('p', { class: 'ot8-none' }, 'No forecast heard yet.')),
    h('section', {},
      h('h3', {}, 'Almanac'),
      h('div', { class: 'ot8-kvs' }, kv('Sunrise', W.sun?.sunrise), kv('Sunset', W.sun?.sunset)),
      h('div', { class: 'ot8-moonrow' }, ot8MoonImg(moon.icon, 38, moon.name), h('span', {}, h('b', {}, moon.name), h('small', {}, `${moon.lit}% lit · ${next.map(p => `${p.name.toLowerCase()} ${ot8Day.format(p.at)}`).join(', ')}`))),
      h('a', { class: 'ot8-go', href: '#weather' }, 'Full weather page')));
}

// ---------- regional map pins ----------
// Markers, not tiles: each GIF is shrunk by a whole factor (native ÷ k) so
// nearest-neighbour scaling stays crisp, with k picked so the longest side
// lands near the size for the zoom (22 px zoomed out up to 36 px). Pins that
// would overlap one already placed (closest to the station first) are left
// out until you zoom in; every place is still in the list beside the map.
const OT8_DIMS = { 'Blowing-Snow': [138, 100], 'Clear': [100, 66], 'Cloudy': [118, 84], 'Fog': [112, 92], 'Freezing-Rain-Sleet': [126, 114], 'Freezing-Rain-Snow': [212, 164],
  'Freezing-Rain': [124, 114], 'Heavy-Snow': [136, 104], 'Ice-Snow': [146, 118], 'Light-Snow': [108, 92], 'Mostly-Clear': [94, 70], 'Mostly-Cloudy': [142, 86], 'No-Data': [104, 104],
  'Partly-Clear': [138, 70], 'Partly-Cloudy': [130, 86], 'Rain-Sleet': [124, 114], 'Rain-Snow': [138, 118], 'Rain': [124, 114], 'Scattered-Thunderstorms-Day': [66, 62],
  'Scattered-Thunderstorms-Night': [66, 62], 'Shower': [124, 102], 'Sleet': [70, 92], 'Smoke': [110, 96], 'Snow-Sleet': [108, 92], 'Sunny': [112, 108], 'Thunder': [148, 124],
  'ThunderSnow': [142, 94], 'Thunderstorm': [142, 118], 'Windy': [88, 64], 'Wintry-Mix': [134, 106] };
const ot8PinTarget = (z) => z <= 5 ? 22 : z <= 6 ? 26 : z <= 7 ? 30 : 36;
function ot8PinSize(name, z) {
  const [w, h] = OT8_DIMS[name] || [104, 104], k = Math.max(2, Math.ceil(Math.max(w, h) / ot8PinTarget(z)));
  return [Math.round(w / k), Math.round(h / k)];
}
function ot8RegionalPins(map, layer, regional, night, onPick, home) {
  const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);
  const dist = (r) => home ? (r.lat - home[0]) ** 2 + ((r.lon - home[1]) * Math.cos(home[0] * Math.PI / 180)) ** 2 : 0;
  const pins = regional.map((r) => ({ r, name: ot8IconName(r.sky, night), d: dist(r) })).sort((a, b) => a.d - b.d);
  const draw = () => {
    if (!map._loaded) return;              // no view yet: fitBounds' zoomend draws
    layer.clearLayers();
    const z = map.getZoom(), placed = [];
    if (home) { const s = map.latLngToContainerPoint(home); placed.push([s.x - 15, s.y - 15, s.x + 15, s.y + 15]); }
    const showName = z >= 8;
    for (const p of pins) {
      const [w, h] = ot8PinSize(p.name, z);
      const t = p.r.temp_f != null ? Math.round(p.r.temp_f) + '°' : '—';
      // label width estimate: Star4000 digits are ~0.48 em at 15 px
      const lw = 8 + t.length * 8 + (showName ? Math.min(14, (p.r.place || '').length) * 7 : 0);
      const H = Math.max(h, 20), W = w + 4 + lw;
      const pt = map.latLngToContainerPoint([p.r.lat, p.r.lon]);
      const box = [pt.x - w / 2 - 2, pt.y - H / 2 - 2, pt.x - w / 2 + W + 2, pt.y + H / 2 + 2];
      if (placed.some((b) => box[0] < b[2] && box[2] > b[0] && box[1] < b[3] && box[3] > b[1])) continue;
      placed.push(box);
      const html = `<div class="ot8-pin" title="${esc(p.r.place)}: ${esc(p.r.sky || '')} ${esc(t)}">`
        + `<img src="${ot8IconSrc(p.name)}" alt="" width="${w}" height="${h}" style="width:${w}px;height:${h}px" draggable="false">`
        + `<b>${esc(t)}</b>${showName ? `<span>${esc(p.r.place)}</span>` : ''}</div>`;
      L.marker([p.r.lat, p.r.lon], { icon: L.divIcon({ className: 'ot8-pin-wrap', html, iconSize: [W, H], iconAnchor: [w / 2, H / 2] }), title: p.r.place, keyboard: true, riseOnHover: true })
        .on('click', () => onPick(p.r)).addTo(layer);
    }
  };
  if (map._ot8Pins) map.off('zoomend', map._ot8Pins);
  map._ot8Pins = draw;
  map.on('zoomend', draw);
  draw();
}

// the weather page gets the 8's header over its current conditions
(() => {
  const hero = document.querySelector('#v-weather .wx-hero');
  if (hero && !hero.querySelector('.ot8-band')) hero.prepend(h('div', { class: 'ot8-band' }, h('span', { class: 'ot8-band-t' }, 'Current Conditions'), h('span', { class: 'ot8-band-s', id: 'ot8-band-s' })));
})();

addEventListener('hashchange', () => { const b = $('ot8-bar'); if (b) b.hidden = !OT8.loaded || curName() === 'weather'; });
document.addEventListener('visibilitychange', () => { if (!document.hidden) ot8Load(); });
matchMedia('(prefers-reduced-motion: reduce)').addEventListener('change', ot8Draw);
ot8Load();
setInterval(() => { if (!document.hidden) ot8Load(); }, 60000);
setInterval(() => { if (!document.hidden && OT8.loaded) ot8Draw(); }, 30000); // keep "heard N min ago" moving
