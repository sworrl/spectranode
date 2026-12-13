package stations

import (
	"context"
	"fmt"
	"math"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/reach"
	"github.com/sworrl/spectranode/internal/terrain"
)

// Should this station come in here? A port of HioneOS's FmReach and
// FmFresnel onto SpectraNode's terrain tiles and internal/reach path code.
//
// THE PATH MODEL, as FmReach: without terrain, Egli's empirical VHF
// formula (a plain-terrain fit that already carries more loss than free
// space) plus ~0.35 dB/km past the radio horizon. With a real terrain
// profile, the lower of Egli and free space less the terrain's
// diffraction loss (one Bullington equivalent knife edge, ITU-R P.526);
// diffraction is measured against free space, so adding it to Egli would
// count the same hill twice. It is meant to be right about "next town
// over" versus "two counties and a ridge away", not to the decibel.
//
// THE OFFSET. FmReach fitted -25 dB for a headphone-cable antenna indoors.
// SpectraNode listens on an outdoor antenna, so DefaultOffsetDB is smaller.
// It has not been measured on this receiver: it is a stated guess, to be
// replaced by a fit against stations the scanner has heard (Heard), and
// a measurement always outranks the prediction.
//
// NOTHING HERE IS SYNTHESISED. No elevation data for a path means the
// plain-ground verdict, labelled as such, never a straight-line profile.

// FmReach's thresholds, in dBuV at the receiver input.
const (
	ThresholdDBuV  = 12.0 // below this, nothing useful
	ListenableDBuV = 20.0 // listenable mono; roughly where RDS starts
	StrongDBuV     = ListenableDBuV + 6
)

// Verdict words.
const (
	VerdictStrong     = "strong"     // >= StrongDBuV (FmReach "should come in")
	VerdictListenable = "listenable" // ListenableDBuV .. StrongDBuV
	VerdictFringe     = "fringe"     // ThresholdDBuV .. ListenableDBuV: antenna and weather decide
	VerdictUnlikely   = "unlikely"   // below ThresholdDBuV
	VerdictUnknown    = "unknown"    // no ERP, no position, or AM
	// Measured here (calibration.go), which outranks every prediction.
	VerdictHeard    = "heard"     // read at a listenable SNR at this position
	VerdictNotHeard = "not_heard" // a full-power station read at the noise floor here
)

// Terrain words besides FmFresnel's own ("clear path", "clear enough",
// "grazing the ridge", "behind a ridge").
const (
	TerrainNotAssessed = "terrain not assessed"
	TerrainNoData      = "no terrain data"
)

const (
	// DefaultOffsetDB: antenna gain less feedline and installation loss,
	// relative to Egli's reference. Unmeasured (see above).
	DefaultOffsetDB = -10.0
	// DefaultRxAGLm: the receive antenna on the RV roof.
	DefaultRxAGLm = 4.0
)

// Reach is the verdict for one station from one position.
type Reach struct {
	Verdict       string   `json:"verdict"`
	PredictedDBuV *float64 `json:"predicted_dbuv"` // after the offset
	RawDBuV       *float64 `json:"raw_dbuv,omitempty"`
	OffsetDB      float64  `json:"offset_db"`
	Terrain       string   `json:"terrain"`
	Fresnel       *float64 `json:"fresnel"`         // worst first-zone clearance (1 clear, 0.6 the rule, <0 blocked)
	TerrainLossDB *float64 `json:"terrain_loss_db"` // diffraction, already in the prediction
	Model         string   `json:"model,omitempty"`
	Note          string   `json:"note,omitempty"`
	// Set when the scanner has measured this station at this position
	// (NoteMeasured); the verdict then comes from the measurement.
	MeasuredSNRdB *float64   `json:"measured_snr_db,omitempty"`
	MeasuredAt    *time.Time `json:"measured_at,omitempty"`
	Predicted     string     `json:"predicted_verdict,omitempty"` // what the model said, when a measurement overrode it
}

// VerdictFor words a predicted level.
func VerdictFor(dbuv float64) string {
	switch {
	case dbuv >= StrongDBuV:
		return VerdictStrong
	case dbuv >= ListenableDBuV:
		return VerdictListenable
	case dbuv >= ThresholdDBuV:
		return VerdictFringe
	}
	return VerdictUnlikely
}

func r1(v float64) *float64 {
	v = math.Round(v*10) / 10
	return &v
}

// txHeights are Egli's base height (HAAT; translators carry 0 meaning
// "not given", read as 30 m) and the antenna's height above sea level
// for the terrain path (RCAMSL when sane for the ground, else ground+HAAT).
func txHAAT(s Station) float64 {
	if s.HAATm != nil && *s.HAATm > 0 {
		return *s.HAATm
	}
	return 30
}

func freqMHz(s Station) float64 { return float64(s.KHz) / 1000 }

// rawDBuV is FmReach.rawDbuv: Egli without terrain, or with it
// min(Egli, free space - terrain loss). ok false without ERP.
func rawDBuV(s Station, km, rxAGL float64, terrainLoss *float64) (float64, bool) {
	if s.ERPkW == nil || *s.ERPkW <= 0 {
		return 0, false
	}
	d := max(km, 0.5)
	erpDBm := 10 * math.Log10(*s.ERPkW*1e6)
	f := freqMHz(s)
	egli := erpDBm - reach.EgliDB(f, d, txHAAT(s), rxAGL) + 107 // dBm -> dBuV across 50 ohm
	if terrainLoss == nil {
		return egli, true
	}
	fs := erpDBm - reach.FreeSpaceDB(f, d) + 107
	return min(egli, fs-*terrainLoss), true
}

func unknownReach(terrainWords, note string) Reach {
	return Reach{Verdict: VerdictUnknown, Terrain: terrainWords, Note: note}
}

// plainReach is the prediction without terrain.
func plainReach(s Station, km, rxAGL, offset float64) Reach {
	if !s.FMBand() {
		return unknownReach(TerrainNotAssessed, "AM ground wave and skywave are not modelled")
	}
	raw, ok := rawDBuV(s, km, rxAGL, nil)
	if !ok {
		return unknownReach(TerrainNotAssessed, "no ERP in the licence record")
	}
	return Reach{Verdict: VerdictFor(raw + offset), PredictedDBuV: r1(raw + offset), RawDBuV: r1(raw),
		OffsetDB: offset, Terrain: TerrainNotAssessed, Model: "egli (plain ground, terrain not included)"}
}

// terrainPart is what a profile contributes; it is what gets cached, so
// a change of ERP or offset does not need the terrain again.
type terrainPart struct {
	LossDB  float64   `json:"loss_db"`
	Fresnel float64   `json:"fresnel"`
	Words   string    `json:"words"`
	TxAntM  float64   `json:"tx_ant_m"`
	At      time.Time `json:"at"`
}

func (t terrainPart) reach(s Station, km, rxAGL, offset float64) Reach {
	loss := t.LossDB
	raw, ok := rawDBuV(s, km, rxAGL, &loss)
	r := Reach{Terrain: t.Words, Fresnel: r2(t.Fresnel), TerrainLossDB: r1(loss), OffsetDB: offset,
		Model: "min(egli, free space - diffraction)"}
	if !ok {
		r.Verdict, r.Note = VerdictUnknown, "no ERP in the licence record"
		return r
	}
	r.Verdict, r.PredictedDBuV, r.RawDBuV = VerdictFor(raw+offset), r1(raw+offset), r1(raw)
	return r
}

func r2(v float64) *float64 {
	v = math.Round(v*100) / 100
	return &v
}

// profileTerrain samples the real ground between receiver and
// transmitter (reach.SamplesFor: about one point per 100 m) and returns
// the path's diffraction loss and Fresnel clearance.
func profileTerrain(ctx context.Context, e terrain.Elevator, rxLat, rxLon, rxAGL float64, s Station) (terrainPart, error) {
	tLat, tLon, _ := s.pos()
	total := terrain.HaversineM(rxLat, rxLon, tLat, tLon)
	smp, err := terrain.Profile(ctx, e, rxLat, rxLon, tLat, tLon, reach.SamplesFor(total))
	if err != nil {
		return terrainPart{}, err
	}
	amsl := 0.0
	if s.RCAMSLm != nil {
		amsl = *s.RCAMSLm
	}
	txAnt, _ := reach.AntennaAMSL(smp[len(smp)-1].GroundM, amsl, txHAAT(s))
	p := reach.Build(smp, smp[0].GroundM+rxAGL, txAnt, float64(s.FreqHz))
	_, loss := p.Diffraction()
	t := terrainPart{LossDB: loss, Fresnel: 1, Words: p.Verdict(), TxAntM: txAnt, At: time.Now().UTC()}
	if w, ok := p.Worst(); ok {
		t.Fresnel = w.FresnelFraction()
	}
	return t, nil
}

// Assess is the verdict for station s from a receiver rxAGLm above the
// ground at rxLat, rxLon, over the real terrain when e has it. Without
// terrain it is the plain-ground verdict and says so.
func Assess(ctx context.Context, e terrain.Elevator, rxLat, rxLon, rxAGLm float64, s Station) Reach {
	r, _ := assess(ctx, e, rxLat, rxLon, rxAGLm, DefaultOffsetDB, s, nil)
	return r
}

func assess(ctx context.Context, e terrain.Elevator, rxLat, rxLon, rxAGL, offset float64, s Station, cached *terrainPart) (Reach, *terrainPart) {
	tLat, tLon, ok := s.pos()
	if !ok {
		return unknownReach(TerrainNotAssessed, "no transmitter position in the record"), nil
	}
	km := terrain.HaversineM(rxLat, rxLon, tLat, tLon) / 1000
	if !s.FMBand() {
		return plainReach(s, km, rxAGL, offset), nil
	}
	if cached != nil {
		return cached.reach(s, km, rxAGL, offset), cached
	}
	if km < 0.05 || e == nil {
		return plainReach(s, km, rxAGL, offset), nil
	}
	t, err := profileTerrain(ctx, e, rxLat, rxLon, rxAGL, s)
	if err != nil {
		r := plainReach(s, km, rxAGL, offset)
		r.Terrain, r.Note = TerrainNoData, "no elevation data for this path ("+err.Error()+"); plain-ground prediction"
		return r, nil
	}
	return t.reach(s, km, rxAGL, offset), &t
}

// ---------------------------------------------------------------- cache

// ReachCache keeps terrain assessments on disk, keyed by station and
// receiver position (rounded to 0.005 degrees, about 500 m, so a parked
// RV's GPS wander reuses them), so a 150 km neighbourhood is profiled
// once and then served offline. Safe for concurrent use.
type ReachCache struct {
	Path     string
	RxAGLm   float64 // receive antenna height the catalogue's lookups use
	OffsetDB float64

	mu    sync.Mutex
	m     map[string]terrainPart
	dirty int
}

type reachFile struct {
	Version int                    `json:"version"`
	Entries map[string]terrainPart `json:"entries"`
}

// OpenReachCache loads path if it exists; a missing file is an empty cache.
func OpenReachCache(path string) (*ReachCache, error) {
	rc := &ReachCache{Path: path, RxAGLm: DefaultRxAGLm, OffsetDB: DefaultOffsetDB, m: map[string]terrainPart{}}
	var f reachFile
	if err := readGzJSON(path, &f); err != nil {
		if os.IsNotExist(err) {
			return rc, nil
		}
		return rc, fmt.Errorf("reach cache %s: %w (starting empty)", path, err)
	}
	if f.Version == 1 && f.Entries != nil {
		rc.m = f.Entries
	}
	return rc, nil
}

func roundPos(v float64) float64 { return math.Round(v/0.005) * 0.005 }

func reachKey(rxLat, rxLon, rxAGL float64, s Station) string {
	rc, haat := 0.0, txHAAT(s)
	if s.RCAMSLm != nil {
		rc = *s.RCAMSLm
	}
	lat, lon, _ := s.pos()
	return fmt.Sprintf("%s|%s|%d|%.4f,%.4f|%.0f|%.0f|rx %.3f,%.3f|%.1f",
		s.Call, s.Service, s.KHz, lat, lon, rc, haat, roundPos(rxLat), roundPos(rxLon), rxAGL)
}

// Lookup is the cached terrain verdict, never computing one.
func (rc *ReachCache) Lookup(rxLat, rxLon float64, s Station) (Reach, bool) {
	return rc.lookup(rxLat, rxLon, rc.RxAGLm, rc.OffsetDB, s)
}

func (rc *ReachCache) lookup(rxLat, rxLon, agl, offset float64, s Station) (Reach, bool) {
	if !s.FMBand() {
		return Reach{}, false
	}
	rc.mu.Lock()
	t, ok := rc.m[reachKey(rxLat, rxLon, agl, s)]
	rc.mu.Unlock()
	if !ok {
		return Reach{}, false
	}
	r, _ := assess(context.Background(), nil, rxLat, rxLon, agl, offset, s, &t)
	return r, true
}

// Assess is the package Assess through the cache (with rc.OffsetDB).
// Paths with no elevation data are not cached, so they are tried again
// once the tiles exist.
func (rc *ReachCache) Assess(ctx context.Context, e terrain.Elevator, rxLat, rxLon, rxAGLm float64, s Station) Reach {
	key := reachKey(rxLat, rxLon, rxAGLm, s)
	rc.mu.Lock()
	t, ok := rc.m[key]
	rc.mu.Unlock()
	var tp *terrainPart
	if ok {
		tp = &t
	}
	r, got := assess(ctx, e, rxLat, rxLon, rxAGLm, rc.OffsetDB, s, tp)
	if got != nil && !ok {
		rc.mu.Lock()
		rc.m[key] = *got
		rc.dirty++
		rc.mu.Unlock()
	}
	return r
}

// NearStats reports an AssessNear run.
type NearStats struct {
	Stations int           `json:"stations"`
	Cached   int           `json:"cached"`   // already known
	Profiled int           `json:"profiled"` // new terrain profiles
	NoData   int           `json:"no_data"`  // no elevation for the path
	Took     time.Duration `json:"took"`
}

// AssessNear profiles every FM-band station within radiusKm of the
// receiver (rc.RxAGLm high) that the cache does not hold, nearest first,
// saving as it goes. progress may be nil.
func (rc *ReachCache) AssessNear(ctx context.Context, e terrain.Elevator, c *Catalogue, rxLat, rxLon, radiusKm float64, progress func(done, total int)) (NearStats, error) {
	t0 := time.Now()
	list := c.Near(rxLat, rxLon, radiusKm, DefaultFMServices, 0)
	sort.SliceStable(list, func(a, b int) bool { return list[a].DistanceKm < list[b].DistanceKm })
	st := NearStats{Stations: len(list)}
	for i, l := range list {
		if err := ctx.Err(); err != nil {
			st.Took = time.Since(t0)
			return st, err
		}
		if _, ok := rc.Lookup(rxLat, rxLon, l.Station); ok {
			st.Cached++
		} else if r := rc.Assess(ctx, e, rxLat, rxLon, rc.RxAGLm, l.Station); r.Terrain == TerrainNoData {
			st.NoData++
		} else {
			st.Profiled++
		}
		if rc.dirtyCount() >= 50 {
			if err := rc.Save(); err != nil {
				return st, err
			}
		}
		if progress != nil {
			progress(i+1, len(list))
		}
	}
	st.Took = time.Since(t0)
	return st, rc.Save()
}

func (rc *ReachCache) dirtyCount() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.dirty
}

// Len is the number of cached assessments.
func (rc *ReachCache) Len() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.m)
}

// Save writes the cache if anything changed.
func (rc *ReachCache) Save() error {
	rc.mu.Lock()
	if rc.dirty == 0 {
		rc.mu.Unlock()
		return nil
	}
	f := reachFile{Version: 1, Entries: make(map[string]terrainPart, len(rc.m))}
	for k, v := range rc.m {
		f.Entries[k] = v
	}
	rc.dirty = 0
	rc.mu.Unlock()
	return writeGzJSON(rc.Path, f)
}
