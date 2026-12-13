package main

// Soft seek: a sweep of the FM band that marks what is receivable here, on
// whichever radio the FM listen holds (it takes one if none is running,
// and gives it back afterwards).
//
// Pass 1, power: 2.048 MS/s windows 1.6 MHz apart, each FM channel's mean
// power over ±80 kHz against the window's floor (8192-point FFTs, 250 Hz
// bins, the DC bins left out). About three seconds for the band.
//
// Pass 2, identity: the strongest candidates (up to 30, SNR 15 dB and up)
// each get up to 3.5 s through the full receiver for the RDS PI and PS.
// A station is "receivable" with SNR ≥ 15 dB; one whose RDS decodes is
// confirmed by name as well.
//
// What was heard is kept per frequency (DATA_DIR/scanner/fm/heard.json),
// and the station list shows it beside the catalogue's prediction.

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/fm"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

const (
	fmScanRate     = 2_048_000
	fmScanFFT      = 8192
	fmReceivableDB = 15.0
)

type fmScanResult struct {
	FreqHz     int64   `json:"freq_hz"`
	SNRdB      float64 `json:"snr_db"`
	PowerDB    float64 `json:"power_db"`
	Receivable bool    `json:"receivable"`
	PI         string  `json:"pi,omitempty"`
	PICall     string  `json:"pi_call,omitempty"`
	PS         string  `json:"ps,omitempty"`
	Stereo     bool    `json:"stereo,omitempty"`
	RDSOKPct   float64 `json:"rds_ok_pct,omitempty"`
	Station    any     `json:"station"`
}

type fmScanState struct {
	Status   string         `json:"status"` // idle running done error
	Phase    string         `json:"phase,omitempty"`
	Progress float64        `json:"progress"`
	Started  *time.Time     `json:"started,omitempty"`
	Finished *time.Time     `json:"finished,omitempty"`
	Device   string         `json:"device,omitempty"`
	Error    string         `json:"error,omitempty"`
	Results  []fmScanResult `json:"results"`
}

// fmHeard is the last time a frequency was measured here.
type fmHeard struct {
	SNRdB  float64   `json:"snr_db"`
	RSSI   float64   `json:"rssi_dbfs,omitempty"`
	PI     string    `json:"pi,omitempty"`
	PS     string    `json:"ps,omitempty"`
	PIOK   bool      `json:"pi_ok"`
	At     time.Time `json:"at"`
	Source string    `json:"source"` // scan or listen
}

type fmScanner struct {
	h            *fmHub
	mu           sync.Mutex
	st           fmScanState
	heard        map[int64]fmHeard
	path         string
	lastSave     time.Time
	stopWhenDone bool
}

func newFMScanner(h *fmHub) *fmScanner {
	sc := &fmScanner{h: h, st: fmScanState{Status: "idle", Results: []fmScanResult{}}, heard: map[int64]fmHeard{},
		path: filepath.Join(h.s.cfg.DataDir, "scanner", "fm")}
	if b, err := os.ReadFile(filepath.Join(sc.path, "heard.json")); err == nil {
		json.Unmarshal(b, &sc.heard)
	}
	if b, err := os.ReadFile(filepath.Join(sc.path, "scan.json")); err == nil {
		var st fmScanState
		if json.Unmarshal(b, &st) == nil {
			st.Status = map[bool]string{true: "done", false: "idle"}[st.Finished != nil]
			sc.st = st
		}
	}
	return sc
}

func (sc *fmScanner) state() fmScanState {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	st := sc.st
	st.Results = append([]fmScanResult(nil), sc.st.Results...)
	for i := range st.Results {
		st.Results[i].Station = sc.h.extra.stationFor(st.Results[i].FreqHz, piCode(st.Results[i].PI))
	}
	return st
}

func (sc *fmScanner) heardAt(freq int64) (fmHeard, bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	v, ok := sc.heard[freq]
	return v, ok
}

// noteHeard records a measurement made while listening.
func (sc *fmScanner) noteHeard(freq int64, snr, rssi float64, rs fm.RDSState) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	v := fmHeard{SNRdB: math.Round(snr*10) / 10, RSSI: rssi, PI: rs.PI, PS: rs.PS, PIOK: rs.PI != "", At: time.Now(), Source: "listen"}
	if old, ok := sc.heard[freq]; ok && v.PI == "" && old.PI != "" {
		v.PI, v.PS, v.PIOK = old.PI, old.PS, old.PIOK
	}
	sc.heard[freq] = v
	if time.Since(sc.lastSave) > time.Minute {
		sc.saveLocked()
	}
}

func (sc *fmScanner) saveLocked() {
	sc.lastSave = time.Now()
	os.MkdirAll(sc.path, 0o755)
	if b, err := json.Marshal(sc.heard); err == nil {
		writeFileAtomic(filepath.Join(sc.path, "heard.json"), b)
	}
	if b, err := json.Marshal(sc.st); err == nil {
		writeFileAtomic(filepath.Join(sc.path, "scan.json"), b)
	}
}

func writeFileAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// request asks the running listen to sweep, starting one if needed.
func (sc *fmScanner) request(dev string) error {
	sc.mu.Lock()
	if sc.st.Status == "running" {
		sc.mu.Unlock()
		return nil
	}
	now := time.Now()
	sc.st = fmScanState{Status: "running", Phase: "waiting for a radio", Started: &now, Results: []fmScanResult{}}
	sc.mu.Unlock()
	h := sc.h
	h.mu.Lock()
	on, freq := h.on, h.freq
	h.mu.Unlock()
	if !on {
		if freq == 0 {
			freq = 101_900_000
		}
		if _, err := h.tune(freq, dev); err != nil {
			sc.fail(err.Error())
			return err
		}
		sc.mu.Lock()
		sc.stopWhenDone = true
		sc.mu.Unlock()
	}
	select {
	case h.scanReq <- struct{}{}:
	default:
	}
	return nil
}

func (sc *fmScanner) fail(msg string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	now := time.Now()
	sc.st.Status, sc.st.Error, sc.st.Finished = "error", msg, &now
}

func (sc *fmScanner) progress(phase string, p float64) {
	sc.mu.Lock()
	sc.st.Phase, sc.st.Progress = phase, math.Round(p*1000)/1000
	sc.mu.Unlock()
}

// sweep runs on the listen's goroutine with its connection; the caller
// restores the rate and frequency afterwards.
func (sc *fmScanner) sweep(ctx context.Context, conn *rtltcp.Conn, d sdrpool.Device, _ Assignment) {
	sc.mu.Lock()
	sc.st.Device = d.ID
	sc.mu.Unlock()
	defer func() {
		sc.mu.Lock()
		stop := sc.stopWhenDone
		sc.stopWhenDone = false
		sc.mu.Unlock()
		if stop {
			go sc.h.stop()
		}
	}()
	res, err := sc.powerPass(ctx, conn)
	if err != nil {
		sc.fail(err.Error())
		return
	}
	sc.mu.Lock()
	sc.st.Results = res
	sc.mu.Unlock()
	sc.identityPass(ctx, conn, res)
	now := time.Now()
	sc.mu.Lock()
	if sc.st.Status == "running" {
		sc.st.Status, sc.st.Finished, sc.st.Progress, sc.st.Phase = "done", &now, 1, ""
	}
	for _, r := range sc.st.Results {
		v := fmHeard{SNRdB: r.SNRdB, PI: r.PI, PS: r.PS, PIOK: r.PI != "", At: now, Source: "scan"}
		if old, ok := sc.heard[r.FreqHz]; ok && v.PI == "" && old.PI != "" && now.Sub(old.At) < 30*24*time.Hour {
			v.PI, v.PS = old.PI, old.PS
		}
		sc.heard[r.FreqHz] = v
	}
	sc.saveLocked()
	sc.mu.Unlock()
}

func (sc *fmScanner) powerPass(ctx context.Context, conn *rtltcp.Conn) ([]fmScanResult, error) {
	if err := conn.SetRate(fmScanRate); err != nil {
		return nil, err
	}
	spec := dsp.NewSpectrum(fmScanFFT, dsp.BlackmanHarris)
	raw := make([]byte, fmScanFFT*2)
	iq := make([]complex64, 0, fmScanFFT)
	var out []fmScanResult
	los := []int64{}
	for lo := int64(88_600_000); lo-700_000 <= 107_900_000; lo += 1_600_000 {
		los = append(los, lo)
	}
	binHz := float64(fmScanRate) / fmScanFFT
	for wi, lo := range los {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		sc.progress("measuring the band", float64(wi)/float64(len(los))*0.25)
		if err := conn.SetFreq(lo); err != nil {
			return nil, err
		}
		if err := conn.Discard(2*262144 + fmScanRate/20*2); err != nil {
			return nil, err
		}
		spec.Reset()
		spec.Alpha = 0.125
		for k := 0; k < 8; k++ {
			if err := conn.Read(raw); err != nil {
				return nil, err
			}
			iq = dsp.U8ToIQ(raw, iq[:0])
			spec.Add(iq)
		}
		lin := spec.Linear()
		sorted := append([]float64(nil), lin[fmScanFFT/10:fmScanFFT-fmScanFFT/10]...)
		sort.Float64s(sorted)
		floor := sorted[len(sorted)/10]
		for off := int64(-700_000); off <= 700_000; off += 200_000 {
			f := lo + off
			if f < 87_900_000 || f > 107_900_000 {
				continue
			}
			mid := fmScanFFT/2 + int(float64(off)/binHz)
			half := int(80_000 / binHz)
			var s float64
			n := 0
			for i := mid - half; i <= mid+half; i++ {
				if i < 0 || i >= len(lin) || (i > fmScanFFT/2-12 && i < fmScanFFT/2+12) {
					continue // the DC spike
				}
				s += lin[i]
				n++
			}
			if n == 0 {
				continue
			}
			p := s / float64(n)
			snr := 10 * math.Log10((p+1e-30)/(floor+1e-30))
			out = append(out, fmScanResult{FreqHz: f, SNRdB: math.Round(snr*10) / 10, PowerDB: math.Round(10*math.Log10(p+1e-30)*10) / 10, Receivable: snr >= fmReceivableDB})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FreqHz < out[j].FreqHz })
	return out, nil
}

func (sc *fmScanner) identityPass(ctx context.Context, conn *rtltcp.Conn, res []fmScanResult) {
	if err := conn.SetRate(fm.IQRate); err != nil {
		return
	}
	var idx []int
	for i, r := range res {
		if r.Receivable {
			idx = append(idx, i)
		}
	}
	sort.Slice(idx, func(a, b int) bool { return res[idx[a]].SNRdB > res[idx[b]].SNRdB })
	if len(idx) > 30 {
		idx = idx[:30]
	}
	raw := make([]byte, capBlock*2)
	iq := make([]complex64, 0, capBlock)
	for k, i := range idx {
		if ctx.Err() != nil {
			return
		}
		f := res[i].FreqHz
		sc.progress("reading RDS", 0.25+0.75*float64(k)/float64(len(idx)))
		if conn.SetFreq(f-fm.Offset) != nil || conn.Discard(2*262144) != nil {
			return
		}
		rx := fm.NewReceiver()
		deadline := time.Now().Add(3500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if conn.Read(raw) != nil {
				return
			}
			iq = dsp.U8ToIQ(raw, iq[:0])
			rx.Process(iq)
			if st := rx.RDS().State(); st.PI != "" && len(st.PSRecent) > 0 {
				break
			}
		}
		st := rx.RDS().State()
		sc.mu.Lock()
		r := &sc.st.Results[i]
		r.PI, r.Stereo, r.RDSOKPct = st.PI, rx.Signal().Stereo, st.OKPct
		if len(st.PSRecent) > 0 {
			r.PS = st.PSRecent[len(st.PSRecent)-1]
		}
		if st.PICode != 0 {
			r.PICall = sc.h.extra.callForPI(st.PICode)
		}
		sc.mu.Unlock()
	}
}

// piCode parses a hex PI ("54A8"); 0 if none.
func piCode(s string) uint16 {
	var v uint16
	for _, c := range s {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'A' && c <= 'F':
			v |= uint16(c-'A') + 10
		case c >= 'a' && c <= 'f':
			v |= uint16(c-'a') + 10
		default:
			return 0
		}
	}
	return v
}
