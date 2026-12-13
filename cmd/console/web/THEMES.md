# Console themes

A theme ("skin") is a set of CSS custom properties plus chrome rules that
tokens can't express (title bars, bevels, backdrops), and its own type.
All of them are in the picker under the banner's theme button and in
Settings → Look, grouped by look (`GROUPS` in theme.js), each with a
swatch and a type sample.

| picker group | id | name | scheme | family | file | type | ported from |
|---|---|---|---|---|---|---|---|
| Broadcast | `ot8` | On the 8's (default) | dark | | `theme-ot8.css` | Star4000, Atkinson Hyperlegible | On the 8's |
| Classic computing | `w95` | Windows 95 | light | `win9x` | `theme-win.css` | W95FA | falcontechnix.com win95 mode |
| | `w98` | Windows 98 | light | `win9x` | `theme-win.css` | W95FA | KVN AUST wrapper Win98 set |
| | `wme` | Windows Me | light | `win9x` | `theme-win.css` | Tahoma / Verdana stack | new, from the 95 base |
| | `wxp` | Windows XP | light | `xp` | `theme-win.css` | Tahoma, Trebuchet MS stack | falcontechnix.com winxp mode |
| Terminal & CRT | `phosphor` | Phosphor (amber) | dark | `mod crt` | `theme-crt.css` | IBM Plex Mono, VT323 | KVN AUST mirror |
| | `matrix` | Matrix (green) | dark | `mod crt` | `theme-crt.css` | Share Tech Mono, VT323 | KVN AUST mirror |
| | `vhs` | VHS Red | dark | `mod crt` | `theme-crt.css` | VT323 OSD, IBM Plex Mono, Atkinson | KVN AUST mirror |
| | `retro` | Retro | dark | `mod crt` | `theme-ft.css` | VT323 | falcontechnix.com retro mode |
| Neon & synth | `midnight` | Midnight | dark | `mod glass` | `theme-kvn.css` | Orbitron, Space Grotesk | KVN AUST mirror |
| | `rave` | Rave | dark | `mod glass` | `theme-ft.css` | Orbitron, Inter | falcontechnix.com rave mode |
| | `unleashed` | Unleashed | dark | `mod glass` | `theme-ft.css` | Space Grotesk, Inter, JetBrains Mono | falcontechnix.com unleashed mode |
| | `prism` | Prism | dark | `mod glass` | `theme-kvn.css` | Space Grotesk | KVN AUST mirror |
| Dark | `classic` | Classic, Classic dark (auto/dark) | auto/dark/light | | `app.css` | Big Shoulders, JetBrains Mono, system | SpectraNode |
| | `nbvs-dark` | Graphite | dark | `mod flat` | `theme-kvn.css` | Inter | KVN AUST mirror "Classic Dark" (original NBVS) |
| | `ghost` | Ghost | dark | `mod crt` | `theme-crt.css` | Courier Prime, VT323 numbers | KVN AUST mirror |
| | `deep` | Deep Dive | dark | `mod flat` | `theme-kvn.css` | Chakra Petch, Atkinson | KVN AUST mirror |
| | `ember` | Ember | dark | `mod flat` | `theme-kvn.css` | Big Shoulders, Atkinson, JetBrains Mono | KVN AUST mirror |
| | `aurora` | Aurora | dark | `mod glass` | `theme-kvn.css` | Quicksand | KVN AUST mirror |
| | `wm` | Night Trail | dark | `mod flat` | `theme-wm.css` | Inter | WanderMage "Midnight" |
| Light | `classic` (light) | Classic light | light | | `app.css` | as Classic | SpectraNode |
| | `nbvs-light` | Paper | light | `mod flat` | `theme-kvn.css` | Inter | KVN AUST mirror "Classic Light" (original NBVS) |
| Accent sets | `sat-cyan` `sat-crimson` `sat-emerald` `sat-rainbow` | Cyan, Crimson, Emerald, Rainbow | dark | `mod flat` | `theme-sat.css` | Inter, JetBrains Mono | sat.falcontechnix |

Picker groups are by look; provenance lives here and in the credits only.
The ids are the stored values (`localStorage` `sn_skin`) and never change
when a theme is renamed, so saved choices keep working; the old ids
(`nbvs-*`, `sat-*`, `wm`) are kept on purpose.

`ot8` is the default.

### Where each one comes from

- **Windows 95 / XP**: falcontechnix.com's `win95-mode` and `winxp-mode`
  (`frontend/index.css`, `app.html`, the Win95/WinXP preloaders), which were
  1-in-100 easter eggs there (`context/ModeContext.tsx`).
- **Windows 98**: the KVN AUST wrapper's `body.win98` set
  (`sonder-wrapper/wrapper/index.php`) on the 95 chrome, with the navy to
  blue title gradient. **Windows Me** didn't exist on the sites; it is the
  95 base with Me's #d4d0c8 face, #0a246a to #a6caf0 titles, #3a6ea5
  desktop and Tahoma-style type.
- **Rave / Retro / Unleashed**: falcontechnix.com's modes and the scenes in
  `components/webgl/ModeFX.tsx` (neon tunnel, synthwave sun and grid,
  plasma), drawn in CSS. Glass buttons and debossed inputs come from
  reviews.falcontechnix.com `src/index.css`.
- **KVN AUST set**: the eleven themes in `webdev/nbvs/nbvs-community.js`
  (`THEMES`), the mirror's `--fta/--ftbg/--ftcard` colours.
- **Sat tracker**: `sat.falcontechnix/frontend/index.html` (`:root`,
  `body.theme-*`) and `components/Map.tsx` (`themeConfig` ground-track
  gradients, used here as waterfall palettes and chart series).
- **WanderMage**: `web-client/src/themes/pack.ts` "midnight" (topo pattern,
  accent glows) and `styles/theme-upgrade.css` (radii, elevation, ring).

## How it's wired

- `<html data-skin="…">` picks the theme. `<html data-theme="dark|light">`
  is the light/dark scheme (absent means follow the system). Maps, the
  renderer badge, the spectrum overlay and `themeIsDark()` already read
  `data-theme`, so a skin with a fixed scheme sets it and everything
  downstream follows. `<html data-fam="…">` names the family whose shared
  chrome the skin uses: `win9x`, `xp`, or `mod` plus `crt`, `glass` or
  `flat`. `data-fx="off"` turns the CRT scanlines and glow off.
- The inline script in `index.html` applies the saved choice before first
  paint. Its map `K` lists each skin as `'scheme family'` (an empty scheme
  follows the user's Auto/Dark/Light).
- `theme.js` has the registry (`SKINS`: name, group, scheme, family, swatch
  colours, blurb, source, optional boot screen), the banner menu, the
  Settings → Look card, the boot screens and the scanline switch. Choices
  are saved per browser (`localStorage` `sn_skin`, `sn_theme`, `sn_fx`,
  `sn_boot_<id>`; every access is try/catch).
- Canvas code reads tokens at draw time (`css('--accent')`, `--mono`,
  `--line`, …), so charts, the spectrum and the globe re-colour with the
  skin. `setLook()` calls `wfRetint()` (gfx.js), which rebuilds the shared
  waterfall palette from `--wf-stops`, then fires a `sn-look` event: GL
  waterfalls re-upload the palette on it, and anything else that caches
  colours can listen. specov.js re-reads its overlay colours when
  `data-skin` changes.
- Base map tiles get `filter: var(--map-filter)` (theme-pack.css), so the
  map is amber under Phosphor, green under Matrix, and so on.

## Adding a theme

1. Create `theme-<id>.css` (or add to a family file). Put the tokens on
   `html:root[data-skin="<id>"]`: the `html` keeps it ahead of the dark and
   light scheme blocks in `app.css`. Per-skin chrome rules use
   `html:root[data-skin="<id>"] …` so they beat the family rules
   (`:root[data-fam~="mod"] …`).
2. Set the tokens below, then add chrome rules for what tokens can't do.
   Make `--accent` a 6-digit hex: the spectrum appends alpha to it.
3. Add `<id>` to `SKINS` in `theme.js` with a `group` from `GROUPS`, and to `SKINS` in the patch script
   (it writes `K` in `index.html`). Link the stylesheet in `<head>`.
4. Add the file and any fonts to `SHELL` in `sw.js` so it works offline.
   Fonts go in `vendor/fonts` with their licence and a line in
   `vendor/fonts/CREDITS-themes.txt`; `@font-face` goes in `theme-fonts.css`.
5. Check contrast (4.5:1 for text on every panel), `prefers-contrast:
   more`, `prefers-reduced-motion`, `forced-colors`, and 320–430 px widths
   with no sideways scroll (`overflowprobe.js` reports real phones).

## Tokens

Defaults are in `app.css` (`:root`, and the "theme tokens" block) and
`theme-pack.css`. Classic values equal the original literals.

Surfaces and text: `--bg --panel --panel-2 --raised --fg --muted --dim
--line --line-2 --hairline --grid`

Accents and states: `--accent --accent-fg --accent-2 --ok --warn --bad
--info --globe-glow --ring --ring-c` (outline colour for focus in the mod
family) `--glass-glow`

Type: `--font` (body), `--mono` (labels, readouts, canvas text),
`--display` (big numbers, titles), `--font-body --font-ui --font-num
--font-title --font-head`, `--fs-body --lh-body`, `--h2-size --h2-weight
--h2-case --h2-track --h2-color`, `--text-shadow --title-shadow`.
The mod family adds `--lbl-font --lbl-case --lbl-track` (labels, buttons,
table heads), `--ttl-font --ttl-case --ttl-track --ttl-weight` (banner,
dialog and big titles), `--num-weight --num-track --num-glow` (readout
numbers, always tabular with slashed zero), `--font-read` (transcripts,
notes, prose) and `--glow` (CRT glow).

Shape and depth: `--radius-sm --radius --radius-lg --radius-pill
--elev-2 --elev-3`

Chrome: `--top-bg` (a colour: app.js reads it for the browser bar)
`--top-line --rail-bg --card-bg --card-line --card-glow --head-bg` (card
header strip; a gradient is fine), `--input-bg --scrim --scrim-2
--popup-bg --popup-fg`

Screens (canvases, waterfall): `--screen-bg --screen-bg-2 --screen-bg-3
--screen-bg-4 --screen-fg --screen-fg-2 --screen-line`, the spectrum
overlay set `--sov-floor --sov-thr --sov-peak --sov-chan --sov-cross
--sov-bg` (light-screen skins set them on `.wf` too)

Charts: `--chart-1` … `--chart-6`, `--wf-stops` (waterfall palette,
`pos #rrggbb, …` from 0 to 1), `--map-filter`

Meaning colours: `--c-red --c-amber --c-sun --c-sky --c-green --c-blue
--c-gold --c-yellow --c-orange --c-orange-2 --c-pink --c-azure --c-indigo
--c-pale --c-black --c-ink-2 --on-color --ink`, satellite categories
`--cat-station --cat-amateur --cat-weather --cat-visual --cat-other`

Weather bar and weather page (`ot8.css`, every skin): `--ot8-band
--ot8-purple --ot8-blue --ot8-blue-2 --ot8-edge --ot8-col --ot8-col-night
--ot8-yellow --ot8-hi --ot8-lo --ot8-shadow --ot8-font --ot8-small
--ot8-large`. The bar's text is white, so `--ot8-blue` stays dark in
every skin, light ones included.

## tar1090 (the Aircraft tab's map)

The map is upstream tar1090 in a same-origin frame, themed by an overlay
(`deploy/hub/tar1090`, applied by `build.sh` at image build):

- `overlay/sn-boot.js` (in `<head>`) copies `data-skin`, `data-theme`,
  `data-fam` and `data-fx` from the console's `<html>` and follows them with
  a MutationObserver; on its own it takes them from the query string
  (the Aircraft tab's "Open in new tab" link adds them) or the saved choice.
- `spectranode/tokens.css` is generated by the console
  (`cmd/console/tar1090_look.go`): the root-level token blocks and
  `@font-face` rules of `app.css` and every `theme-*.css`, urls pointed
  back at the console root. A new theme needs nothing extra here.
- `overlay/sn-theme.css` restyles every tar1090 element on the tokens:
  sidebar, table, tabs, forms, the selected-aircraft panel, settings,
  sliders, checkboxes, map buttons, zoom, layer switcher, attribution, date
  picker, replay bar, errors; then family chrome (8's bands, Windows bevels
  and title bars, XP Luna, CRT glow, glass) and contrast / motion / forced
  colours.
- `sn-late.js` reads the tokens when the look or the base map changes:
  labels in `--mono`, rings and the station dot in `--accent` (lifted or
  darkened to read on the map), trails in the accent for CRT looks, the
  heatmap from `--wf-stops`, table source tints from `--chart-1..6`. Our
  cached tiles take `--map-filter`. Aircraft fills stay the category
  palette, which follows the base map so alerts read everywhere. The
  default base map is Topographic for light looks and dark gray for dark
  ones until the viewer picks a layer.

## Windows chrome

The banner is the taskbar, docked at the top (Windows allowed that): the
SpectraNode mark is the Start button, the page name the pressed task
button, the status buttons and clock the tray. The rail is the Start menu
with its side band. Cards are windows with title bars; their minimise,
maximise and close glyphs are decoration (drawn SVG in `--w-btns`). In a
dialog the close glyph is the dialog's real close button. The work area is
one window on the desktop, so no text sits on the desktop colour. On a
phone the banner becomes the window's title bar and the tab bar the
taskbar, with More (which opens the Start menu) in bold like a Start
button. 3D edges come from `--w-raise --w-press --w-sunk --w-win`, so a
new variant only sets `--w-face --w-hi --w-lt --w-sh --w-dk --w-title
--w-desk`.

## Effects and motion

- CRT skins (`crt` family) draw static scanlines and a vignette over the
  page, a slow rolling band, and glow on titles and numbers. Settings →
  Look has a switch for them. The band stops for reduced motion; with
  `prefers-contrast: more` all of it goes.
- Backdrops that move (Rave's tunnel, Unleashed's plasma, Aurora's
  curtains, Ember's glow) are transform or opacity animations of tens of
  seconds on one fixed layer, never a flash, and stop for reduced motion.
  The site versions' 1 s hue spin and 0.5 s pulse were left out.
- Boot screens (Windows BIOS text, XP progress bar, CRT power-on, Retro and
  Rave title cards) are off unless turned on per theme in Settings → Look.
  Any key or tap skips one; it ends on its own within three seconds; with
  reduced motion it is a still card for a moment.

## Fonts

All new faces are Latin subsets from Fontsource under the SIL OFL 1.1, in
`vendor/fonts` with their licence texts and `CREDITS-themes.txt`. A face
only downloads when a theme that uses it is on (or the picker's type
samples are shown); `sw.js` caches them all for offline use. Windows Me
and XP name Tahoma, Verdana and Trebuchet MS and fall back to DejaVu Sans
or the system face where those aren't installed; no Microsoft fonts are
bundled.

### Fonts in ot8

Star4000 (`ot8/fonts`, credits in `ot8/CREDITS.txt`) for headings, nav,
labels, tables and numbers. `Star4000 UI` is the same font with
`size-adjust: 116%`, because the console's small mono labels (9.5–12 px)
smear below about 12 px. Long text (transcripts, notes, forecast prose)
uses Atkinson Hyperlegible (`vendor/fonts`, SIL OFL 1.1). Star4000 digits
are fixed width, so live numbers don't jitter. `VT323 UI` does the same
for VT323 at 128%.

## Checking

The theme pack was checked with a throwaway headless Chromium
(`node:22-alpine` plus `chromium`, a fresh profile per theme, run on the
station VM against the LAN http port so no service worker caches get in
the way): every theme on Home, Spectrum, Weather, Radios and a dialog at
1440, 390 and 320 px, reading `scrollWidth`, any element past the right
edge, `data-err` and console errors.
