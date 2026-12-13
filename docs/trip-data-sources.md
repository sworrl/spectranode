# Trip planner: data sources and their terms

The trip planner (`internal/trip`, served by the console at `/api/trip/*`,
`/api/hamdb/*`, `/api/repeaters/*`) is built only from the datasets below.
Every repeater row says which of them it came from; every licence position
says it is a ZIP-code point. Data lives in `DATA_DIR/trip` on the hub.

| Source | What we take | Licence / terms | May leave the station in bulk? |
|---|---|---|---|
| FCC ULS amateur dump `l_amat.zip` (weekly) and `l_am_{sun..sat}.zip` (daily), data.fcc.gov/download/pub/uls/ | HD (status, grant, expiry), EN (name, city, state, ZIP, FRN), AM (class, previous call, trustee). Active licences only. Street addresses are **not** kept. | US federal work, public domain. Field layout: FCC *Public Access Database Definitions*, SQL table definitions 2026-07-07 (`PUBACC_HD/EN/AM`). | Yes |
| US Census Gazetteer ZCTA file (2025) | Internal point of each ZIP Code Tabulation Area, used as the licence position (`loc_precision: "zip"`). | US federal work, public domain. | Yes |
| HearHam, hearham.com/api/repeaters/v1 | Output, offset, encode/decode tone, mode, call, city, operational flag, restriction, linked node. | No formal licence. hearham.com/repeaters: "Free to use and free to use in your application. (JSON API is available to download or use in your offline/online application!)". Positions are stated to be approximate. Site terms only forbid reverse engineering closed components. | **No**: use in-app with credit, do not republish the list. |
| OpenStreetMap through Overpass (`communication:amateur_radio:repeater*` tags) | Surveyed site position, structure height, frequencies, CTCSS, call. 29 US rows with usable frequencies (2026-10-24). | ODbL 1.0, "© OpenStreetMap contributors". Attribution required; a database derived from it that is shared publicly must also be ODbL. | Yes, under ODbL (share-alike). |
| Utah VHF Society raw coordinator file, utahvhfs.org/rptrraw.txt | Coordinated Utah repeaters: tones in and out, site AMSL, ERP, active state, update date. | No licence stated. The file "contains all information that is considered to be public"; UVHFS asks that only `Active = Y` rows be shown as on the air (we mark P/T/N off-air). | **No** (no grant); use with credit. |
| RepeaterBook export API (only with the user's own token) | All fields of the export, for the states a trip needs. | Proprietary. An approved app token (`X-RB-App-Token`) and a registered User-Agent with a contact email are required. Personal or approved use only. Programming clients may cache only what the approved workflow needs. **No redistribution, mirroring, bulk extraction or offline bundling without written permission.** Credit "Data courtesy of RepeaterBook.com". | **No** |
| NOAA Weather Radio station list (NWS `ccl-data.js`, via `internal/freqdb`) | Transmitter call, frequency, site, power, status. | US federal work, public domain. | Yes |
| AWS Terrain Tiles (terrarium PNG, zoom 11, ~58 m pixels at 40° N), s3.amazonaws.com/elevation-tiles-prod | Ground elevation for path profiles; cached on disk, prefetched per trip area. | Free to use with attribution to the underlying sources (github.com/tilezen/joerd/blob/master/docs/attribution.md): in the US, USGS 3DEP/NED (public domain); elsewhere NASA SRTM, USGS GMTED2010, NOAA ETOPO1. Copernicus GLO-30 was considered but needs a GeoTIFF decoder; the terrarium tiles were already in use here (`cmd/rfpath`). | Yes, with attribution |

## Looked at, not imported

- **Open Repeater** (openrepeater.org): the site says CC0, but its terms
  forbid commercial redistribution. It also lists only one US repeater, so
  there was nothing to gain.
- **SERA**, the coordinator for WV, VA, KY, TN, the Carolinas and Georgia:
  the database sits behind the UCS coordinator login, with no open export.
  **TMARC**: no published list.
- **ARRL Repeater Directory**, **RFinder**, **RadioReference**: commercial.

## What a token changes

HearHam covers northern WV thinly. It has 26 WV repeaters, 13 of them
analog, against 6,429 active WV licences. Only 3 listings fall within
60 km of the station. RepeaterBook is far more complete. Set
`REPEATERBOOK_TOKEN`, `REPEATERBOOK_USER_AGENT` (the exact string
registered with the token, including an email) and optionally
`REPEATERBOOK_STATES`. A trip prefetch then fetches the states its area
touches. Their 3,500-row reply cap and unpublished rate limits apply: the
client stops on HTTP 429.
