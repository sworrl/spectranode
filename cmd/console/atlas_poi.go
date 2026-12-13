package main

// SpectraNode pushes its public map layers to atlas (POI API, project
// "spectranode", key scope poi:write:spectranode). Sources are the console's
// own JSON endpoints, called in-process. PRIVACY: only public facilities,
// aircraft, satellites and the station (private layer). Sensor IDs, TPMS,
// meters, voice and speaker data are never pushed. SN_ATLAS_PUSH=0 turns it off.

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type gjFeature struct {
	Type       string         `json:"type"`
	ID         string         `json:"id"`
	Geometry   gjGeom         `json:"geometry"`
	Properties map[string]any `json:"properties"`
}
type gjGeom struct {
	Type        string     `json:"type"`
	Coordinates [2]float64 `json:"coordinates"`
}

func gjPoint(id string, lat, lon float64, p map[string]any) gjFeature {
	return gjFeature{Type: "Feature", ID: id, Geometry: gjGeom{"Point", [2]float64{lon, lat}}, Properties: p}
}

type pushLayer struct {
	meta     map[string]any
	every    time.Duration
	delay    time.Duration
	build    func() ([]gjFeature, error)
	disables string // atlas pull adapter replaced by this push
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// local calls one of the console's own GET endpoints without the network.
func localJSON(h http.Handler, path string, v any) error {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		return fmt.Errorf("%s: HTTP %d", path, rec.Code)
	}
	return json.Unmarshal(rec.Body.Bytes(), v)
}

func atlasPushLayers(h http.Handler, stLat, stLon float64, repeaterCachePath string) []pushLayer {
	base := "https://spectranode.example.com"
	if d := os.Getenv("SN_DOMAIN"); d != "" {
		base = "https://spectranode." + strings.TrimPrefix(d, ".")
		if strings.HasPrefix(d, "spectranode.") {
			base = "https://" + d
		}
	}
	tx := func(cat string) func() ([]gjFeature, error) {
		return func() ([]gjFeature, error) {
			var body struct {
				Computed     string `json:"computed"`
				Transmitters []struct {
					ID, Category, Name, Callsign, City, State, Mode string
					FreqHz                                          float64 `json:"freq_hz"`
					Lat, Lon                                        float64
					ERPkW                                           float64 `json:"erp_kw"`
					Path                                            *struct {
						Status, Verdict, Model string
						DistKm                 float64 `json:"dist_km"`
						BearingDeg             float64 `json:"bearing_deg"`
						PathLossDB             float64 `json:"path_loss_db"`
						LOS                    bool    `json:"line_of_sight"`
						ITM                    *struct {
							LossDB float64 `json:"loss_db"`
						} `json:"itm"`
					} `json:"path"`
					PredDBm *float64 `json:"predicted_dbm"`
					Heard   *struct {
						Heard, Checks int
						BestSNR       float64 `json:"best_snr_db"`
					} `json:"heard"`
				} `json:"transmitters"`
			}
			if err := localJSON(h, "/api/link/transmitters", &body); err != nil {
				return nil, err
			}
			var out []gjFeature
			for _, t := range body.Transmitters {
				if t.Category != cat || t.ID == "" || (t.Lat == 0 && t.Lon == 0) {
					continue
				}
				mhz := round3(t.FreqHz / 1e6)
				p := map[string]any{"name": t.Name, "label": strings.TrimSpace(fmt.Sprintf("%s %g", t.Callsign, mhz)), "callsign": t.Callsign,
					"category": t.Category, "city": t.City, "state": t.State, "mode": t.Mode, "freq_mhz": mhz, "erp_kw": t.ERPkW, "computed": body.Computed}
				if t.Path != nil {
					p["verdict"], p["dist_km"], p["bearing_deg"], p["path_loss_db"], p["line_of_sight"], p["path_model"] =
						t.Path.Verdict, t.Path.DistKm, t.Path.BearingDeg, t.Path.PathLossDB, t.Path.LOS, t.Path.Model
					if t.Path.ITM != nil {
						p["itm_loss_db"] = t.Path.ITM.LossDB
					}
				}
				if t.PredDBm != nil {
					p["predicted_dbm"] = *t.PredDBm
				}
				if t.Heard != nil && t.Heard.Checks > 0 {
					p["heard_pct"] = math.Round(1000*float64(t.Heard.Heard)/float64(t.Heard.Checks)) / 10
					p["best_snr_db"] = t.Heard.BestSNR
				}
				out = append(out, gjPoint(t.ID, t.Lat, t.Lon, p))
			}
			return out, nil
		}
	}
	return []pushLayer{
		{every: 5 * time.Second, delay: 20 * time.Second, disables: "spectranode-aircraft",
			meta: map[string]any{"id": "spectranode.aircraft", "name": "Aircraft (SpectraNode ADS-B)", "kind": "live", "ttl_s": 90, "visibility": "lan",
				"style": map[string]any{"color": "#2b6cb0"}, "icon": "airplane", "link_template": base + "/#d/aircraft/{id}",
				"description": "Aircraft heard by the station's 1090/978 MHz receiver (pushed by SpectraNode).", "source": "SpectraNode push", "attribution": "SpectraNode (own receiver)"},
			build: func() ([]gjFeature, error) {
				var body struct {
					Now      float64 `json:"now"`
					Aircraft []map[string]any
				}
				if err := localJSON(h, "/api/aircraft", &body); err != nil {
					return nil, err
				}
				var out []gjFeature
				now := time.Now()
				for _, a := range body.Aircraft {
					hex, _ := a["hex"].(string)
					lat, ok1 := a["lat"].(float64)
					lon, ok2 := a["lon"].(float64)
					if hex == "" || !ok1 || !ok2 {
						continue
					}
					age, _ := a["seen_pos"].(float64)
					if age > 60 {
						continue
					}
					hex = strings.ToLower(strings.TrimPrefix(hex, "~"))
					flight, _ := a["flight"].(string)
					flight = strings.TrimSpace(flight)
					name := flight
					if name == "" {
						name, _ = a["r"].(string)
					}
					if name == "" {
						name = strings.ToUpper(hex)
					}
					seen := now.Add(-time.Duration(age * float64(time.Second)))
					p := map[string]any{"name": name, "label": name, "hex": hex, "seen": seen.UTC().Format(time.RFC3339),
						"valid_until": seen.Add(90 * time.Second).UTC().Format(time.RFC3339)}
					// public flight data only; ownOp (owner name) and signal counters are dropped
					for src, dst := range map[string]string{"flight": "flight", "r": "registration", "t": "type", "desc": "aircraft", "alt_baro": "alt_baro_ft",
						"alt_geom": "alt_geom_ft", "gs": "gs_kt", "track": "track_deg", "baro_rate": "baro_rate_fpm", "squawk": "squawk", "category": "category", "country": "country"} {
						if v, ok := a[src]; ok && v != nil && v != "" {
							p[dst] = v
						}
					}
					out = append(out, gjPoint(hex, lat, lon, p))
				}
				return out, nil
			}},
		{every: 30 * time.Minute, delay: 2 * time.Minute, disables: "spectranode-nwr",
			meta: map[string]any{"id": "spectranode.nwr", "name": "NOAA Weather Radio (reach)", "kind": "static", "visibility": "lan", "style": map[string]any{"color": "#c05621"},
				"link_template": base + "/#map", "description": "NWR transmitters: path verdict, predicted level, how often the station hears them.", "source": "SpectraNode push", "attribution": "NOAA NWS; SpectraNode link math"},
			build: tx("nwr")},
		{every: 30 * time.Minute, delay: 3 * time.Minute, disables: "spectranode-fm",
			meta: map[string]any{"id": "spectranode.fm", "name": "FM stations (reach)", "kind": "static", "visibility": "lan", "style": map[string]any{"color": "#6b46c1"},
				"link_template": base + "/#map", "description": "FCC FM facilities with SpectraNode's terrain path verdict and heard stats.", "source": "SpectraNode push", "attribution": "FCC LMS; SpectraNode link math"},
			build: tx("broadcast_fm")},
		{every: 30 * time.Second, delay: 40 * time.Second, disables: "spectranode-sats",
			meta: map[string]any{"id": "spectranode.sats", "name": "Satellites (sub-points)", "kind": "live", "ttl_s": 180, "visibility": "lan", "style": map[string]any{"color": "#975a16"},
				"link_template": base + "/#d/sat/{norad}", "source": "SpectraNode push", "attribution": "CelesTrak TLEs; SpectraNode SGP4"},
			build: func() ([]gjFeature, error) {
				var sats []struct {
					Norad    int    `json:"norad"`
					Name     string `json:"name"`
					Category string `json:"category"`
					Now      *struct {
						SubLat  float64 `json:"sub_lat"`
						SubLon  float64 `json:"sub_lon"`
						AltKm   float64 `json:"alt_km"`
						ElDeg   float64 `json:"el_deg"`
						AzDeg   float64 `json:"az_deg"`
						Visible bool    `json:"visible"`
					} `json:"now"`
					NextPass map[string]any `json:"next_pass"`
				}
				if err := localJSON(h, "/api/sats", &sats); err != nil {
					return nil, err
				}
				var out []gjFeature
				for _, s := range sats {
					if s.Now == nil {
						continue
					}
					p := map[string]any{"name": s.Name, "label": s.Name, "norad": s.Norad, "category": s.Category, "alt_km": s.Now.AltKm,
						"el_deg": s.Now.ElDeg, "az_deg": s.Now.AzDeg, "visible": s.Now.Visible,
						"valid_until": time.Now().Add(120 * time.Second).UTC().Format(time.RFC3339)}
					if s.NextPass != nil {
						p["next_aos"] = s.NextPass["aos"]
						p["next_max_el_deg"] = s.NextPass["max_el_deg"]
					}
					out = append(out, gjPoint(fmt.Sprint(s.Norad), s.Now.SubLat, s.Now.SubLon, p))
				}
				return out, nil
			}},
		{every: 6 * time.Hour, delay: 4 * time.Minute, disables: "spectranode-station",
			meta: map[string]any{"id": "spectranode.station", "name": "SpectraNode station", "kind": "static", "visibility": "private", "style": map[string]any{"color": "#c53030"},
				"link_template": base + "/", "source": "SpectraNode push", "description": "Exact station position: private to keys with the spectranode project scope."},
			build: func() ([]gjFeature, error) {
				var body struct {
					Station struct {
						Lat     float64 `json:"lat"`
						Lon     float64 `json:"lon"`
						AntAGL  float64 `json:"antenna_agl_m"`
						AntAMSL float64 `json:"antenna_amsl_m"`
					} `json:"station"`
				}
				if err := localJSON(h, "/api/link/station", &body); err != nil {
					return nil, err
				}
				s := body.Station
				if s.Lat == 0 && s.Lon == 0 {
					s.Lat, s.Lon = stLat, stLon
				}
				if s.Lat == 0 && s.Lon == 0 {
					return nil, nil
				}
				return []gjFeature{gjPoint("station", s.Lat, s.Lon, map[string]any{"name": "SpectraNode station", "antenna_agl_m": s.AntAGL, "antenna_amsl_m": s.AntAMSL})}, nil
			}},
		// Repeaters with the reach verdict. One terrain path per repeater, so it is
		// computed incrementally (a few per minute, low-priority thread) and cached
		// on disk per repeater + station position; only changes are pushed.
		{every: time.Minute, delay: 15 * time.Minute,
			meta: map[string]any{"id": "spectranode.repeaters", "name": "Repeaters (reach from station)", "kind": "static", "visibility": "lan", "style": map[string]any{"color": "#2f855a"},
				"link_template": base + "/#hammap", "description": "Amateur repeaters within 80 km with SpectraNode's hear/talk verdict for a handheld at the station.",
				"source": "SpectraNode push (RepeaterBook/HearHam + link math)", "attribution": "RepeaterBook, HearHam; SpectraNode link math"},
			build: newRepeaterReach(h, stLat, stLon, repeaterCachePath).build},
	}
}

// pushLoop keeps each layer's definition and contents current on atlas.
//
// Safety (VM 150 froze once when a heavy layer was rebuilt on every failed
// push): each layer is BUILT only on its own interval; a failed push retries
// the same pending diff without rebuilding; only changed/removed features are
// sent (live layers are re-sent before their TTL); builds are skipped while the
// Go heap is over SN_ATLAS_PUSH_MEM_MB (default 256); each layer is capped.
func (a *atlasClient) pushLoop(ctx context.Context, h http.Handler, stLat, stLon float64, log *slog.Logger) {
	if !a.enabled() || os.Getenv("SN_ATLAS_PUSH") == "0" {
		return
	}
	memBudget := uint64(256) << 20
	if v, err := strconv.Atoi(os.Getenv("SN_ATLAS_PUSH_MEM_MB")); err == nil && v > 0 {
		memBudget = uint64(v) << 20
	}
	cachePath := filepath.Join(filepath.Dir(a.cacheDir), "atlas-repeater-reach.json")
	for _, l := range atlasPushLayers(h, stLat, stLon, cachePath) {
		go a.pushLayerLoop(ctx, l, memBudget, log)
	}
}

const pushMaxFeatures = 5000

func (a *atlasClient) pushLayerLoop(ctx context.Context, l pushLayer, memBudget uint64, log *slog.Logger) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(l.delay):
	}
	id := l.meta["id"].(string)
	live := l.meta["kind"] == "live"
	ttl := 120 * time.Second
	if v, ok := l.meta["ttl_s"].(int); ok && v > 0 {
		ttl = time.Duration(v) * time.Second
	}
	defined, disabled := false, l.disables == ""
	sent := map[string]string{}       // feature id -> hash last accepted by atlas
	sentAt := map[string]time.Time{}  // live layers: when last sent
	var feats []gjFeature
	var lastBuild time.Time
	var lastErr string
	tick := l.every
	if tick > time.Minute {
		tick = time.Minute
	}
	for {
		err := func() error {
			if a.current() < 0 {
				return fmt.Errorf("atlas unreachable")
			}
			if !defined {
				b, _ := json.Marshal(l.meta)
				if _, _, code, err := a.do(ctx, http.MethodPut, "api/poi/layers/"+id, "", b, http.Header{"Content-Type": {"application/json"}}); err != nil || code != 200 {
					return fmt.Errorf("define layer: %v %d", err, code)
				}
				defined = true
			}
			if lastBuild.IsZero() || time.Since(lastBuild) >= l.every {
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				if ms.HeapAlloc > memBudget {
					return fmt.Errorf("heap %d MB over push budget, build deferred", ms.HeapAlloc>>20)
				}
				f, err := l.build()
				if err != nil {
					lastBuild = time.Now() // never rebuild in a tight loop
					return err
				}
				if len(f) > pushMaxFeatures {
					f = f[:pushMaxFeatures]
				}
				feats, lastBuild = f, time.Now()
			}
			// diff against what atlas already has
			now := time.Now()
			cur := map[string]bool{}
			var changed []gjFeature
			hashes := map[string]string{}
			for _, f := range feats {
				cur[f.ID] = true
				b, _ := json.Marshal(f)
				hs := fmt.Sprintf("%x", sha1.Sum(b))
				hashes[f.ID] = hs
				if sent[f.ID] != hs || (live && now.Sub(sentAt[f.ID]) > ttl/3) {
					changed = append(changed, f)
				}
			}
			var removed []string
			for fid := range sent {
				if !cur[fid] {
					removed = append(removed, fid)
				}
			}
			if len(removed) > 50 || (len(sent) == 0 && len(feats) > 0) {
				// first push or a big change: one snapshot replace
				b, _ := json.Marshal(map[string]any{"type": "FeatureCollection", "features": nonNil(feats)})
				if _, _, code, err := a.do(ctx, http.MethodPut, "api/poi/layers/"+id+"/features?replace=1", "", b, http.Header{"Content-Type": {"application/geo+json"}}); err != nil || code != 200 {
					return fmt.Errorf("replace: %v %d", err, code)
				}
				sent, sentAt = hashes, map[string]time.Time{}
				for fid := range hashes {
					sentAt[fid] = now
				}
				return nil
			}
			if len(changed) > 0 {
				b, _ := json.Marshal(map[string]any{"type": "FeatureCollection", "features": changed})
				if _, _, code, err := a.do(ctx, http.MethodPost, "api/poi/layers/"+id+"/features", "", b, http.Header{"Content-Type": {"application/geo+json"}}); err != nil || code != 200 {
					return fmt.Errorf("upsert: %v %d", err, code)
				}
				for _, f := range changed {
					sent[f.ID], sentAt[f.ID] = hashes[f.ID], now
				}
			}
			for _, fid := range removed {
				if _, _, code, err := a.do(ctx, http.MethodDelete, "api/poi/layers/"+id+"/features/"+url.PathEscape(fid), "", nil, nil); err != nil || code != 200 {
					return fmt.Errorf("delete: %v %d", err, code)
				}
				delete(sent, fid)
				delete(sentAt, fid)
			}
			if !disabled {
				a.disablePull(ctx, l.disables, log)
				disabled = true
			}
			return nil
		}()
		if err != nil {
			if err.Error() != lastErr {
				log.Warn("atlas push", "layer", id, "err", err)
			}
			lastErr = err.Error()
		} else {
			lastErr = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(tick):
		}
	}
}

// disablePull turns off atlas's pull adapter that this push replaces.
func (a *atlasClient) disablePull(ctx context.Context, adapter string, log *slog.Logger) {
	ab, _, code, err := a.do(ctx, http.MethodGet, "api/poi/adapters", "", nil, nil)
	if err != nil || code != 200 {
		return
	}
	var ads []map[string]any
	json.Unmarshal(ab, &ads)
	for _, ad := range ads {
		if ad["id"] == adapter && ad["enabled"] == true {
			ad["enabled"] = false
			delete(ad, "headers") // unchanged secrets are kept server-side
			for _, k := range []string{"last_run", "last_status", "last_count"} {
				delete(ad, k)
			}
			b, _ := json.Marshal(ad)
			a.do(ctx, http.MethodPut, "api/poi/adapters/"+adapter, "", b, http.Header{"Content-Type": {"application/json"}})
			log.Info("atlas: pull adapter replaced by push", "adapter", adapter)
		}
	}
}

func nonNil(f []gjFeature) []gjFeature {
	if f == nil {
		return []gjFeature{}
	}
	return f
}
