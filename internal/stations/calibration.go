package stations

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"sync"
	"time"
)

// Calibration is FmReach.calibrate ported: the stations the scanner has
// measured are compared with the prediction for them, and the median
// difference becomes the offset applied to every prediction. It describes
// the receiver and its antenna, not a place, so it is kept across
// restarts and moves. Until two stations have been measured,
// DefaultOffsetDB stands in.
//
// THE SCALE. Hione's tuner reported RSSI in dBuV. SpectraNode's scanner
// reports SNR in dB over its own noise floor (rtl-sdr FFT bins), which is
// not a field strength, so no absolute dBuV is claimed for it. The two
// scales are tied at the one point that matters by definition: an SNR of
// HeardSNRdB is "listenable", the same thing ListenableDBuV means on the
// prediction side. A measurement therefore counts as
// SNR + (ListenableDBuV - HeardSNRdB) on the prediction's scale. That is
// a mapping of meanings, not a measurement of microvolts; it is enough to
// make the offset rank stations the way this receiver hears them.
//
// MEASUREMENT BEATS PREDICTION, as in FmReach: a station read at a
// listenable SNR at this position is "heard" whatever the model or the
// terrain says; a full-power station read at the noise floor is
// "not_heard"; anything between is "fringe".

const (
	// HeardSNRdB and above: listenable, the station is heard here.
	HeardSNRdB = 15.0
	// NotHeardSNRdB and below: the noise floor.
	NotHeardSNRdB = 3.0
	// snrToLevel puts an SNR on the prediction's scale (see above).
	snrToLevel = ListenableDBuV - HeardSNRdB
	// minFitSNR: a reading this far over the floor says something about
	// the level; one at the floor only says "at most this".
	minFitSNR = 6.0
	// MeasurementMaxAge: older readings no longer override the model.
	MeasurementMaxAge = 180 * 24 * time.Hour
)

// Measurement is one reading of one station from one position.
type Measurement struct {
	Call    string    `json:"call"`
	Service string    `json:"service"`
	KHz     int       `json:"khz"`
	SNRdB   float64   `json:"snr_db"`
	At      time.Time `json:"at"`
	RxLat   float64   `json:"rx_lat"` // rounded like the reach cache (0.005 deg)
	RxLon   float64   `json:"rx_lon"`
	RawDBuV *float64  `json:"raw_dbuv,omitempty"` // the model there, before any offset
	Terrain bool      `json:"terrain"`            // RawDBuV included the terrain
}

// Calibration holds measurements and the fitted offset. Safe for
// concurrent use.
type Calibration struct {
	Path string

	mu     sync.Mutex
	m      map[string]Measurement
	offset float64
	from   int
}

type calFile struct {
	Version      int           `json:"version"`
	OffsetDB     float64       `json:"offset_db"`
	From         int           `json:"from"`
	Measurements []Measurement `json:"measurements"`
}

// CalibrationFile is the usual name for it, beside the reach cache.
const CalibrationFile = "reach-calibration.json"

// OpenCalibration loads path; a missing file is a fresh calibration.
func OpenCalibration(path string) (*Calibration, error) {
	cal := &Calibration{Path: path, m: map[string]Measurement{}, offset: DefaultOffsetDB}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cal, nil
	}
	if err != nil {
		return cal, err
	}
	var f calFile
	if err := json.Unmarshal(b, &f); err != nil {
		return cal, fmt.Errorf("calibration %s: %w (starting fresh)", path, err)
	}
	for _, x := range f.Measurements {
		cal.m[measKey(x.Call, x.Service, x.KHz, x.RxLat, x.RxLon)] = x
	}
	cal.fitLocked()
	return cal, nil
}

func measKey(call, svc string, khz int, lat, lon float64) string {
	return fmt.Sprintf("%s|%s|%d|%.3f,%.3f", call, svc, khz, roundPos(lat), roundPos(lon))
}

// Offset is the offset in use and how many stations it was fitted from
// (0 = the default).
func (cal *Calibration) Offset() (float64, int) {
	cal.mu.Lock()
	defer cal.mu.Unlock()
	return cal.offset, cal.from
}

// Measurements is a copy of what is held, newest first.
func (cal *Calibration) Measurements() []Measurement {
	cal.mu.Lock()
	out := make([]Measurement, 0, len(cal.m))
	for _, x := range cal.m {
		out = append(out, x)
	}
	cal.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out
}

// fitLocked is the median of (measured level - raw prediction) over the
// usable readings, preferring readings whose prediction included the
// terrain (so the offset is the antenna, not the hills).
func (cal *Calibration) fitLocked() {
	var withT, all []float64
	for _, x := range cal.m {
		if x.RawDBuV == nil || x.SNRdB < minFitSNR {
			continue
		}
		d := x.SNRdB + snrToLevel - *x.RawDBuV
		all = append(all, d)
		if x.Terrain {
			withT = append(withT, d)
		}
	}
	diffs := all
	if len(withT) >= 2 {
		diffs = withT
	}
	if len(diffs) < 2 {
		cal.offset, cal.from = DefaultOffsetDB, 0
		return
	}
	sort.Float64s(diffs)
	n := len(diffs)
	med := diffs[n/2]
	if n%2 == 0 {
		med = (diffs[n/2-1] + diffs[n/2]) / 2
	}
	cal.offset, cal.from = math.Round(min(max(med, -70), 20)*10)/10, n
}

// Save writes the calibration atomically.
func (cal *Calibration) Save() error {
	cal.mu.Lock()
	f := calFile{Version: 1, OffsetDB: cal.offset, From: cal.from}
	for _, x := range cal.m {
		f.Measurements = append(f.Measurements, x)
	}
	cal.mu.Unlock()
	sort.Slice(f.Measurements, func(i, j int) bool { return f.Measurements[i].At.Before(f.Measurements[j].At) })
	b, err := json.MarshalIndent(f, "", " ")
	if err != nil {
		return err
	}
	tmp := cal.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, cal.Path)
}

// apply overrides a predicted verdict with a recent measurement of this
// station from this position, if there is one.
func (cal *Calibration) apply(r Reach, s Station, rxLat, rxLon float64) Reach {
	cal.mu.Lock()
	x, ok := cal.m[measKey(s.Call, s.Service, s.KHz, rxLat, rxLon)]
	cal.mu.Unlock()
	if !ok || time.Since(x.At) > MeasurementMaxAge {
		return r
	}
	snr, at := x.SNRdB, x.At
	r.MeasuredSNRdB, r.MeasuredAt, r.Predicted = &snr, &at, r.Verdict
	switch {
	case snr >= HeardSNRdB:
		r.Verdict = VerdictHeard
	case snr <= NotHeardSNRdB && s.Service == "FM":
		r.Verdict = VerdictNotHeard
	default:
		// Read here, above the floor but under listenable: fringe,
		// whatever the model hoped.
		r.Verdict = VerdictFringe
	}
	return r
}

// SetCalibration makes queries use cal's offset and measurements.
func (c *Catalogue) SetCalibration(cal *Calibration) {
	c.mu.Lock()
	c.cal = cal
	c.mu.Unlock()
}

// SetReceiver is where measurements passed to NoteMeasured are taken.
func (c *Catalogue) SetReceiver(lat, lon float64) {
	c.mu.Lock()
	c.rxLat, c.rxLon, c.haveRx = lat, lon, true
	c.mu.Unlock()
}

// NoteMeasured records the scanner's SNR (dB over its noise floor) for a
// station at the receiver position, refits the offset and saves. call may
// be empty: the station is then the most plausible one on khz here. It
// needs SetCalibration and SetReceiver first.
func (c *Catalogue) NoteMeasured(call string, khz int, snrDB float64, at time.Time) error {
	c.mu.RLock()
	cal, rc, lat, lon, have := c.cal, c.reach, c.rxLat, c.rxLon, c.haveRx
	c.mu.RUnlock()
	if cal == nil || !have {
		return errors.New("stations: NoteMeasured needs SetCalibration and SetReceiver")
	}
	var st *Station
	bestKm := math.Inf(1)
	if call == "" {
		l, ok := c.AtFrequency(lat, lon, khz, 0)
		if !ok {
			return fmt.Errorf("stations: no catalogued station on %d kHz near the receiver", khz)
		}
		s := l.Station
		st = &s
	} else {
		for _, s := range c.ByCall(call) {
			s := s
			sLat, sLon, ok := s.pos()
			if !ok || abs(s.KHz-khz) > 50 || s.FMBand() != (khz >= 2000) {
				continue
			}
			if km := distKm(lat, lon, sLat, sLon); km < bestKm {
				st, bestKm = &s, km
			}
		}
		if st == nil {
			return fmt.Errorf("stations: %s on %d kHz is not in the catalogue", call, khz)
		}
	}
	if at.IsZero() {
		at = time.Now()
	}
	x := Measurement{Call: st.Call, Service: st.Service, KHz: st.KHz, SNRdB: math.Round(snrDB*10) / 10,
		At: at.UTC(), RxLat: roundPos(lat), RxLon: roundPos(lon)}
	agl := DefaultRxAGLm
	if rc != nil {
		agl = rc.RxAGLm
	}
	if r, ok := func() (Reach, bool) {
		if rc == nil {
			return Reach{}, false
		}
		return rc.lookup(lat, lon, agl, 0, *st)
	}(); ok && r.RawDBuV != nil {
		x.RawDBuV, x.Terrain = r.RawDBuV, true
	} else if sLat, sLon, ok := st.pos(); ok {
		x.RawDBuV = plainReach(*st, distKm(lat, lon, sLat, sLon), agl, 0).RawDBuV
	}
	cal.mu.Lock()
	cal.m[measKey(x.Call, x.Service, x.KHz, lat, lon)] = x
	cal.fitLocked()
	cal.mu.Unlock()
	return cal.Save()
}
