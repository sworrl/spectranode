#!/bin/sh
# Builds SpectraNode's customized tar1090 (the Aircraft tab's map) from the
# upstream webroot shipped in the pinned ultrafeeder image. Run by the
# console image build (docker/Dockerfile, stage tar1090web):
#
#   build.sh <webroot> <this folder>
#
# Upstream: tar1090 by wiedehopf, GPL-2.0-or-later,
#   https://github.com/wiedehopf/tar1090  version 3.14.1824
#   (commit 958e60e583c4e435de1b46526bf5392fe05728ad), database 3.14.1722,
#   as installed in ghcr.io/sdr-enthusiasts/docker-adsb-ultrafeeder@sha256:2febecc7...
# The installed scripts are byte-identical to that commit's html/ (their
# names carry an md5 for cache busting), so the patches are made against
# the commit and applied to the hashed files.
#
# What changes, and nothing else:
#   patches/01-planeObject-outline-hook.patch  per-aircraft outline hook
#   overlay/config.js     replaces the image's config.js (tiles, labels, names)
#   overlay/sn-early.js   loaded before script.js: offline tile layers, category
#                         colors, alert animation colors, shapes, filters
#   overlay/sn-late.js    loaded after script.js: legend, settings, the alert
#                         ticker, click hook to the console's detail panel
#   overlay/sn.css        legend and settings panel, phone layout
#   overlay/sn-boot.js    in <head>: mirrors the console's look (data-skin,
#                         data-theme, data-fam, data-fx) onto this page
#   overlay/sn-theme.css  after upstream's sheets: every tar1090 element in
#                         the console's design language, on its tokens
#   spectranode/tokens.css, look.js  served by the console (tar1090_look.go):
#                         the theme tokens of every look, and the skin map
#   spectranode/sources.js  served by the console: its tile layer list
#   ../acclass.js, ../aircraftSvgs.js  the console's own classification and
#                         silhouette tables, loaded from the console's root
set -eu
W=$1
S=$2
WANT=3.14.1824

have=$(cat "$W/version")
if [ "$have" != "$WANT" ]; then
	echo "tar1090 is $have, the patch set is for $WANT: review deploy/hub/tar1090/patches" >&2
	exit 1
fi

for p in "$S"/patches/*.patch; do
	name=$(sed -n 's#^--- a/\(.*\)$#\1#p' "$p" | head -1)
	base=${name%.js}
	target=$(ls "$W/${base}"_*.js 2>/dev/null | head -1 || true)
	[ -n "$target" ] || target="$W/$name"
	echo "patch $(basename "$p") -> $(basename "$target")"
	patch --forward --batch --no-backup-if-mismatch "$target" "$p"
done

mkdir -p "$W/spectranode"
cp "$S"/overlay/sn-early.js "$S"/overlay/sn-late.js "$S"/overlay/sn.css "$S"/overlay/sn-boot.js "$S"/overlay/sn-theme.css "$W/spectranode/"
cp "$S/overlay/config.js" "$W/config.js"

idx="$W/index.html"
grep -q 'src="script_' "$idx"
sed -i \
	-e 's#</head>#<link rel="stylesheet" href="spectranode/tokens.css">\n<link rel="stylesheet" href="spectranode/sn.css">\n<link rel="stylesheet" href="spectranode/sn-theme.css">\n<script src="spectranode/look.js"></script>\n<script src="spectranode/sn-boot.js"></script>\n</head>#' \
	-e 's#^\(\s*\)<script src="\(script_[0-9a-f]*\.js\)"></script>#\1<script src="../acclass.js"></script>\n\1<script src="../aircraftSvgs.js"></script>\n\1<script src="spectranode/sources.js"></script>\n\1<script src="spectranode/sn-early.js"></script>\n\1<script src="\2"></script>\n\1<script src="spectranode/sn-late.js"></script>#' \
	"$idx"
for want in spectranode/tokens.css spectranode/sn-theme.css spectranode/look.js spectranode/sn-boot.js spectranode/sn.css spectranode/sources.js ../acclass.js ../aircraftSvgs.js spectranode/sn-early.js spectranode/sn-late.js; do
	grep -q "$want" "$idx" || { echo "index.html: $want not injected" >&2; exit 1; }
done
echo "tar1090 $have customized"
