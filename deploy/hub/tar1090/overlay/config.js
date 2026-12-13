// tar1090 settings for SpectraNode's Aircraft tab (replaces the image's
// config.js at build, see deploy/hub/tar1090/build.sh). Viewers can still
// change most of these in tar1090's own settings; theirs are kept in the
// browser.
"use strict";

PageName = "SpectraNode ADS-B";
PlaneCountInTitle = true;

// The console's cached base maps (sn-early.js adds them). Esri dark gray
// with labels works offline around the station once the precache has run.
MapType_tar1090 = "sn_esri_dark";
MapDim = false;            // the dark base is dark already; dimming costs a redraw per frame

// Outlines come from the category palette (sn-early.js). This is the
// fallback for the Altitude palette.
OutlineADSBColor = "#0b0e13";
outlineWidth = 1;

// Station radio-first: nothing that needs the internet is on by default.
useRouteAPI = false;
showPictures = false;
planespottersAPI = false;
planespottingAPI = false;
flightawareLinks = false;
