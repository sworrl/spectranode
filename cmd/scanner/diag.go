package main

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/dsp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

// DiagCheck is one measured RF, antenna, calibration, or USB bus health check.
type DiagCheck struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // ok, warn, bad, info
	Value  string `json:"value"`
	Detail string `json:"detail"`
	Action string `json:"action,omitempty"`
}

// RadioDSPSummary captures live DSP cleanup state for one radio.
type RadioDSPSummary struct {
	Active       bool             `json:"active"`
	UpdatedAt    *time.Time       `json:"updated_at,omitempty"`
	CenterHz     int64            `json:"center_hz,omitempty"`
	RateHz       float64          `json:"rate_hz,omitempty"`
	FloorDBFS    *float64         `json:"floor_dbfs,omitempty"`
	DCSpikeDB    *float64         `json:"dc_spike_db,omitempty"`
	IQCorr       dsp.IQCorrStats  `json:"iq_corr"`
	NoiseBlanker dsp.BlankerStats `json:"noise_blanker"`
	Spurs        []dsp.Spur       `json:"spurs,omitempty"`
}

// RadioUSBDiag captures live USB bus and power link state.
type RadioUSBDiag struct {
	VMPort       string `json:"vm_port,omitempty"`
	HostPort     string `json:"host_port,omitempty"`
	SpeedMbps    string `json:"speed_mbps,omitempty"`
	PowerControl string `json:"power_control,omitempty"`
	State        string `json:"state,omitempty"`
	Attempts     int    `json:"attempts,omitempty"`
}

// RadioDiag is the full diagnostic report for one RTL-SDR dongle.
type RadioDiag struct {
	Device           string          `json:"device"`
	Label            string          `json:"label"`
	Index            int             `json:"index"`
	Serial           string          `json:"serial"`
	Present          bool            `json:"present"`
	Duty             string          `json:"duty"`
	Health           string          `json:"health"` // ok, warn, bad
	Score            int             `json:"score"`  // 0..100
	ConfiguredPPM    int             `json:"configured_ppm"`
	ConfiguredGainDB *float64        `json:"configured_gain_db,omitempty"`
	ADSB             *ADSBStats      `json:"adsb,omitempty"`
	DSP              RadioDSPSummary `json:"dsp"`
	USB              RadioUSBDiag    `json:"usb"`
	Checks           []DiagCheck     `json:"checks"`
}

type devDiagState struct {
	lastDSP         time.Time
	centerHz        int64
	rate            float64
	iqCorr          dsp.IQCorrStats
	spurs           []dsp.Spur
	bankFloorDB     float64
	hasBankFloor    bool
	blankerSamples  int64
	blankerImpulses int64
	clipEMA         float64
	hasClip         bool
}

type diagHub struct {
	s    *service
	mu   sync.Mutex
	devs map[string]*devDiagState
}

func newDiagHub(s *service) *diagHub {
	return &diagHub{s: s, devs: map[string]*devDiagState{}}
}

func (d *diagHub) stateLocked(dev string) *devDiagState {
	st := d.devs[dev]
	if st == nil {
		st = &devDiagState{}
		d.devs[dev] = st
	}
	return st
}

func (d *diagHub) noteDSP(dev string, centerHz int64, rate float64, iqc dsp.IQCorrStats, spurs []dsp.Spur, bankFloor, clipFrac float64) {
	if d == nil || dev == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.stateLocked(dev)
	st.lastDSP = time.Now().UTC()
	st.centerHz = centerHz
	st.rate = rate
	st.iqCorr = iqc
	if spurs != nil {
		st.spurs = append([]dsp.Spur(nil), spurs...)
	}
	if bankFloor > 0 {
		st.bankFloorDB = math.Round(dsp.DB(bankFloor)*10) / 10
		st.hasBankFloor = true
	}
	if !st.hasClip {
		st.clipEMA = clipFrac
		st.hasClip = true
	} else {
		st.clipEMA += 0.1 * (clipFrac - st.clipEMA)
	}
}

func (d *diagHub) noteBlanker(dev string, samples, impulses int64) {
	if d == nil || dev == "" || samples <= 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.stateLocked(dev)
	st.blankerSamples += samples
	st.blankerImpulses += impulses
}

func (d *diagHub) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sdr/diagnostics", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, d.report())
	})
}

func usbSysfsInfo(sysRoot, vmPort string) (speed, powerCtrl string) {
	if sysRoot == "" || vmPort == "" || !sdrpool.ValidPort(vmPort) {
		return "", ""
	}
	dir := filepath.Join(sysRoot, "bus/usb/devices", vmPort)
	if b, err := os.ReadFile(filepath.Join(dir, "speed")); err == nil {
		speed = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "power/control")); err == nil {
		powerCtrl = strings.TrimSpace(string(b))
	}
	return speed, powerCtrl
}

func evalADSBChecks(adsb *ADSBStats, confGainDB *float64) []DiagCheck {
	var checks []DiagCheck
	// 1. Antenna / Front-End Noise Floor on 1090 MHz
	var floorChk DiagCheck
	floorChk.ID = "antenna_floor"
	floorChk.Name = "Antenna & noise floor"
	floorChk.Value = fmt.Sprintf("%.1f dBFS", adsb.NoiseDBFS)
	switch {
	case adsb.NoiseDBFS > -25.0:
		floorChk.Status = "bad"
		floorChk.Detail = fmt.Sprintf("1090 MHz noise floor %.1f dBFS is severely elevated (ideal -36 to -30 dBFS); local LNA/RFI overload likely reducing weak distant frames.", adsb.NoiseDBFS)
		floorChk.Action = "Lower ADS-B gain in Radios -> ISSRX or add a 1090 MHz cavity/SAW filter."
	case adsb.NoiseDBFS > -29.5:
		floorChk.Status = "warn"
		floorChk.Detail = fmt.Sprintf("1090 MHz noise floor %.1f dBFS is warm (gain %.1f dB, ideal floor -36 to -30 dBFS).", adsb.NoiseDBFS, adsb.GainDB)
		floorChk.Action = "Try fixed gain 42.1–44.5 dB instead of max auto 49.6 dB to improve dynamic range."
	case adsb.NoiseDBFS < -39.0:
		floorChk.Status = "warn"
		floorChk.Detail = fmt.Sprintf("Noise floor %.1f dBFS is unusually low; check coax, SMA connector, or bias-T power.", adsb.NoiseDBFS)
		floorChk.Action = "Inspect 1090 MHz coax, connectors, and inline LNA power."
	default:
		floorChk.Status = "ok"
		floorChk.Detail = fmt.Sprintf("1090 MHz noise floor %.1f dBFS is healthy (signal %.1f dBFS).", adsb.NoiseDBFS, adsb.SignalDBFS)
	}
	checks = append(checks, floorChk)

	// 2. ADC Headroom & Strong-Signal Clipping (> -3 dBFS in readsb)
	var adcChk DiagCheck
	adcChk.ID = "adc_headroom"
	adcChk.Name = "ADC headroom & gain"
	adcChk.Value = fmt.Sprintf("%.1f%% strong @ %.1f dB", adsb.StrongPct, adsb.GainDB)
	gainHint := fmt.Sprintf("Step gain down from %.1f dB to ~42–44 dB.", adsb.GainDB)
	if confGainDB != nil && *confGainDB < 45 {
		gainHint = fmt.Sprintf("Try lowering manual gain slightly below %.1f dB.", *confGainDB)
	}
	switch {
	case adsb.StrongPct > 10.0:
		adcChk.Status = "bad"
		adcChk.Detail = fmt.Sprintf("%.1f%% of recent frames exceeded -3 dBFS (peak %.1f dBFS at %.1f dB gain); close aircraft are clipping.", adsb.StrongPct, adsb.PeakDBFS, adsb.GainDB)
		adcChk.Action = gainHint
	case adsb.StrongPct > 4.0 || adsb.PeakDBFS > -1.5:
		adcChk.Status = "warn"
		adcChk.Detail = fmt.Sprintf("%.1f%% strong frames (> -3 dBFS), peak %.1f dBFS at %.1f dB gain.", adsb.StrongPct, adsb.PeakDBFS, adsb.GainDB)
		adcChk.Action = gainHint
	default:
		adcChk.Status = "ok"
		adcChk.Detail = fmt.Sprintf("%.1f%% strong frames, peak %.1f dBFS at %.1f dB gain.", adsb.StrongPct, adsb.PeakDBFS, adsb.GainDB)
	}
	checks = append(checks, adcChk)

	// 3. Antenna Coverage & CRC / Drops
	var covChk DiagCheck
	covChk.ID = "ref_beacon"
	covChk.Name = "Coverage & drops"
	covChk.Value = fmt.Sprintf("%.1f km · %d tracks", adsb.MaxRangeKm, adsb.TracksAll)
	switch {
	case adsb.SamplesDropped > 0 || adsb.SamplesLost > 0:
		covChk.Status = "warn"
		covChk.Detail = fmt.Sprintf("Max range %.1f km, %d valid msgs/min, bad CRC %.1f%%, USB drops %d (lost %d).", adsb.MaxRangeKm, adsb.MessagesValid, adsb.BadCRCPct, adsb.SamplesDropped, adsb.SamplesLost)
		covChk.Action = "Check USB hub bandwidth or contention if dropped samples continue rising."
	case adsb.TracksAll >= 10 && float64(adsb.TracksSingle) > 0.6*float64(adsb.TracksAll):
		covChk.Status = "warn"
		covChk.Detail = fmt.Sprintf("%d of %d tracks are single-message (%d%%); possible horizon/multipath bursts or overload.", adsb.TracksSingle, adsb.TracksAll, adsb.TracksSingle*100/adsb.TracksAll)
	default:
		covChk.Status = "ok"
		covChk.Detail = fmt.Sprintf("Max range %.1f km, %d valid msgs/min (%d accepted, %.1f%% bad CRC), 0 drops.", adsb.MaxRangeKm, adsb.MessagesValid, adsb.Accepted, adsb.BadCRCPct)
	}
	checks = append(checks, covChk)
	return checks
}

func evalAntennaFloor(floorDB float64, hasFloor bool, source string) DiagCheck {
	chk := DiagCheck{ID: "antenna_floor", Name: "Antenna & noise floor"}
	if !hasFloor {
		chk.Status = "info"
		chk.Value = "waiting"
		chk.Detail = "Waiting for an active IQ spectrum frame from this radio."
		return chk
	}
	chk.Value = fmt.Sprintf("%.1f dBFS", floorDB)
	switch {
	case floorDB > -55.0:
		chk.Status = "bad"
		chk.Detail = fmt.Sprintf("Wideband noise floor %.1f dBFS (%s) is high; strong nearby RFI, USB noise, or front-end overload.", floorDB, source)
		chk.Action = "Check nearby switching power supplies, reduce gain, or inspect antenna placement."
	case floorDB > -61.0:
		chk.Status = "warn"
		chk.Detail = fmt.Sprintf("Noise floor %.1f dBFS (%s) is slightly elevated above nominal -84 to -61 dBFS.", floorDB, source)
		chk.Action = "Monitor nearby ISM/USB noise sources if weak stations drop out."
	case floorDB < -86.0:
		chk.Status = "warn"
		chk.Detail = fmt.Sprintf("Noise floor %.1f dBFS (%s) is unusually quiet; possible open coax, disconnected antenna, or 0 dB gain.", floorDB, source)
		chk.Action = "Verify SMA connector, feedline continuity, and configured gain."
	default:
		chk.Status = "ok"
		chk.Detail = fmt.Sprintf("Noise floor %.1f dBFS (%s) is within healthy -84 to -61 dBFS range.", floorDB, source)
	}
	return chk
}

func evalPPMDrift(confPPM int, offsets []float64) DiagCheck {
	chk := DiagCheck{ID: "ppm_drift", Name: "Frequency calibration"}
	if len(offsets) == 0 {
		chk.Status = "info"
		chk.Value = fmt.Sprintf("%d ppm set", confPPM)
		chk.Detail = "No recent narrowband carrier offset measurements for this radio in the last 24 h."
		return chk
	}
	med := dsp.Median(offsets)
	recPPM := confPPM + int(math.Round(med))
	chk.Value = fmt.Sprintf("%+.1f ppm (%d set)", med, confPPM)
	switch {
	case math.Abs(med) > 8.0:
		chk.Status = "bad"
		chk.Detail = fmt.Sprintf("Median carrier error is %+.1f ppm across %d recent hits; narrowband FM selectivity may degrade.", med, len(offsets))
		chk.Action = fmt.Sprintf("Update PPM correction from %d to %d in this radio's settings.", confPPM, recPPM)
	case math.Abs(med) > 3.0:
		chk.Status = "warn"
		chk.Detail = fmt.Sprintf("Crystal has drifted %+.1f ppm across %d recent hits.", med, len(offsets))
		chk.Action = fmt.Sprintf("Adjust PPM correction from %d to %d for centered channel filtering.", confPPM, recPPM)
	default:
		chk.Status = "ok"
		chk.Detail = fmt.Sprintf("Median carrier error %+.1f ppm across %d recent hits (configured %d ppm).", med, len(offsets), confPPM)
	}
	return chk
}

func evalUSBPower(usb RadioUSBDiag, present bool, retuneP95Ms float64) DiagCheck {
	chk := DiagCheck{ID: "usb_link", Name: "USB bus & power"}
	if !present {
		chk.Status = "bad"
		chk.Value = "offline"
		chk.Detail = fmt.Sprintf("Dongle missing from VM USB bus (host port %s, VM port %s, recovery state %s).", usb.HostPort, usb.VMPort, usb.State)
		chk.Action = "Check USB Recovery / Proxmox passthrough or replug the dongle if recovery exhausted."
		return chk
	}
	parts := []string{}
	if usb.VMPort != "" {
		parts = append(parts, "VM "+usb.VMPort)
	}
	if usb.HostPort != "" {
		parts = append(parts, "host "+usb.HostPort)
	}
	if usb.SpeedMbps != "" {
		parts = append(parts, usb.SpeedMbps+"M")
	}
	if usb.PowerControl != "" {
		parts = append(parts, "pwr "+usb.PowerControl)
	}
	chk.Value = strings.Join(parts, " · ")
	if chk.Value == "" {
		chk.Value = "present"
	}
	retuneNote := ""
	if retuneP95Ms > 0 {
		retuneNote = fmt.Sprintf(", retune p95 %.1f ms", retuneP95Ms)
	}
	switch {
	case usb.PowerControl == "auto":
		chk.Status = "warn"
		chk.Detail = fmt.Sprintf("USB autosuspend is 'auto' on %s (can drop stream or force replugs); %d recovery events%s.", usb.VMPort, usb.Attempts, retuneNote)
		chk.Action = "Ensure udev rule sets power/control=on for RTL-SDRs and hubs."
	case usb.SpeedMbps != "" && usb.SpeedMbps != "480" && usb.SpeedMbps != "5000":
		chk.Status = "warn"
		chk.Detail = fmt.Sprintf("USB link negotiated at %s Mbps instead of USB 2.0 480 Mbps%s.", usb.SpeedMbps, retuneNote)
		chk.Action = "Check hub/cable quality; 2.4 MS/s streams need full 480 Mbps USB 2.0."
	default:
		chk.Status = "ok"
		chk.Detail = fmt.Sprintf("USB link stable on host %s -> VM %s (autosuspend %s, %d recovery attempts%s).", usb.HostPort, usb.VMPort, emptyDash(usb.PowerControl), usb.Attempts, retuneNote)
	}
	return chk
}

func emptyDash(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func (d *diagHub) report() map[string]any {
	s := d.s
	st := s.scan.state()
	poolDevs := s.pool.Devices()
	var uv usbView
	if s.usb != nil {
		uv = s.usb.view()
	}
	usbByID := map[string]*usbRec{}
	for _, r := range uv.Dongles {
		usbByID[r.ID] = r
	}
	vmSys := map[string]sdrpool.USBDev{}
	for _, u := range sdrpool.ListRTL("/sys") {
		if u.Serial != "" {
			vmSys[u.Serial] = u
		}
	}
	// Gather recent 24h hits for PPM & NWR beacon checks.
	var recentHits []Hit
	if s.hits != nil {
		recentHits = s.hits.list(400, time.Now().Add(-24*time.Hour))
	}
	// Compute worst retune p95 ms (helpful context for USB latency).
	var p95Retune float64
	if snap := retunes.snapshot(); snap != nil {
		for _, v := range snap {
			if m, ok := v.(map[string]any); ok {
				if p95, ok := m["p95_dead_ms"].(float64); ok && p95 > p95Retune {
					p95Retune = p95
				}
			}
		}
	}

	var radios []RadioDiag
	seen := map[string]bool{}
	var recs []string
	addRec := func(label, msg string) {
		if msg == "" {
			return
		}
		item := label + ": " + msg
		for _, existing := range recs {
			if existing == item {
				return
			}
		}
		recs = append(recs, item)
	}

	for _, dg := range st.Dongles {
		seen[dg.ID] = true
		devObj := dg.Device
		for _, p := range poolDevs {
			if p.ID == dg.ID {
				devObj = p
				break
			}
		}
		assign := s.tasks.get(devObj)
		label := assign.Label
		if label == "" {
			label = devObj.Name
		}
		if label == "" {
			label = dg.ID
		}
		ts := s.tasks.statsFor(dg.ID)
		var wk *workerState
		for i := range st.Workers {
			if st.Workers[i].Device == dg.ID {
				cp := st.Workers[i]
				wk = &cp
				break
			}
		}
		duty := assign.Idle
		if wk != nil && wk.Duty != "" {
			duty = wk.Duty
		}
		if ts != nil && ts.Kind != "" {
			duty = ts.Kind
		}

		rd := RadioDiag{
			Device:           dg.ID,
			Label:            label,
			Index:            dg.Index,
			Serial:           dg.Serial,
			Present:          true,
			Duty:             duty,
			ConfiguredPPM:    s.tasks.ppm(assign),
			ConfiguredGainDB: assign.GainDB,
		}
		if ts != nil && ts.ADSB != nil {
			rd.ADSB = ts.ADSB
		}

		// USB metadata
		if u := usbByID[dg.ID]; u != nil {
			rd.USB.VMPort = u.VMPort
			rd.USB.HostPort = u.HostPort
			rd.USB.State = u.State
			rd.USB.Attempts = u.Attempts
		}
		if rd.USB.VMPort == "" {
			if su, ok := vmSys[dg.Serial]; ok {
				rd.USB.VMPort = su.Port
			} else if su, ok := vmSys[dg.ID]; ok {
				rd.USB.VMPort = su.Port
			}
		}
		rd.USB.SpeedMbps, rd.USB.PowerControl = usbSysfsInfo("/sys", rd.USB.VMPort)

		// Snapshot live DSP state & peek
		d.mu.Lock()
		ds := d.devs[dg.ID]
		var dsCopy devDiagState
		hasDS := ds != nil
		if ds != nil {
			dsCopy = *ds
			dsCopy.spurs = append([]dsp.Spur(nil), ds.spurs...)
		}
		d.mu.Unlock()

		peeks.mu.Lock()
		wp := peeks.wide[dg.ID]
		peeks.mu.Unlock()

		if hasDS && !dsCopy.lastDSP.IsZero() {
			t := dsCopy.lastDSP
			rd.DSP.UpdatedAt = &t
			rd.DSP.Active = time.Since(t) < 10*time.Second
			rd.DSP.CenterHz = dsCopy.centerHz
			rd.DSP.RateHz = dsCopy.rate
			rd.DSP.IQCorr = dsCopy.iqCorr
			rd.DSP.Spurs = dsCopy.spurs
			if dsCopy.blankerSamples > 0 {
				rd.DSP.NoiseBlanker = dsp.BlankerStats{
					Samples:  dsCopy.blankerSamples,
					Impulses: dsCopy.blankerImpulses,
					RatePct:  math.Round(10000*float64(dsCopy.blankerImpulses)/float64(dsCopy.blankerSamples)) / 100,
				}
			}
			if dsCopy.hasBankFloor {
				fl := dsCopy.bankFloorDB
				rd.DSP.FloorDBFS = &fl
			}
		}
		if wp != nil && time.Since(wp.T) < 15*time.Second {
			dc := wp.dcSpikeDB
			rd.DSP.DCSpikeDB = &dc
			if rd.DSP.FloorDBFS == nil {
				fl := r1(dsp.DB(wp.floor))
				rd.DSP.FloorDBFS = &fl
			}
		}

		// Collect device hits for PPM drift & NWR reference beacon
		var ppmOffsets []float64
		var latestNWR *Hit
		for i := range recentHits {
			h := &recentHits[i]
			if h.Device != dg.ID {
				continue
			}
			if h.Scope != nil && h.Scope.OffsetPPM != nil {
				ppmOffsets = append(ppmOffsets, *h.Scope.OffsetPPM)
			}
			if latestNWR == nil && (h.Category == "nwr" || (h.FreqHz >= 162_400_000 && h.FreqHz <= 162_550_000)) {
				cp := *h
				latestNWR = &cp
			}
		}

		if rd.ADSB != nil {
			rd.Checks = append(rd.Checks, evalADSBChecks(rd.ADSB, assign.GainDB)...)
			rd.Checks = append(rd.Checks,
				evalPPMDrift(rd.ConfiguredPPM, nil),
				DiagCheck{ID: "iq_dc", Name: "DC spike & I/Q balance", Status: "info", Value: "readsb", Detail: "Dedicated 1090 MHz binary amplitude demodulator driven directly by readsb."},
				evalUSBPower(rd.USB, true, 0),
			)
		} else {
			// Check 1: Antenna & floor
			floorVal, hasFloor, floorSrc := 0.0, false, ""
			if wp != nil && time.Since(wp.T) < 15*time.Second {
				floorVal, hasFloor, floorSrc = r1(dsp.DB(wp.floor)), true, "wide FFT"
			} else if rd.DSP.FloorDBFS != nil {
				floorVal, hasFloor, floorSrc = *rd.DSP.FloorDBFS, true, "channelizer"
			} else {
				for i := range recentHits {
					if recentHits[i].Device == dg.ID && recentHits[i].Scope != nil {
						floorVal, hasFloor, floorSrc = recentHits[i].Scope.FloorDB, true, "last capture"
						break
					}
				}
			}
			rd.Checks = append(rd.Checks, evalAntennaFloor(floorVal, hasFloor, floorSrc))

			// Check 2: ADC headroom & clipping
			clipPct, _, hasClip := clipFor(dg.ID, rd.DSP.CenterHz)
			if !hasClip && hasDS && dsCopy.hasClip {
				clipPct, hasClip = dsCopy.clipEMA*100, true
			}
			cnt := counters(dg.ID)
			ov := cnt.Overloads.Load()
			var curGainTxt string
			if g := gains.forDev(dg.ID); g != nil {
				g.mu.Lock()
				if g.cur >= 0 {
					curGainTxt = fmt.Sprintf("%.1f dB", float64(g.cur)/10)
				} else {
					curGainTxt = "auto"
				}
				g.mu.Unlock()
			} else if assign.GainDB != nil {
				curGainTxt = fmt.Sprintf("%.1f dB", *assign.GainDB)
			} else {
				curGainTxt = "auto"
			}
			var adcChk DiagCheck
			adcChk.ID = "adc_headroom"
			adcChk.Name = "ADC headroom & gain"
			if hasClip {
				adcChk.Value = fmt.Sprintf("%.2f%% clip @ %s", clipPct, curGainTxt)
			} else {
				adcChk.Value = curGainTxt
			}
			switch {
			case hasClip && clipPct > 2.0:
				adcChk.Status = "bad"
				adcChk.Detail = fmt.Sprintf("ADC clipping at %.2f%% (overloads: %d, current gain %s); strong nearby TX saturating 8-bit ADC.", clipPct, ov, curGainTxt)
				adcChk.Action = "Lower manual gain or check nearby transmitter overload."
			case (hasClip && clipPct > 0.2) || ov > 5:
				adcChk.Status = "warn"
				adcChk.Detail = fmt.Sprintf("Moderate clipping %.2f%% (%d overload episodes, gain %s).", clipPct, ov, curGainTxt)
				adcChk.Action = "Adaptive gain backs down automatically; lower base gain if overload persists."
			default:
				adcChk.Status = "ok"
				adcChk.Detail = fmt.Sprintf("Clean 8-bit ADC headroom (clipping %.3f%%, gain %s, overloads %d).", clipPct, curGainTxt, ov)
			}
			rd.Checks = append(rd.Checks, adcChk)

			// Check 3: PPM drift
			rd.Checks = append(rd.Checks, evalPPMDrift(rd.ConfiguredPPM, ppmOffsets))

			// Check 4: DC spike & I/Q compensation
			var iqChk DiagCheck
			iqChk.ID = "iq_dc"
			iqChk.Name = "DC spike & I/Q balance"
			dcTxt := "—"
			if rd.DSP.DCSpikeDB != nil {
				dcTxt = fmt.Sprintf("DC %.1f dB", *rd.DSP.DCSpikeDB)
			}
			iqc := rd.DSP.IQCorr
			if hasDS && iqc.Blocks > 0 {
				iqChk.Value = fmt.Sprintf("%s · imb %.2f dB/%.1f°", dcTxt, iqc.GainImbDB, iqc.PhaseImbDeg)
				if rd.DSP.DCSpikeDB != nil && *rd.DSP.DCSpikeDB > 10.0 {
					iqChk.Status = "warn"
					iqChk.Detail = fmt.Sprintf("Residual DC spike %.1f dB above floor even with DC compensator active.", *rd.DSP.DCSpikeDB)
					iqChk.Action = "Ensure tuned channels stay offset from DC center."
				} else {
					iqChk.Status = "ok"
					mode := "DC cancel only"
					if iqc.Active {
						mode = fmt.Sprintf("DC + I/Q orthogonalized (raw IRR %.1f dB)", iqc.EstImageRejBeforeDB)
					}
					iqChk.Detail = fmt.Sprintf("%s; post-correction %s, gain %.2f dB, phase %.2f°.", mode, dcTxt, iqc.GainImbDB, iqc.PhaseImbDeg)
				}
			} else {
				iqChk.Status = "info"
				iqChk.Value = dcTxt
				iqChk.Detail = "IQ corrector engages automatically on active voice/capture IQ streams."
			}
			rd.Checks = append(rd.Checks, iqChk)

			// Check 5: Impulsive RFI Noise Blanker
			var nbChk DiagCheck
			nbChk.ID = "impulse_noise"
			nbChk.Name = "Impulse RFI blanker"
			nb := rd.DSP.NoiseBlanker
			if nb.Samples > 0 {
				nbChk.Value = fmt.Sprintf("%.2f%% (%d spikes)", nb.RatePct, nb.Impulses)
				switch {
				case nb.RatePct > 1.0:
					nbChk.Status = "bad"
					nbChk.Detail = fmt.Sprintf("%.2f%% impulsive RFI blanked (%d spikes in %dk samples); severe switching PSU / ignition interference.", nb.RatePct, nb.Impulses, nb.Samples/1000)
					nbChk.Action = "Check coax shielding, USB ferrites, and nearby switching chargers/LED drivers."
				case nb.RatePct > 0.2:
					nbChk.Status = "warn"
					nbChk.Detail = fmt.Sprintf("%.2f%% impulsive RFI blanked (%d spikes in %dk samples).", nb.RatePct, nb.Impulses, nb.Samples/1000)
					nbChk.Action = "Add ferrite beads on coax and USB cable if impulse rate climbs."
				default:
					nbChk.Status = "ok"
					nbChk.Detail = fmt.Sprintf("Quiet impulse environment (%.3f%% blanked, %d spikes suppressed across %dk samples).", nb.RatePct, nb.Impulses, nb.Samples/1000)
				}
			} else {
				nbChk.Status = "info"
				nbChk.Value = "armed (6σ MAD)"
				nbChk.Detail = "Time-domain MAD impulse blanker armed for NFM/AM voice channels."
			}
			rd.Checks = append(rd.Checks, nbChk)

			// Check 6: Persistent narrowband spurs / ghosts / autolocks
			var spurChk DiagCheck
			spurChk.ID = "rfi_spurs"
			spurChk.Name = "Spurs, birdies & ghosts"
			spurs := rd.DSP.Spurs
			ghosts := cnt.Ghosts.Load()
			alocks := cnt.Autolocks.Load()
			spurChk.Value = fmt.Sprintf("%d spurs · %d ghosts", len(spurs), ghosts)
			switch {
			case len(spurs) >= 8:
				spurChk.Status = "bad"
				spurChk.Detail = fmt.Sprintf("%d persistent narrowband birdies detected; excluded from squelch floor.", len(spurs))
				spurChk.Action = "Inspect strongest birdies (USB clock / SMPS harmonics) and add USB shielding."
			case len(spurs) >= 3:
				spurChk.Status = "warn"
				spurChk.Detail = fmt.Sprintf("%d persistent birdies detected (strongest %.3f MHz at +%.1f dB); excluded from squelch floor.", len(spurs), float64(spurs[0].FreqHz)/1e6, spurs[0].ExcessDB)
			default:
				spurChk.Status = "ok"
				spurChk.Detail = fmt.Sprintf("%d persistent narrowband birdies, %d intermod/skirt ghosts blocked, %d autolocks.", len(spurs), ghosts, alocks)
			}
			rd.Checks = append(rd.Checks, spurChk)

			// Check 7: Reference beacon / watch health
			var refChk DiagCheck
			refChk.ID = "ref_beacon"
			refChk.Name = "Reference & activity"
			if latestNWR != nil {
				refChk.Value = fmt.Sprintf("NWR %.1f dB", latestNWR.SNRdB)
				switch {
				case latestNWR.SNRdB < 8.0:
					refChk.Status = "bad"
					refChk.Detail = fmt.Sprintf("NOAA Weather Radio %s (%.3f MHz) SNR dropped to %.1f dB (%s ago); VHF antenna or coax issue likely.", latestNWR.Name, float64(latestNWR.FreqHz)/1e6, latestNWR.SNRdB, time.Since(latestNWR.Start).Round(time.Minute))
					refChk.Action = "Check VHF/UHF antenna connection and NWR station reception."
				case latestNWR.SNRdB < 15.0:
					refChk.Status = "warn"
					refChk.Detail = fmt.Sprintf("NOAA Weather Radio %s (%.3f MHz) SNR %.1f dB is marginal.", latestNWR.Name, float64(latestNWR.FreqHz)/1e6, latestNWR.SNRdB)
				default:
					refChk.Status = "ok"
					refChk.Detail = fmt.Sprintf("NOAA Weather beacon %s (%.3f MHz) strong at +%.1f dB SNR.", latestNWR.Name, float64(latestNWR.FreqHz)/1e6, latestNWR.SNRdB)
				}
			} else if assign.Idle == "voice" {
				v := s.scan.voiceListFor(dg.ID)
				v.mu.Lock()
				nCh, nWin := len(v.chans), len(v.wins)
				v.mu.Unlock()
				locks := cnt.VoiceLocks.Load() + cnt.ToneLocks.Load()
				bursts := cnt.Bursts.Load()
				refChk.Value = fmt.Sprintf("%d ch / %d win · %d locks", nCh, nWin, locks)
				if nWin == 0 {
					refChk.Status = "warn"
					refChk.Detail = "Voice watch has 0 scheduled channel windows."
					refChk.Action = "Check Voice categories (FRS/GMRS/repeaters) in this radio's settings."
				} else {
					refChk.Status = "ok"
					refChk.Detail = fmt.Sprintf("Watching %d channels across %d polyphase windows (%d voice/tone locks, %d short bursts filtered).", nCh, nWin, locks, bursts)
				}
			} else {
				refChk.Status = "info"
				refChk.Value = duty
				refChk.Detail = fmt.Sprintf("Running %s task (%d recent hits in store).", duty, len(ppmOffsets))
			}
			rd.Checks = append(rd.Checks, refChk)

			// Check 8: USB link & power
			rd.Checks = append(rd.Checks, evalUSBPower(rd.USB, true, p95Retune))
		}

		// Score & worst check status
		score := 100
		worst := "ok"
		for _, c := range rd.Checks {
			switch c.Status {
			case "bad":
				score -= 35
				worst = "bad"
				addRec(label, c.Action)
			case "warn":
				score -= 15
				if worst != "bad" {
					worst = "warn"
				}
				addRec(label, c.Action)
			}
		}
		if score < 0 {
			score = 0
		}
		rd.Score = score
		rd.Health = worst
		radios = append(radios, rd)
	}

	// Include any configured/known dongles that are currently missing from the VM USB bus.
	for id, u := range usbByID {
		if seen[id] || u.Present {
			continue
		}
		usbChk := evalUSBPower(RadioUSBDiag{VMPort: u.VMPort, HostPort: u.HostPort, State: u.State, Attempts: u.Attempts}, false, 0)
		addRec(emptyDash(u.Label), usbChk.Action)
		radios = append(radios, RadioDiag{
			Device:  id,
			Label:   emptyDash(u.Label),
			Index:   -1,
			Serial:  id,
			Present: false,
			Duty:    "missing",
			Health:  "bad",
			Score:   0,
			USB:     RadioUSBDiag{VMPort: u.VMPort, HostPort: u.HostPort, State: u.State, Attempts: u.Attempts},
			Checks:  []DiagCheck{usbChk},
		})
	}

	sort.Slice(radios, func(i, j int) bool {
		if radios[i].Present != radios[j].Present {
			return radios[i].Present
		}
		if radios[i].Index != radios[j].Index {
			return radios[i].Index < radios[j].Index
		}
		return radios[i].Device < radios[j].Device
	})

	warns, fails, sumScore := 0, 0, 0
	overall := "ok"
	for _, r := range radios {
		sumScore += r.Score
		for _, c := range r.Checks {
			if c.Status == "warn" {
				warns++
			} else if c.Status == "bad" {
				fails++
			}
		}
		if r.Health == "bad" {
			overall = "bad"
		} else if r.Health == "warn" && overall != "bad" {
			overall = "warn"
		}
	}
	avgScore := 100
	if len(radios) > 0 {
		avgScore = sumScore / len(radios)
	}

	return map[string]any{
		"generated_at": time.Now().UTC(),
		"station": map[string]any{
			"overall_health":  overall,
			"avg_score":       avgScore,
			"radios":          len(radios),
			"warnings":        warns,
			"failures":        fails,
			"recommendations": recs,
			"dsp": map[string]any{
				"iq_corr_enabled":       envBool("DSP_IQ_CORR", true),
				"noise_blanker_enabled": envBool("DSP_NOISE_BLANKER", true),
				"spur_tracker_enabled":  true,
			},
		},
		"radios": radios,
	}
}
