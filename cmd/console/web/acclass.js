'use strict';
// Aircraft categories and their colors, shared by the console (aircraft
// list, legend) and our tar1090 map (deploy/hub/tar1090/overlay). Everything
// is derived offline from what readsb and the databases already give us:
// the ADS-B emitter category (A1-A7, B1-B7, C1-C5), the ICAO type
// designator and its class (L2J = landplane, 2 engines, jet) and wake
// category, the military flag (ICAO ranges + tar1090-db), the
// owner/operator from the registry and the callsign.
//
// classify() returns one category id. Palettes give each id a fill and an
// outline for a dark map and a light map; alert sets (military, emergency
// squawks) replace the fill with a color that cycles over time.

(function (root) {
  // ---------------------------------------------------------------- tables
  const set = (s) => new Set(s.split(/\s+/).filter(Boolean));

  const FIGHTER = set('F14 F15 F16 F18 F18H F18S F22 F35 F117 A10 A4 AV8 AV8B HAR F4 F5 F104 F86 EUFI TOR RFAL MIR2 MIRA JAS3 JAS39 GRIP SU24 SU25 SU27 SU30 SU33 SU34 SU35 SU57 MG21 MG23 MG25 MG29 MG31 J10 J11 J15 J16 J20 JF17 KFIR TEJAS EA6B A6 F111');
  const BOMBER = set('B52 B1 B2 B21 TU95 T160 TU22 TU16 H6');
  const TANKER = set('K35R K35E K35T KC10 K46 KC46 KC2 K30');
  const TANKER_MIL_AIRFRAME = set('DC10 A332 A310 B762 B763 B764 A330 MRTT');
  const ISR = set('E3TF E3CF E6 E737 E7 E8 R135 RC35 P8 P3 P1 E2 E2C E2D U2 Q1 Q4 Q9 Q25 RQ4 MQ9 MQ1 EP3 E4 E9 GLHK WC35 OC35 E767 A50 SB39 S340 SR71');
  const TRAINER = set('T38 T7 TEX2 HAWK PC21 PC7 PC9 M346 M345 L39 L159 MB39 T45 G12T TUCA K8 YK13 T50 T1 BE40 AJET ALJT');
  const TRANSPORT = set('C17 C5 C5M C130 C30J C160 C27J C295 CN35 A400 C2 E390 KC39 IL76 IL78 A124 AN12 AN26 AN32 Y8 Y9 Y20 C141 C135');
  const WARBIRD = set('P51 T28 T6 F86 P38 B17 B25 P40 F4U SPIT HURI CORS F8F TBM YK52 YK18 L29 L39 MG15 MG17 MG21 T33 A1 A26 B29 C47 DC3 HAWK F5 F104 SB2C P47 FURY');
  const REGIONAL = set('CRJ1 CRJ2 CRJ7 CRJ9 CRJX E135 E145 E45X E170 E75L E75S E190 E195 E290 E295 F70 F100 RJ70 RJ85 RJ1H B461 B462 B463 SU95 J328 A148 A158 AJ27 E120 MRJ');
  const TURBOPROP_AIRLINER = set('AT43 AT44 AT45 AT46 AT72 AT73 AT75 AT76 ATP DH8A DH8B DH8C DH8D DHC7 DHC6 SF34 SB20 E120 J31 J32 J41 D328 F27 F50 AN24 AN26 L410 B190 SW4 C212 MA60 Y12 BN2T S340 L610 IL18 AN72');
  const BIZ_DESC = /GULFSTREAM|CITATION|CHALLENGER|GLOBAL|LEARJET|FALCON|HAWKER|LEGACY|PRAETOR|PHENOM|LINEAGE|HONDAJET|HONDA|PREMIER|BEECHJET|SABRELINER|WESTWIND|ASTRA|GALAXY|JETSTAR|MYSTERE|EMB-5|EMB-6|PC-24|VISION|ECLIPSE|CJ\d|MUSTANG|DIAMOND|JET/;
  const BIZ = set('C25A C25B C25C C25M C500 C501 C510 C525 C526 C550 C551 C55B C560 C56X C650 C680 C68A C700 C750 CL30 CL35 CL60 GL5T GL6T GL7T GLEX GLF2 GLF3 GLF4 GLF5 GLF6 GALX G150 G280 ASTR FA10 FA20 FA50 FA5X FA6X FA7X FA8X F2TH F900 LJ23 LJ24 LJ25 LJ31 LJ35 LJ40 LJ45 LJ55 LJ60 LJ70 LJ75 E50P E55P E545 E550 E35L PC24 HDJT SF50 EA50 BE40 PRM1 H25A H25B H25C SBR1 WW24 E135 BCS1');

  const CARGO_CS = set('FDX UPS GTI ABX ATN CKS CLX BOX GEC SOO PAC NCR DHK DHX DHL BCS CAO CKK AJT KFS WGN CJT MPH AMF MTN CPT WIG FDY SRR TAY ICL LCO MXY ABW CSB AHK UCA CXB QTR_C');
  const CARGO_OWN = /FEDERAL EXPRESS|FEDEX|UNITED PARCEL|ATLAS AIR|KALITTA|ABX AIR|AIR TRANSPORT INT|AMAZON|CARGO|FREIGHT|\bDHL\b|POLAR AIR|SOUTHERN AIR|WESTERN GLOBAL|AMERIJET|AMERIFLIGHT|MOUNTAIN AIR CARGO|WIGGINS|CARGOJET|NATIONAL AIR CARGO|AIR CARGO/;
  const MED_OWN = /MEDICAL|MED[- ]?TRANS|MEDEVAC|AIR METHODS|LIFE ?FLIGHT|LIFE ?STAR|LIFE ?NET|LIFE ?LINE|LIFE ?GUARD|AIR ?LIFE|CARE ?FLIGHT|CARE ?FLITE|AIR EVAC|HOSPITAL|AMBULANCE|PHI AIR MEDICAL|REACH AIR|CALSTAR|GUARDIAN FLIGHT|STAT ?MEDEVAC|MERCY|ANGEL ?FLIGHT|HEALTH ?(SYSTEM|NET|CARE)|EMS\b|SHOCK TRAUMA/;
  const MED_CS = /^(LIFE|MEDX|MEDIC|EVAC|STAT|ANGEL|MERCY|CARE|LFLT|REACH|AMBUL)\d/;
  const POLICE_OWN = /POLICE|SHERIFF|STATE PATROL|HIGHWAY PATROL|LAW ENFORCEMENT|PUBLIC SAFETY|CONSTABULARY|TROOPER|GENDARMERIE|POLIZEI|MARSHALS|DRUG ENFORCEMENT|BUREAU OF INVESTIGATION/;
  const POLICE_CS = /^(POLICE|COPTER|TROOPR|SHERIF|N?PD\d)/;
  const GOV_OWN = /FEDERAL AVIATION|AVIATION ADMIN|U ?S DEPARTMENT|UNITED STATES DEPARTMENT|DEPARTMENT OF|DEPT OF|\bNASA\b|NATIONAL AERONAUTICS|\bNOAA\b|NATIONAL OCEANIC|CUSTOMS|BORDER PROTECTION|HOMELAND|FOREST SERVICE|BUREAU OF|STATE OF |COMMONWEALTH OF|GOVERNMENT|MINISTRY|FISH (AND|&) WILDLIFE|CORPS OF ENGINEERS|TENNESSEE VALLEY|GEOLOGICAL SURVEY|CIVIL AIR PATROL|COAST GUARD|FIRE (DEPT|DEPARTMENT|PROTECTION)|CAL FIRE|COUNTY OF |CITY OF /;
  const GOV_CS = /^(NASA|NOAA|FAA\d|FLC|CBP|OMAHA|CAP\d|CPF|USFS|TANKER|FIRE)/;

  // ---------------------------------------------------------------- categories
  // group, id, label, the tar1090 shape shown in the legend.
  const GROUPS = [
    ['airline', 'Airline', [
      ['wide', 'Widebody', 'heavy_2e'],
      ['narrow', 'Narrowbody', 'airliner'],
      ['regional', 'Regional jet', 'jet_swept'],
      ['turboprop', 'Turboprop airliner', 'twin_large'],
      ['cargo', 'Cargo / freighter', 'heavy_4e'],
    ]],
    ['ga', 'Business and general aviation', [
      ['bizjet', 'Business jet', 'jet_nonswept'],
      ['ga_turbine', 'Single turboprop', 'single_turbo'],
      ['ga_twin', 'GA twin', 'twin_small'],
      ['ga_single', 'GA single piston', 'cessna'],
      ['light_sport', 'Ultralight / light sport', 'cessna'],
      ['warbird', 'Warbird (civil)', 'hi_perf'],
    ]],
    ['rotor', 'Rotorcraft', [
      ['heli', 'Helicopter', 'helicopter'],
    ]],
    ['public', 'Public service', [
      ['medical', 'Air medical', 'helicopter'],
      ['police', 'Law enforcement', 'helicopter'],
      ['gov', 'Government / agency', 'jet_nonswept'],
    ]],
    ['sport', 'Sport and unmanned', [
      ['glider', 'Glider', 'glider'],
      ['balloon', 'Balloon / airship', 'balloon'],
      ['uav', 'UAV / drone', 'uav'],
      ['special', 'Parachutist / space / other', 'para'],
    ]],
    ['mil', 'Military', [
      ['mil_fighter', 'Fighter / attack', 'hi_perf'],
      ['mil_bomber', 'Bomber', 'b52'],
      ['mil_tanker', 'Tanker', 'heavy_4e'],
      ['mil_isr', 'ISR / AWACS / patrol', 'e3awacs'],
      ['mil_transport', 'Transport / VIP', 'c17'],
      ['mil_trainer', 'Trainer', 't38'],
      ['mil_rotor', 'Helicopter / tiltrotor', 'blackhawk'],
      ['mil_other', 'Military, other', 'jet_swept'],
    ]],
    ['surface', 'Surface', [
      ['ground', 'Ground vehicle', 'ground_service'],
      ['obstacle', 'Tower / obstacle', 'ground_tower'],
    ]],
    ['unknown', 'Unknown', [
      ['unknown', 'Unknown', 'unknown'],
    ]],
  ];
  const CATS = {};
  for (const [g, glabel, list] of GROUPS) for (const [id, label, shape] of list) CATS[id] = { id, label, group: g, groupLabel: glabel, shape };
  const MIL_IDS = Object.values(CATS).filter(c => c.group === 'mil').map(c => c.id);

  // ---------------------------------------------------------------- classify
  // x: { cat, type, cls, wtc, desc, mil, ownOp, flight, reg, alt }
  function classify(x) {
    const cat = (x.cat || '').toUpperCase();
    const type = (x.type || '').toUpperCase().trim();
    const cls = (x.cls || '').toUpperCase();
    const wtc = (x.wtc || '').toUpperCase();
    const desc = (x.desc || '').toUpperCase();
    const own = (x.ownOp || '').toUpperCase();
    const cs = (x.flight || '').toUpperCase().trim();
    const kind = cls[0] || '';            // L S A H G T(tiltrotor) B(balloon) V(ground)
    const engines = +cls[1] || 0;
    const power = cls[2] || '';           // J T P E
    const rotor = kind === 'H' || kind === 'G' || kind === 'R' || (kind === '' && cat === 'A7');

    if (cat === 'C1' || cat === 'C2' || type === 'GND' || kind === 'V') return 'ground';
    if (cat === 'C3' || cat === 'C4' || cat === 'C5' || type === 'TWR') return 'obstacle';

    if (x.mil) {
      if (rotor || cat === 'A7' || type === 'V22' || type === 'V22F') return 'mil_rotor';
      if (BOMBER.has(type)) return 'mil_bomber';
      if (TANKER.has(type) || TANKER_MIL_AIRFRAME.has(type) || /TANKER|STRATOTANKER|MRTT|PEGASUS|EXTENDER/.test(desc)) return 'mil_tanker';
      if (ISR.has(type) || cat === 'B6' || /SENTRY|HAWKEYE|POSEIDON|ORION|RIVET|AWACS|AEW|GLOBAL HAWK|REAPER|PREDATOR|TRITON|JSTARS|MERCURY|NIGHTWATCH/.test(desc)) return 'mil_isr';
      if (FIGHTER.has(type) || cat === 'A6') return 'mil_fighter';
      if (TRAINER.has(type) || /TRAINER|TEXAN|TALON|GOSHAWK|HAWK\b|TUCANO/.test(desc)) return 'mil_trainer';
      if (TRANSPORT.has(type) || ((power === 'J' || power === 'T') && (wtc === 'M' || wtc === 'H' || wtc === 'J')) || cat === 'A3' || cat === 'A4' || cat === 'A5') return 'mil_transport';
      if (kind === 'L' && power === 'P') return 'mil_trainer';
      return 'mil_other';
    }

    if (MED_OWN.test(own) || MED_CS.test(cs)) return 'medical';
    if (POLICE_OWN.test(own) || POLICE_CS.test(cs)) return 'police';
    if (GOV_OWN.test(own) || GOV_CS.test(cs)) return 'gov';

    if (rotor) return 'heli';
    if (kind === 'T') return 'heli'; // civil tiltrotor (AW609)
    if (cat === 'B1' || type === 'GLID' || /GLIDER|SAILPLANE/.test(desc)) return 'glider';
    if (cat === 'B2' || kind === 'B' || type === 'BALL' || /BALLOON|AIRSHIP|BLIMP/.test(desc)) return 'balloon';
    if (cat === 'B6') return 'uav';
    if (cat === 'B3' || cat === 'B7') return 'special';
    if (cat === 'B4' || type === 'ULAC') return 'light_sport';
    if (WARBIRD.has(type) || FIGHTER.has(type) || (cat === 'A6' && kind !== '')) return 'warbird';

    const airlineCs = /^[A-Z]{3}\d/.test(cs);
    const cargo = CARGO_CS.has(cs.slice(0, 3)) || CARGO_OWN.test(own);

    if (power === 'J') {
      if (cargo && (wtc === 'M' || wtc === 'H' || wtc === 'J')) return 'cargo';
      if (BIZ.has(type)) return 'bizjet';
      if (REGIONAL.has(type)) return 'regional';
      if (wtc === 'H' || wtc === 'J') return 'wide';
      if (wtc === 'L' || engines === 1) return 'bizjet';
      if (BIZ_DESC.test(desc) && !/AIRBUS|BOEING|737|A3\d\d/.test(desc)) return 'bizjet';
      return 'narrow';
    }
    if (power === 'T') {
      if (cargo && engines >= 2) return 'cargo';
      if (TURBOPROP_AIRLINER.has(type) || (engines >= 2 && (wtc === 'M' || wtc === 'H') && airlineCs)) return 'turboprop';
      if (engines <= 1) return 'ga_turbine';
      return 'ga_twin';
    }
    if (power === 'P' || power === 'E') return engines >= 2 ? 'ga_twin' : 'ga_single';
    if (kind === 'L' || kind === 'S' || kind === 'A') return engines >= 2 ? 'ga_twin' : 'ga_single';

    // No type in the database: the emitter category alone.
    switch (cat) {
      case 'A1': return 'ga_single';
      case 'A2': return airlineCs ? (cargo ? 'cargo' : 'regional') : 'bizjet';
      case 'A3': case 'A4': return cargo ? 'cargo' : airlineCs ? 'narrow' : 'unknown';
      case 'A5': return cargo ? 'cargo' : 'wide';
      case 'A6': return 'warbird';
      case 'A7': return 'heli';
    }
    if (cargo) return 'cargo';
    return 'unknown';
  }

  // ---------------------------------------------------------------- color math
  const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
  const hex2rgb = (h) => { h = h.replace('#', ''); return [0, 2, 4].map(i => parseInt(h.slice(i, i + 2), 16)); };
  const rgb2hex = (c) => '#' + c.map(v => clamp(Math.round(v), 0, 255).toString(16).padStart(2, '0')).join('');
  const lin = (v) => { v /= 255; return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; };
  const unlin = (v) => 255 * (v <= 0.0031308 ? 12.92 * v : 1.055 * v ** (1 / 2.4) - 0.055);
  function rgb2oklab(c) {
    const [r, g, b] = c.map(lin);
    const l = Math.cbrt(0.4122214708 * r + 0.5363325363 * g + 0.0514459929 * b);
    const m = Math.cbrt(0.2119034982 * r + 0.6806995451 * g + 0.1073969566 * b);
    const s = Math.cbrt(0.0883024619 * r + 0.2817188376 * g + 0.6299787005 * b);
    return [0.2104542553 * l + 0.7936177850 * m - 0.0040720468 * s, 1.9779984951 * l - 2.4285922050 * m + 0.4505937099 * s, 0.0259040371 * l + 0.7827717662 * m - 0.8086757660 * s];
  }
  function oklab2rgb([L, a, b]) {
    const l = (L + 0.3963377774 * a + 0.2158037573 * b) ** 3, m = (L - 0.1055613458 * a - 0.0638541728 * b) ** 3, s = (L - 0.0894841775 * a - 1.2914855480 * b) ** 3;
    return [4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s, -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s, -0.0041960863 * l - 0.7034186147 * m + 1.7076147010 * s].map(unlin);
  }
  function rgb2hsl([r, g, b]) {
    r /= 255; g /= 255; b /= 255;
    const mx = Math.max(r, g, b), mn = Math.min(r, g, b), l = (mx + mn) / 2;
    let h = 0, s = 0;
    if (mx !== mn) {
      const d = mx - mn;
      s = l > 0.5 ? d / (2 - mx - mn) : d / (mx + mn);
      h = mx === r ? (g - b) / d + (g < b ? 6 : 0) : mx === g ? (b - r) / d + 2 : (r - g) / d + 4;
      h *= 60;
    }
    return [h, s * 100, l * 100];
  }
  // Mix in OKLab (perceptually even, no muddy midpoints).
  function mix(h1, h2, t) {
    const a = rgb2oklab(hex2rgb(h1)), b = rgb2oklab(hex2rgb(h2));
    return rgb2hex(oklab2rgb(a.map((v, i) => v + (b[i] - v) * t)));
  }
  // Shift OKLab lightness (used for the light-map variant of a fill).
  function shade(hex, dL) {
    const c = rgb2oklab(hex2rgb(hex));
    c[0] = clamp(c[0] + dL, 0, 1);
    return rgb2hex(oklab2rgb(c));
  }

  // ---------------------------------------------------------------- palettes
  // Fills are the dark-map values; the light-map fill is the same hue a step
  // darker (OKLab L - 0.12) unless given. Outlines are per theme.
  // Families: airline blue (cargo is its slate step), GA green/teal, rotor
  // magenta, public service white/indigo/gold, sport violet, military warm
  // red/orange, surface stone, unknown gray. The family anchors were checked
  // pairwise under simulated protanopia and deuteranopia (Machado 2009,
  // OKLab): every pair is at least 5.2 apart, most above 8. Within a
  // family the steps differ in lightness, and the shape differs, so a
  // category never depends on hue alone.
  const STATION = {
    wide: '#3d7ff5', narrow: '#6eaaff', regional: '#a3cdff', turboprop: '#3fc2e6', cargo: '#5e6f9e',
    bizjet: '#1fae86', ga_turbine: '#3fd39b', ga_twin: '#86df73', ga_single: '#c2ea6a', light_sport: '#e2f5a8', warbird: '#a8a35b',
    heli: '#e866c8',
    medical: '#f7f7f7', police: '#6a3fd0', gov: '#f2d36b',
    glider: '#d2bfff', balloon: '#ecdcff', uav: '#b18cff', special: '#c777e6',
    mil_fighter: '#ff4d4d', mil_bomber: '#d94848', mil_tanker: '#ff8a3d', mil_isr: '#ff6f91', mil_transport: '#e0913a', mil_trainer: '#ffab9e', mil_rotor: '#f45b69', mil_other: '#d9714a',
    ground: '#77716a', obstacle: '#8f877c',
    unknown: '#bdbdc4',
  };
  // Okabe and Ito (2008): eight colors that stay apart for every common
  // color-vision deficiency. One per family; shapes tell the rest.
  const OKABE_FAM = { airline: '#0072b2', ga: '#009e73', rotor: '#cc79a7', public: '#f0e442', sport: '#56b4e9', mil: '#d55e00', surface: '#999999', unknown: '#bbbbbb' };
  const OUTLINE = {
    dark: { def: '#0b0e13', medical: '#d9233f', police: '#ffffff', gov: '#3a2a00', alert: '#1a0500', emerg: '#ffffff', reduced: '#ffffff' },
    light: { def: '#10141c', medical: '#c8102e', police: '#ffffff', gov: '#4a3500', alert: '#2a0700', emerg: '#1a0028', reduced: '#1a0500' },
  };
  const LIGHT_OVERRIDE = { medical: '#ffffff', unknown: '#8f8f97', gov: '#d1a91f', light_sport: '#a9c94c', ga_single: '#93bb33', balloon: '#b896ea', glider: '#9f86e6', regional: '#5f9bea', ground: '#5f5a54', obstacle: '#6f685f' };

  function palette(name, theme) {
    const out = {};
    for (const c of Object.values(CATS)) {
      let f;
      if (name === 'okabe') f = OKABE_FAM[c.group];
      else if (name === 'mono') f = c.group === 'mil' ? '#e05555' : theme === 'light' ? '#55595f' : '#d8dbe0';
      else f = STATION[c.id];
      if (theme === 'light' && name === 'station') f = LIGHT_OVERRIDE[c.id] || shade(f, -0.12);
      const o = OUTLINE[theme] || OUTLINE.dark;
      out[c.id] = { fill: f, line: o[c.id] || o.def };
    }
    return out;
  }

  // ---------------------------------------------------------------- alert sets
  // A loop of colors, eased between stops: smooth, never a blink.
  const ALERT_SETS = {
    military: { label: 'Military', colors: ['#ff2e2e', '#ff7417', '#ffb000', '#ff7417'], period: 3600, glow: '#ff5a1f', still: '#ff3b2e' },
    emergency: { label: 'Emergency squawk', colors: ['#ff1fd0', '#ffffff', '#21e6ff', '#ffffff'], period: 1800, glow: '#ff3ddc', still: '#ff1fd0' },
  };
  // `steps` colors around one loop, eased between the stops in OKLab; the
  // map turns these into CSS keyframes.
  function alertRing(setName, steps) {
    const s = ALERT_SETS[setName], n = s.colors.length, out = [];
    for (let i = 0; i < steps; i++) {
      const p = (i / steps) * n, k = Math.floor(p), t = p - k;
      out.push(mix(s.colors[k % n], s.colors[(k + 1) % n], 0.5 - 0.5 * Math.cos(Math.PI * t)));
    }
    return out;
  }

  // ---------------------------------------------------------------- adapters
  // From the console's /api/aircraft (aircraft.go enrichment).
  const fromApi = (a) => ({ cat: a.category, type: a.t, cls: a.type_class, wtc: a.wtc, desc: a.desc || a.type_desc, mil: !!a.mil, ownOp: a.ownOp, flight: a.flight, reg: a.r, alt: a.alt_baro });
  const EMERG = { 7500: 'Hijack', 7600: 'Radio failure', 7700: 'Emergency' };

  root.ACCLASS = { GROUPS, CATS, MIL_IDS, classify, fromApi, palette, ALERT_SETS, alertRing, EMERG, mix, shade, hex2rgb, rgb2hsl, STATION, OKABE_FAM };
})(typeof window !== 'undefined' ? window : globalThis);
