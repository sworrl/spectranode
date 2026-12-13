package main

// IQ snapshots: record a few seconds of raw dongle IQ (rtl_sdr u8 format)
// through the scanner's own lease system, so the DSP can be measured on
// real captures without anyone grabbing a dongle behind the scanner's back.
//
//	POST /api/scanner/iqsnap {"device":"VOICERX","freq_hz":462637500,"rate":2400000,"seconds":5}
//	GET  /api/scanner/iqsnap            list
//	GET  /api/scanner/iqsnap/{file}     download
//
// The dongle is reserved for the snapshot (refused when a pass is due);
// the radio's lock and deny list apply (radiorules.go); files are pruned to
// the newest 20.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

var iqsnapRe = regexp.MustCompile(`^[0-9TZ]+-[0-9]+-[0-9]+\.cu8$`)

func iqDir(s *service) string { return filepath.Join(s.cfg.DataDir, "scanner", "iq") }

func (s *service) iqSnap(ctx context.Context, dev string, freq int64, rate int, secs float64) (string, error) {
	if freq < 24_000_000 || freq > 1_766_000_000 {
		return "", errors.New("freq_hz must be 24 to 1766 MHz")
	}
	if rate < 250_000 || rate > 2_400_000 {
		return "", errors.New("rate must be 250000 to 2400000")
	}
	if secs <= 0 || secs > 30 {
		return "", errors.New("seconds must be 0 to 30")
	}
	if err := s.mayBorrow(dev, s.categoryOf(freq), "an IQ snapshot"); err != nil {
		return "", err
	}
	if d, ok := s.pool.Find(dev); ok && s.tasks.get(d).Passes {
		return "", fmt.Errorf("%s is the satellite radio; snapshots never use it", dev)
	}
	if nb := s.guard.NextBlock(time.Now()); !nb.IsZero() && time.Until(nb) < time.Duration(secs+30)*time.Second {
		return "", errors.New("a satellite pass is due; try after it")
	}
	// A short reservation keeps the dongle's own worker from taking it
	// straight back when its task lets go (the pass guard does the same).
	d, _ := s.pool.Find(dev)
	s.pool.Reserve(d.ID, time.Now().Add(time.Duration(secs)*time.Second+20*time.Second), "iq snapshot")
	defer s.pool.Unreserve(d.ID)
	actx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	lease, err := s.pool.AcquireWait(actx, "iqsnap", sdrpool.PrioExternal, dev)
	if err != nil {
		return "", fmt.Errorf("couldn't get %s: %w", dev, err)
	}
	defer lease.Release()
	if err := os.MkdirAll(iqDir(s), 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%d-%d.cu8", time.Now().UTC().Format("20060102T150405Z"), freq, rate)
	path := filepath.Join(iqDir(s), name)
	snap := func(conn *rtltcp.Conn) error {
		a := s.tasks.get(lease.Dev)
		if err := setup(conn, rate, s.tasks.gainTenths(a), s.tasks.ppm(a)); err != nil {
			return err
		}
		if err := conn.SetFreq(freq); err != nil {
			return err
		}
		if err := conn.Discard(s.scan.settleBytes(rate)); err != nil {
			return err
		}
		buf := make([]byte, int(secs*float64(rate))*2)
		if err := conn.Read(buf); err != nil {
			return err
		}
		return os.WriteFile(path, buf, 0o644)
	}
	// The lease is ours, but the task that had the dongle may still be
	// shutting its decoder down. Starting rtl_tcp while rtl_433 still holds
	// the USB device is what wedged a dongle once; wait until no rtl_*
	// process names this serial.
	if err := waitDeviceFree(ctx, lease.Dev.Serial, 15*time.Second); err != nil {
		return "", err
	}
	err = s.scan.withTCP(ctx, lease, snap)
	s.scan.tcp.Stop(lease.Dev.ID)
	if err != nil {
		os.Remove(path)
		return "", err
	}
	es, _ := os.ReadDir(iqDir(s))
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, n := range names[:max(0, len(names)-20)] {
		os.Remove(filepath.Join(iqDir(s), n))
	}
	s.log.Info("iq snapshot", "device", dev, "freq_mhz", float64(freq)/1e6, "rate", rate, "seconds", secs, "file", name)
	return name, nil
}

func (s *service) registerIQSnap(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/scanner/iqsnap", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Device  string  `json:"device"`
			FreqHz  int64   `json:"freq_hz"`
			Rate    int     `json:"rate"`
			Seconds float64 `json:"seconds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpErr(w, http.StatusBadRequest, err)
			return
		}
		if req.Rate == 0 {
			req.Rate = s.cfg.Rate
		}
		name, err := s.iqSnap(r.Context(), req.Device, req.FreqHz, req.Rate, req.Seconds)
		if err != nil {
			httpErr(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, map[string]any{"file": name, "url": "api/scanner/iqsnap/" + name})
	})
	mux.HandleFunc("GET /api/scanner/iqsnap", func(w http.ResponseWriter, _ *http.Request) {
		es, _ := os.ReadDir(iqDir(s))
		out := []string{}
		for _, e := range es {
			if strings.HasSuffix(e.Name(), ".cu8") {
				out = append(out, e.Name())
			}
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/scanner/iqsnap/{file}", func(w http.ResponseWriter, r *http.Request) {
		f := r.PathValue("file")
		if !iqsnapRe.MatchString(f) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, filepath.Join(iqDir(s), f))
	})
}

// waitDeviceFree waits until no rtl_* / readsb / dump978 process in this
// container has the serial on its command line.
func waitDeviceFree(ctx context.Context, serial string, max time.Duration) error {
	if serial == "" {
		return errors.New("dongle has no serial; refusing to guess which process holds it")
	}
	deadline := time.Now().Add(max)
	for {
		busy := ""
		ps, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		for _, p := range ps {
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
			if len(args) == 0 {
				continue
			}
			name := filepath.Base(args[0])
			if !strings.HasPrefix(name, "rtl") && name != "readsb" && name != "dump978-fa" {
				continue
			}
			for _, a := range args[1:] {
				if a == serial || a == ":"+serial {
					busy = name
				}
			}
		}
		if busy == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s still holds %s", busy, serial)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
