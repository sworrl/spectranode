'use strict';
// Off-grid weather and the transcript codex. Both are built by the scanner
// from what the radio actually heard: the NOAA Weather Radio broadcast for
// /api/weather, every transcribed clip for /api/codex. Nothing here comes
// from the internet, so every item says where and how long ago it was heard.

// ---------- staleness ----------
function ageMin(t) { return t && !isZero(t) ? (Date.now() - new Date(t)) / 60000 : Infinity; }
function fresh(t, okMin = 90, oldMin = 360) {
  const m = ageMin(t);
  const cls = m <= okMin ? 'ok' : m <= oldMin ? 'warn' : 'bad';
  return h('span', { class: 'pill ' + cls, title: t && !isZero(t) ? 'heard ' + fmtFull(t) : 'never heard' }, m === Infinity ? 'not heard' : 'heard ' + ago(t));
}

// ---------- glyphs ----------
// Sky words from the broadcast → one of a few glyph kinds.
function skyKind(sky) {
  const s = (sky || '').toLowerCase();
  if (/thunder|t-?storm/.test(s)) return 'storm';
  if (/snow|flurr|sleet|ice|freezing/.test(s)) return 'snow';
  if (/rain|shower|drizzle/.test(s)) return 'rain';
  if (/fog|haze|mist|smoke/.test(s)) return 'fog';
  if (/mostly cloudy|overcast|^cloudy|cloudy$/.test(s)) return 'cloudy';
  if (/partly|mostly sunny|mostly clear|few clouds|fair/.test(s)) return 'partly';
  if (/sunny|clear/.test(s)) return 'clear';
  if (/wind|breez/.test(s)) return 'wind';
  return s ? 'partly' : 'unknown';
}
function wxGlyph(sky, night, size = 48, text) {
  // the On the 8's WeatherStar icons when they're loaded (ot8.js)
  if (typeof ot8Icon === 'function') return ot8Icon(sky, night, size, text);
  const k = skyKind(sky);
  const g = svg('svg', { viewBox: '0 0 64 64', width: size, height: size, class: 'wxg', role: 'img', 'aria-label': sky || 'unknown sky' });
  const sun = (cx, cy, r) => {
    const s = svg('g', { class: 'wxg-sun' });
    for (let i = 0; i < 8; i++) {
      const a = i * Math.PI / 4;
      s.append(svg('line', { x1: cx + Math.cos(a) * (r + 4), y1: cy + Math.sin(a) * (r + 4), x2: cx + Math.cos(a) * (r + 9), y2: cy + Math.sin(a) * (r + 9) }));
    }
    s.append(svg('circle', { cx, cy, r }));
    return s;
  };
  const moon = (cx, cy, r) => svg('path', { class: 'wxg-moon', d: `M${cx + r * 0.3} ${cy - r}A${r} ${r} 0 1 0 ${cx + r} ${cy + r * 0.45}A${r * 0.8} ${r * 0.8} 0 0 1 ${cx + r * 0.3} ${cy - r}Z` });
  const cloud = (dx, dy, k2 = 1, cls = 'wxg-cloud') => svg('path', { class: cls, transform: `translate(${dx} ${dy}) scale(${k2})`, d: 'M14 44h30a10 10 0 0 0 0-20 14 14 0 0 0-26-4A10 10 0 0 0 14 44z' });
  const body = night ? moon(26, 24, 11) : sun(26, 24, 10);
  switch (k) {
    case 'clear': g.append(night ? moon(32, 32, 16) : sun(32, 32, 12)); break;
    case 'partly': g.append(body, cloud(8, 10, 0.85)); break;
    case 'cloudy': g.append(cloud(-2, -6, 0.8, 'wxg-cloud back'), cloud(6, 4)); break;
    case 'rain': g.append(cloud(4, -4));
      for (const x of [22, 32, 42]) g.append(svg('line', { class: 'wxg-rain', x1: x, y1: 46, x2: x - 4, y2: 58 })); break;
    case 'snow': g.append(cloud(4, -4));
      for (const [x, y] of [[22, 50], [32, 56], [42, 50]]) g.append(svg('circle', { class: 'wxg-snow', cx: x, cy: y, r: 2.4 })); break;
    case 'storm': g.append(cloud(4, -6, 1, 'wxg-cloud dark'), svg('path', { class: 'wxg-bolt', d: 'M34 40l-8 12h7l-4 10 12-15h-7l4-7z' })); break;
    case 'fog': g.append(cloud(4, -8, 0.9));
      for (const y of [44, 51, 58]) g.append(svg('line', { class: 'wxg-fog', x1: 12, y1: y, x2: 52, y2: y })); break;
    case 'wind': for (const [y, l] of [[24, 40], [34, 48], [44, 32]]) g.append(svg('path', { class: 'wxg-fog', d: `M8 ${y}h${l}a5 5 0 1 0-5-5` })); break;
    default: g.append(svg('text', { x: 32, y: 40, 'text-anchor': 'middle', class: 'wxg-q' }, '?'));
  }
  return g;
}
function windRose(dir, mph) {
  const deg = { N: 0, NNE: 22.5, NE: 45, ENE: 67.5, E: 90, ESE: 112.5, SE: 135, SSE: 157.5, S: 180, SSW: 202.5, SW: 225, WSW: 247.5, W: 270, WNW: 292.5, NW: 315, NNW: 337.5 }[(dir || '').toUpperCase()];
  const g = svg('svg', { viewBox: '-50 -50 100 100', class: 'wx-compass', role: 'img', 'aria-label': `wind ${dir || ''} ${mph ?? ''} mph` });
  g.append(svg('circle', { r: 44, class: 'wc-ring' }));
  for (let i = 0; i < 16; i++) { const a = i * Math.PI / 8; g.append(svg('line', { class: 'wc-tick', x1: Math.sin(a) * 40, y1: -Math.cos(a) * 40, x2: Math.sin(a) * (i % 4 ? 37 : 33), y2: -Math.cos(a) * (i % 4 ? 37 : 33) })); }
  for (const [t, x, y] of [['N', 0, -24], ['E', 26, 4], ['S', 0, 30], ['W', -26, 4]]) g.append(svg('text', { x, y, 'text-anchor': 'middle', class: 'wc-l' }, t));
  // The arrow points where the wind blows *to*; NWS names where it comes from.
  if (deg != null) g.append(svg('path', { class: 'wc-arrow', transform: `rotate(${deg + 180})`, d: 'M0 -34L7 -14H2V30H-2V-14H-7Z' }));
  else g.append(svg('text', { x: 0, y: 6, 'text-anchor': 'middle', class: 'wc-calm' }, dir || '—'));
  return g;
}

// ---------- sky effect ----------
// Behind the current-conditions card: clear/cloud/rain/snow/storm/fog, day
// or night. WebGL shader when available; Canvas 2D particles otherwise.
class SkyFx {
  constructor(canvas) {
    this.c = canvas; this.kind = 'clear'; this.night = false; this.t0 = performance.now();
    this.gl = glContext(canvas);
    if (this.gl) { try { this.setupGL(); } catch (e) { console.warn('sky GL', e); this.gl = null; } }
    if (!this.gl) this.g = canvas.getContext('2d');
    this.parts = [...Array(140)].map((_, i) => ({ x: Math.random(), y: Math.random(), s: 0.5 + Math.random(), p: i }));
  }
  setupGL() {
    const gl = this.gl;
    const fs = `precision mediump float;varying vec2 uv;uniform vec2 res;uniform float t,night,cloud,rain,snow,fog,storm;
float hash(vec2 p){return fract(sin(dot(p,vec2(127.1,311.7)))*43758.5453);}
float noise(vec2 p){vec2 i=floor(p),f=fract(p);f=f*f*(3.-2.*f);return mix(mix(hash(i),hash(i+vec2(1.,0.)),f.x),mix(hash(i+vec2(0.,1.)),hash(i+vec2(1.,1.)),f.x),f.y);}
float fbm(vec2 p){float v=0.,a=.5;for(int i=0;i<5;i++){v+=a*noise(p);p*=2.;a*=.5;}return v;}
void main(){vec2 p=uv*vec2(res.x/res.y,1.);
vec3 top=mix(vec3(.18,.45,.85),vec3(.02,.03,.10),night),bot=mix(vec3(.62,.80,.98),vec3(.08,.10,.22),night);
vec3 col=mix(bot,top,uv.y);col=mix(col,vec3(.45,.48,.55)*(1.-.75*night),cloud*.55+storm*.3);
vec2 sp=vec2(res.x/res.y*.78,.72);float d=length(p-sp);
col+=mix(vec3(1.,.85,.5),vec3(.85,.9,1.),night)*(smoothstep(.09,.07,d)*(1.-cloud*.8)+exp(-d*5.)*.35*(1.-cloud));
if(night>.5){float st=step(.997,hash(floor(p*180.)))*(1.-cloud);col+=st*.8;}
float cl=fbm(p*2.2+vec2(t*.02,0.));col=mix(col,mix(vec3(.95),vec3(.35,.38,.45),storm+night*.6),smoothstep(.45,.85,cl)*cloud);
if(rain>0.){vec2 q=vec2(p.x*60.+p.y*12.,p.y*6.+t*9.);float r=step(.94,hash(floor(q)))*smoothstep(.0,.5,fract(q.y));col=mix(col,vec3(.75,.82,.95),r*rain*.55);}
if(snow>0.){vec2 q=vec2(p.x*24.+sin(t+p.y*8.)*.4,p.y*24.+t*1.4);vec2 f=fract(q)-.5;float s=smoothstep(.12,.0,length(f))*step(.8,hash(floor(q)));col+=s*snow*.9;}
if(storm>0.){float fl=step(.985,hash(vec2(floor(t*6.),1.)));col+=fl*storm*.35;}
col=mix(col,vec3(.72,.74,.78)*(1.-.7*night),fog*smoothstep(.0,1.,1.-uv.y)*.8);
gl_FragColor=vec4(col,1.);}`;
    this.prog = glProgram(gl, QUAD_VS, fs);
    gl.useProgram(this.prog);
    glQuad(gl, this.prog);
    this.u = Object.fromEntries(['res', 't', 'night', 'cloud', 'rain', 'snow', 'fog', 'storm'].map(n => [n, gl.getUniformLocation(this.prog, n)]));
  }
  set(sky, night) { this.kind = skyKind(sky); this.night = !!night; this.frame(); }
  start() {
    cancelAnimationFrame(this.raf);
    let last = 0;
    const tick = (now) => {
      if (now - last > (this.gl ? 33 : 50) && !document.hidden) { last = now; this.frame(); }
      if (GFX.motion) this.raf = requestAnimationFrame(tick);
    };
    this.raf = requestAnimationFrame(tick);
  }
  stop() { cancelAnimationFrame(this.raf); }
  frame() {
    const k = this.kind, t = (performance.now() - this.t0) / 1000;
    const m = { cloud: { partly: 0.45, cloudy: 1, rain: 1, snow: 1, storm: 1, fog: 0.6 }[k] || 0, rain: k === 'rain' || k === 'storm' ? 1 : 0, snow: k === 'snow' ? 1 : 0, fog: k === 'fog' ? 1 : 0, storm: k === 'storm' ? 1 : 0 };
    if (this.gl) {
      fitCanvas(this.c, 0.75);
      const gl = this.gl, u = this.u;
      gl.viewport(0, 0, this.c.width, this.c.height);
      gl.uniform2f(u.res, this.c.width, this.c.height); gl.uniform1f(u.t, t); gl.uniform1f(u.night, this.night ? 1 : 0);
      for (const n of ['cloud', 'rain', 'snow', 'fog', 'storm']) gl.uniform1f(u[n], m[n]);
      gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
      return;
    }
    fitCanvas(this.c, 0.5);
    const g = this.g, W = this.c.width, H = this.c.height, n = this.night;
    const gr = g.createLinearGradient(0, 0, 0, H);
    gr.addColorStop(0, n ? '#05081a' : '#2f73d9'); gr.addColorStop(1, n ? '#151a38' : '#a6cdf7');
    g.fillStyle = gr; g.fillRect(0, 0, W, H);
    if (m.cloud) { g.fillStyle = n ? `rgba(40,44,60,${0.5 * m.cloud})` : `rgba(110,118,135,${0.45 * m.cloud})`; g.fillRect(0, 0, W, H); }
    const sx = W * 0.78, sy = H * 0.28;
    if (m.cloud < 1) {
      const sg = g.createRadialGradient(sx, sy, 0, sx, sy, H * 0.5);
      sg.addColorStop(0, n ? 'rgba(220,230,255,.9)' : 'rgba(255,240,190,1)'); sg.addColorStop(0.12, n ? 'rgba(220,230,255,.35)' : 'rgba(255,220,140,.5)'); sg.addColorStop(1, 'rgba(255,255,255,0)');
      g.globalAlpha = 1 - m.cloud * 0.8; g.fillStyle = sg; g.fillRect(0, 0, W, H); g.globalAlpha = 1;
    }
    if (n && m.cloud < 1) { g.fillStyle = 'rgba(255,255,255,.7)'; for (const q of this.parts.slice(0, 60)) g.fillRect(q.x * W, q.y * H * 0.7, 1, 1); }
    if (m.cloud) {
      for (let i = 0; i < 7; i++) {
        const x = ((i * 0.23 + t * 0.006 * (1 + i % 3)) % 1.3 - 0.15) * W, y = H * (0.12 + 0.09 * (i % 4)), r = H * (0.22 + 0.05 * (i % 3));
        const cg = g.createRadialGradient(x, y, 0, x, y, r);
        const c0 = m.storm || n ? '90,96,112' : '245,247,252';
        cg.addColorStop(0, `rgba(${c0},${0.55 * m.cloud})`); cg.addColorStop(1, `rgba(${c0},0)`);
        g.fillStyle = cg; g.fillRect(x - r, y - r, 2 * r, 2 * r);
      }
    }
    if (m.rain) {
      g.strokeStyle = 'rgba(200,215,240,.55)'; g.lineWidth = 1;
      g.beginPath();
      for (const q of this.parts) { const y = ((q.y + t * 0.9 * q.s) % 1) * H, x = (q.x * W + y * 0.2) % W; g.moveTo(x, y); g.lineTo(x - 2, y + 7 * q.s); }
      g.stroke();
    }
    if (m.snow) {
      g.fillStyle = 'rgba(255,255,255,.85)';
      for (const q of this.parts) { const y = ((q.y + t * 0.08 * q.s) % 1) * H, x = (q.x * W + Math.sin(t + q.p) * 6) % W; g.beginPath(); g.arc(x, y, 1.2 * q.s, 0, 7); g.fill(); }
    }
    if (m.storm && Math.sin(t * 7.3) > 0.995) { g.fillStyle = 'rgba(255,255,255,.25)'; g.fillRect(0, 0, W, H); }
    if (m.fog) { const fg = g.createLinearGradient(0, H * 0.3, 0, H); fg.addColorStop(0, 'rgba(200,205,212,0)'); fg.addColorStop(1, 'rgba(200,205,212,.75)'); g.fillStyle = fg; g.fillRect(0, 0, W, H); }
  }
}

// ---------- weather view ----------
let WX = null;
const fmtT = (v) => v == null ? '—' : Math.round(v) + '°';
function isNightNow(sun) {
  if (!sun?.sunrise || !sun?.sunset) { const hr = new Date().getHours(); return hr < 7 || hr >= 19; }
  const toMin = (s) => { const [a, b] = s.split(':').map(Number); return a * 60 + b; };
  const now = new Date(), m = now.getHours() * 60 + now.getMinutes();
  return m < toMin(sun.sunrise) || m > toMin(sun.sunset);
}
const wxItem = (kind, i) => () => openDetail('wx', kind, i ?? 0);
view('weather', {
  enter() {
    if (!this.fx) { this.fx = new SkyFx($('wx-sky')); }
    this.fx.start();
    this.every(() => this.load(), 30000);
    this.every(() => this.draw(), 30000); // keep "heard N min ago" moving
  },
  leave() { this.fx?.stop(); this.map?.remove(); this.map = null; this.zonesHooked = false; },
  async load() {
    try { WX = await api('api/weather'); this.err = null; }
    catch (e) { this.err = /404/.test(e.message) ? 'The scanner on this node doesn’t build the weather report yet. Update the scanner to get it.' : e.message; }
    this.draw();
  },
  // not render(): app.js calls render() on every live event
  draw() {
    const host = $('wx-body'); if (!host) return;
    $('v-weather').classList.toggle('nodata', !WX);
    if (!WX) { $('wx-now').replaceChildren(h('div', { class: 'wx-empty' }, this.err || 'Loading…')); return; }
    const st = WX.station || {}, c = WX.current || {}, night = isNightNow(WX.sun);
    this.fx.set(c.sky, night);
    $('wx-prov').replaceChildren(
      h('span', {}, 'Offline weather from what this station hears: '),
      h('b', {}, `${st.call || 'NOAA Weather Radio'} ${st.freq_hz ? fmtF(st.freq_hz) : ''}`), st.name ? ` · ${st.name}` : '', st.office ? ` · NWS ${st.office}` : '', ' · ', fresh(st.last_heard, 20, 120));
    $('wx-now').replaceChildren(
      h('div', { class: 'wx-now-main clickable', onclick: wxItem('current') },
        h('div', { class: 'wx-now-g' }, wxGlyph(c.sky, night, 96)),
        h('div', {},
          h('div', { class: 'wx-temp' }, fmtT(c.temp_f), h('span', {}, 'F')),
          h('div', { class: 'wx-sky' }, c.sky || 'sky not reported'),
          h('div', { class: 'wx-place' }, `${c.place || '—'}${c.obs_time ? ' · observed ' + fmtTime(c.obs_time) : ''}`),
          h('div', { class: 'wx-fresh' }, fresh(c.heard)))),
      h('div', { class: 'wx-now-side' },
        h('div', { class: 'wx-stat clickable', onclick: wxItem('current') }, windRose(c.wind_dir, c.wind_mph), h('div', {}, h('b', {}, c.wind_dir === 'calm' ? 'Calm' : `${c.wind_dir || '—'} ${c.wind_mph ?? ''}${c.wind_mph != null ? ' mph' : ''}`), h('small', {}, 'wind'))),
        h('div', { class: 'wx-stat clickable', onclick: wxItem('current') }, ring((c.rh_pct ?? 0) / 100, { size: 74, stroke: 7, color: '#38bdf8', label: c.rh_pct != null ? c.rh_pct + '%' : '—', sub: 'RH' }), h('div', {}, h('b', {}, `dew ${fmtT(c.dewpoint_f)}`), h('small', {}, 'humidity'))),
        h('div', { class: 'wx-stat clickable', onclick: wxItem('current') }, h('div', { class: 'wx-baro' }, h('b', {}, c.pressure_inhg != null ? c.pressure_inhg.toFixed(2) : '—'), h('span', {}, '"Hg'),
          h('i', { class: 'trend ' + (c.pressure_trend || '') }, { rising: '↗︎', falling: '↘︎', steady: '→' }[c.pressure_trend] || '')), h('div', {}, h('b', {}, c.pressure_trend || '—'), h('small', {}, 'pressure')))));
    // alerts first: they matter most
    const al = WX.alerts || [];
    $('wx-alerts').replaceChildren(...al.map((a, i) => h('div', { class: 'wx-alert clickable', onclick: wxItem('alerts', i) },
      h('b', {}, 'Alert: ' + (a.event || 'weather')), h('div', {}, a.text || ''), h('div', { class: 'small' }, fresh(a.heard, 60, 240), a.expires ? ` · until ${fmtDT(a.expires)}` : ''))));
    // forecast
    const f = WX.forecast;
    $('wx-fc').replaceChildren(
      h('h2', {}, 'Extended Forecast', f?.zone ? h('span', { class: 'small muted' }, f.zone) : '', f ? h('span', { class: 'h2link' }, fresh(f.heard, 360, 720)) : ''),
      h('div', { class: 'wx-periods' }, ...(f?.periods?.length ? f.periods.map((p, i) => h('div', { class: 'wx-period clickable' + (p.night ? ' night' : ''), onclick: wxItem('forecast', i) },
        h('div', { class: 'wp-name' }, p.name), wxGlyph(p.sky || p.text, p.night, 54, p.text),
        h('div', { class: 'wp-t' }, p.night ? h('span', { class: 'lo' }, fmtT(p.temp_f_min ?? p.temp_f_max)) : h('span', { class: 'hi' }, fmtT(p.temp_f_max ?? p.temp_f_min))),
        p.pop_pct != null ? h('div', { class: 'wp-pop' }, `rain ${p.pop_pct}%`) : '',
        h('div', { class: 'wp-text' }, p.text || ''),
        p.wind ? h('div', { class: 'small muted' }, p.wind) : ''))
        : [h('div', { class: 'empty' }, 'No forecast heard yet.')])));
    // history charts
    const hs = (WX.history || []).filter(x => x.obs_time);
    const pts = (k) => hs.filter(x => x[k] != null).map(x => [+new Date(x.obs_time), x[k]]);
    $('wx-hist').replaceChildren(h('h2', {}, 'Since the radio started listening', h('span', { class: 'small muted' }, `${hs.length} hourly observations`)),
      hs.length > 1 ? h('div', { class: 'wx-charts' },
        lineChart([{ name: 'Temperature °F', color: '#faa81a', pts: pts('temp_f') }, { name: 'Dew point °F', color: '#38bdf8', pts: pts('dewpoint_f') }], { height: 150, yFmt: (v) => v.toFixed(0) + '°' }),
        lineChart([{ name: 'Pressure "Hg', color: '#b58cf0', pts: pts('pressure_inhg') }], { height: 150, yFmt: (v) => v.toFixed(2) }),
        lineChart([{ name: 'Wind mph', color: '#2bb3bf', pts: pts('wind_mph') }, { name: 'RH %', color: '#8ec5ff', pts: pts('rh_pct') }], { height: 150, yFmt: (v) => v.toFixed(0) }))
        : h('div', { class: 'empty' }, 'Charts fill in as hourly observations are heard.'));
    // synopsis, climate, sun, rivers
    const sy = WX.synopsis, cl = WX.climate, sun = WX.sun;
    $('wx-misc').replaceChildren(
      h('div', { class: 'card clickable', onclick: sy && wxItem('synopsis') }, h('h2', {}, 'Synopsis', sy ? h('span', { class: 'h2link' }, fresh(sy.heard, 360, 720)) : ''), h('p', { class: 'wx-prose' }, sy?.text || 'Not heard yet.')),
      h('div', { class: 'card clickable', onclick: cl && wxItem('climate') }, h('h2', {}, 'Climate summary', cl ? h('span', { class: 'h2link' }, fresh(cl.heard, 720, 1440)) : ''),
        cl ? h('div', {}, h('div', { class: 'wx-hl' }, h('span', { class: 'hi' }, fmtT(cl.high_f)), h('span', { class: 'lo' }, fmtT(cl.low_f)), h('span', { class: 'pr' }, cl.precip_in != null ? `${cl.precip_in}" precip` : '')),
          h('div', { class: 'small muted' }, cl.date || ''), cl.text ? h('p', { class: 'wx-prose' }, cl.text) : '') : h('p', { class: 'muted' }, 'Not heard yet.')),
      h('div', { class: 'card clickable', onclick: sun && wxItem('sun') }, h('h2', {}, 'Sun', sun ? h('span', { class: 'h2link' }, fresh(sun.heard, 1440, 2880)) : ''), sunArc(sun)),
      typeof ot8Almanac === 'function' ? ot8Almanac(sun) : '',
      // rivers get their own full-width row: a long list beside three short cards stretched them all
      h('div', { class: 'card wx-rivers' }, h('h2', {}, 'Rivers', (WX.rivers || []).length ? h('span', { class: 'small muted' }, `${WX.rivers.length} gauges`) : ''),
        (WX.rivers || []).length ? h('div', { class: 'wx-gauges' }, ...WX.rivers.map((r, i) => [r, i]).sort((a, b) => a[0].gauge.localeCompare(b[0].gauge)).map(([r, i]) => h('div', { class: 'wx-gauge clickable', tabindex: 0, onclick: wxItem('rivers', i), onkeydown: (ev) => { if (ev.key === 'Enter') wxItem('rivers', i)(); } },
          h('div', { class: 'wx-gauge-n' }, h('b', {}, r.gauge), r.river ? h('span', { class: 'small muted' }, r.river) : ''),
          h('div', { class: 'wx-gauge-v' }, r.stage_ft != null ? [h('b', {}, String(r.stage_ft)), h('span', {}, ' ft')] : h('span', { class: 'muted' }, '—')),
          fresh(r.heard, 720, 1440))))
          : h('p', { class: 'muted' }, 'No river stages heard yet.')),
      ...(typeof wxpCards === 'function' ? wxpCards() : [])); // area forecasts, listening schedule (wxplace.js)
    this.regional();
  },
  regional() {
    const rg = (WX?.regional || []).filter(r => r.lat != null && r.lon != null);
    // a place opens its own weather screen (wxplace.js)
    const pick = (r, i) => () => (typeof wxOpenPlace === 'function' ? wxOpenPlace(r, i) : openDetail('wx', 'regional', i));
    $('wx-reg-list').replaceChildren(...(WX?.regional || []).map((r, i) => h('div', { class: 'wx-reg clickable', onclick: pick(r, i) },
      wxGlyph(r.sky, isNightNow(WX.sun), 30), h('b', {}, r.place), h('span', { class: 'muted small' }, r.state || ''), h('span', { class: 'wx-reg-t' }, fmtT(r.temp_f)), h('span', { class: 'small' }, fresh(r.heard)))));
    if (!rg.length) { $('wx-map').hidden = true; return; }
    $('wx-map').hidden = false;
    if (!this.map) {
      this.map = L.map('wx-map', { zoomControl: true, attributionControl: true });
      addBaseMaps(this.map, 'wx');
      this.layer = L.layerGroup().addTo(this.map);
      this.fitted = false;
    }
    this.layer.clearLayers();
    const night = isNightNow(WX.sun);
    if (typeof ot8RegionalPins === 'function') ot8RegionalPins(this.map, this.layer, rg, night, (r) => pick(r, WX.regional.indexOf(r))(), homePos());
    else for (const r of rg) {
      const i = WX.regional.indexOf(r);
      const el = h('div', { class: 'wx-pin' }, wxGlyph(r.sky, night, 30), h('b', {}, fmtT(r.temp_f)), h('span', {}, r.place));
      L.marker([r.lat, r.lon], { icon: L.divIcon({ className: 'wx-pin-wrap', html: el.outerHTML, iconSize: [120, 34], iconAnchor: [17, 17] }), title: r.place })
        .on('click', pick(r, i)).addTo(this.layer);
    }
    const home = homePos();
    if (home) { this.stLayer ||= L.layerGroup().addTo(this.map); this.stLayer.clearLayers(); stationMarker(this.map, home, this.stLayer); }
    if (!this.fitted) { this.map.fitBounds(L.latLngBounds(rg.map(r => [r.lat, r.lon]).concat(home ? [home] : [])), { padding: [40, 40] }); this.fitted = true; }
    setTimeout(() => this.map?.invalidateSize(), 60);
    if (typeof wxpRegionHook === 'function' && !this.zonesHooked) { this.zonesHooked = true; wxpRegionHook(this.map); } // zone outlines (wxplace.js)
  },
});
function sunArc(sun) {
  if (!sun?.sunrise) return h('p', { class: 'muted' }, 'Not heard yet.');
  const toMin = (s) => { const [a, b] = s.split(':').map(Number); return a * 60 + b; };
  const r0 = toMin(sun.sunrise), r1 = toMin(sun.sunset), now = new Date(), m = now.getHours() * 60 + now.getMinutes();
  const f = Math.max(0, Math.min(1, (m - r0) / (r1 - r0)));
  const a = Math.PI * (1 - f), x = 100 + Math.cos(a) * 80, y = 90 - Math.sin(a) * 70;
  const g = svg('svg', { viewBox: '0 0 200 110', class: 'sunarc' },
    svg('path', { d: 'M20 90A80 70 0 0 1 180 90', class: 'sa-path' }), svg('line', { x1: 8, y1: 90, x2: 192, y2: 90, class: 'sa-hz' }));
  if (m > r0 && m < r1) g.append(svg('circle', { cx: x, cy: y, r: 7, class: 'sa-sun' }));
  g.append(svg('text', { x: 20, y: 106, 'text-anchor': 'middle' }, sun.sunrise), svg('text', { x: 180, y: 106, 'text-anchor': 'middle' }, sun.sunset));
  const dl = r1 - r0;
  return h('div', {}, g, h('div', { class: 'small muted', style: 'text-align:center' }, `${Math.floor(dl / 60)} h ${dl % 60} min of daylight`));
}

// detail: any weather item, with the transcript it was parsed from
async function hitsByIds(ids) {
  ids = (ids || []).filter(Boolean);
  if (!ids.length) return [];
  let have = (LIVE.hits || []).filter(x => ids.includes(x.id));
  if (have.length < ids.length) { await loadHits(1000); have = LIVE.hits.filter(x => ids.includes(x.id)); }
  return ids.map(id => have.find(x => x.id === id) || { id, missing: true });
}
function sourceClips(hits) {
  if (!hits.length) return h('p', { class: 'muted' }, 'No source clip recorded for this item.');
  return h('div', { class: 'src-clips' }, ...hits.map(x => x.missing ? h('div', { class: 'small muted' }, `clip ${x.id} (no longer in the scanner log)`)
    : h('div', { class: 'src-clip' },
      h('div', { class: 'small muted' }, `${fmtFull(x.start)} · ${fmtF(x.freq_hz)} · ${x.name || ''} · ${Math.round(x.duration_s)} s · SNR ${x.snr_db?.toFixed(1)} dB`),
      x.transcript ? h('blockquote', { class: 'tx' }, x.transcript) : h('p', { class: 'muted' }, x.transcript_status || 'no transcript'),
      x.audio ? playBtn('api/scanner/audio/' + encodeURIComponent(x.audio), `${fmtF(x.freq_hz)} ${x.name || ''} · ${fmtDT(x.start)}`) : '')));
}
DETAIL.wx = async (kind, i) => {
  if (!WX) WX = await api('api/weather');
  const it = Array.isArray(WX[kind]) ? WX[kind][+i] : kind === 'forecast' ? WX.forecast?.periods?.[+i] : WX[kind];
  if (!it) throw new Error('no longer in the report');
  const names = { current: 'Current conditions', regional: it.place, forecast: it.name, alerts: it.event, synopsis: 'Synopsis', climate: 'Climate summary', sun: 'Sunrise and sunset', rivers: it.gauge };
  $('d-title').replaceChildren(wxGlyph(it.sky || it.text, it.night, 28), ' ', `${names[kind] || kind}`);
  const pairs = Object.entries(it).filter(([k, v]) => !['source', 'sources', 'raw', 'text'].includes(k) && v != null && typeof v !== 'object')
    .map(([k, v]) => [k.replace(/_/g, ' '), /heard|time|expires/.test(k) && typeof v === 'string' && v.includes('T') ? `${fmtFull(v)} (${ago(v)})` : String(v)]);
  const ids = [].concat(it.sources || [], it.source ? [it.source] : [], kind === 'forecast' ? WX.forecast?.sources || [] : []);
  const st = WX.station || {};
  $('d-body').replaceChildren(h('div', { class: 'd-grid' },
    section('Parsed', dl(pairs), it.text ? h('blockquote', { class: 'tx' }, it.text) : ''),
    section('Provenance', dl([['Station', `${st.call || ''} ${st.freq_hz ? fmtF(st.freq_hz) : ''} ${st.name || ''}`], ['Heard', it.heard ? `${fmtFull(it.heard)} (${ago(it.heard)})` : null], ['Raw', it.raw || null]]))),
    section('Heard on air', sourceClips(await hitsByIds(ids))));
};

// ---------- codex ----------
view('codex', {
  entries: [], byId: new Map(), next: null, q: '', freq: '', cat: '',
  enter() {
    if (!this.init) {
      this.init = true;
      $('cx-q').addEventListener('input', () => { clearTimeout(this.qt); this.qt = setTimeout(() => { this.q = $('cx-q').value.trim(); this.reset(); }, 300); });
      this.io = new IntersectionObserver((es) => { if (es.some(e => e.isIntersecting)) this.older(); }, { rootMargin: '600px' });
      this.io.observe($('cx-more'));
    }
    this.reset();
    this.every(() => this.newer(), 15000);
  },
  qs(extra) {
    const p = new URLSearchParams({ limit: 100, ...extra });
    if (this.q) p.set('q', this.q);
    if (this.freq) p.set('freq', this.freq);
    if (this.cat) p.set('cat', this.cat);
    return p;
  },
  async reset() {
    this.entries = []; this.byId = new Map(); this.next = null; this.done = false; this.err = null;
    $('cx-list').replaceChildren();
    await this.older(true);
  },
  async older(first) {
    if (this.loading || (this.done && !first)) return;
    this.loading = true;
    try {
      const d = await api('api/codex?' + this.qs(this.next ? { before: this.next } : {}));
      for (const e of d.entries || []) if (!this.byId.has(e.id)) { this.byId.set(e.id, e); this.entries.push(e); }
      this.next = d.next_before || null;
      this.done = !d.next_before || !(d.entries || []).length;
    } catch (e) { this.err = /404/.test(e.message) ? 'The scanner on this node doesn’t build the codex yet. Update the scanner to get it.' : e.message; this.done = true; }
    this.loading = false;
    this.draw();
  },
  async newer() {
    if (!this.entries.length) { if (!this.loading && this.err == null) this.older(true); return; }
    const after = this.entries.reduce((m, e) => e.last_heard > m ? e.last_heard : m, '');
    try {
      const d = await api('api/codex?' + this.qs({ after }));
      let changed = false;
      for (const e of d.entries || []) {
        const old = this.byId.get(e.id);
        if (old) Object.assign(old, e, { fresh: true }); else { e.fresh = true; this.byId.set(e.id, e); this.entries.push(e); }
        changed = true;
      }
      if (changed) this.draw();
    } catch { }
  },
  draw() {
    const list = [...this.entries].sort((a, b) => (b.last_heard > a.last_heard) - (b.last_heard < a.last_heard));
    // filter chips from what has been loaded
    const chans = new Map(), cats = new Map();
    for (const e of list) { chans.set(e.freq_hz, e.name || fmtF(e.freq_hz)); cats.set(e.category, (cats.get(e.category) || 0) + 1); }
    $('cx-chips').replaceChildren(
      h('button', { class: 'cxchip' + (!this.cat && !this.freq ? ' on' : ''), onclick: () => { this.cat = ''; this.freq = ''; this.reset(); } }, 'Everything'),
      ...[...cats.keys()].filter(Boolean).map(c => h('button', { class: 'cxchip' + (this.cat === c ? ' on' : ''), style: `--c:${FDB_CAT[c] || '#6b7280'}`, onclick: () => { this.cat = this.cat === c ? '' : c; this.reset(); } }, c.replace(/_/g, ' '))),
      h('span', { class: 'cxsep' }),
      ...[...chans.entries()].slice(0, 16).map(([f, n]) => h('button', { class: 'cxchip ch' + (this.freq === String(f) ? ' on' : ''), onclick: () => { this.freq = this.freq === String(f) ? '' : String(f); this.reset(); } }, h('span', { class: 'mono' }, (f / 1e6).toFixed(3)), ' ', n)));
    const out = [];
    let day = '';
    for (const e of list) {
      const d = new Date(e.last_heard).toLocaleDateString([], { weekday: 'long', month: 'long', day: 'numeric' });
      if (d !== day) { day = d; out.push(h('div', { class: 'cx-day' }, d)); }
      const el = h('div', { class: 'cx-e clickable' + (e.fresh ? ' fresh' : ''), style: `--c:${FDB_CAT[e.category] || '#6b7280'}`, onclick: () => openDetail('codex', e.id) },
        h('div', { class: 'cx-t' }, h('b', {}, fmtTime(e.last_heard)), e.count > 1 ? h('span', { class: 'cx-n', title: `heard ${e.count} times, first ${fmtFull(e.first_heard)}` }, '×' + e.count) : ''),
        h('div', { class: 'cx-b' },
          h('div', { class: 'cx-src' }, h('span', { class: 'mono' }, (e.freq_hz / 1e6).toFixed(4)), ' ', h('b', {}, e.name || 'unlisted'), ' ', catChip(e.category), e.kind ? h('span', { class: 'small muted' }, ' ' + e.kind) : ''),
          h('div', { class: 'cx-text' }, e.text),
          e.count > 1 ? h('div', { class: 'small muted' }, `first heard ${fmtDT(e.first_heard)} · last ${ago(e.last_heard)}`) : ''));
      e.fresh = false;
      out.push(el);
    }
    $('cx-list').replaceChildren(...(out.length ? out : [h('div', { class: 'empty' }, this.err || (this.loading ? 'Loading…' : 'Nothing transcribed matches.'))]));
    $('cx-more').textContent = this.done ? (list.length ? `${list.length} entries · the beginning of the record` : '') : 'loading older…';
    $('cx-count').textContent = list.length ? `${list.length} entries loaded` : '';
  },
});
DETAIL.codex = async (id) => {
  const e = VIEWS.codex.byId.get(id);
  if (!e) throw new Error('not loaded');
  $('d-title').replaceChildren(catChip(e.category), ' ', `${fmtF(e.freq_hz)} · ${e.name || ''}`);
  $('d-body').replaceChildren(
    h('blockquote', { class: 'tx big' }, e.text),
    h('div', { class: 'd-grid' }, section('Record', dl([['Heard', `${e.count}×`], ['First', fmtFull(e.first_heard)], ['Last', `${fmtFull(e.last_heard)} (${ago(e.last_heard)})`], ['Kind', e.kind], ['Channel', `${fmtF(e.freq_hz)} ${e.name || ''}`]]))),
    section(`Source clips (${(e.sources || []).length})`, sourceClips(await hitsByIds((e.sources || []).slice(-12).reverse()))));
};
