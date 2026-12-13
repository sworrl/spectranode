package main

// Voice watch: a dongle with the "voice" idle task hops its own channel
// list, not the scanner's: FRS and GMRS, plus the ham repeaters the terrain
// model says this station can hear (the hub's /api/repeaters/near with
// reach, see internal/reach), and records and transcribes every
// transmission whether or not the user's scanner is running. The repeater
// list is refreshed hourly and cached on disk so it keeps working offline.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/freqdb"
	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

// voiceRepeater is the part of /api/repeaters/near the watch needs.
type voiceRepeater struct {
	ID       string   `json:"id"`
	Call     string   `json:"call"`
	OutputHz int64    `json:"output_hz"`
	Analog   bool     `json:"analog"`
	Modes    []string `json:"modes"`
	Status   string   `json:"status"`
	City     string   `json:"city"`
	Reach    *struct {
		Hear    string  `json:"hear"`
		Verdict string  `json:"verdict"`
		DistKm  float64 `json:"dist_km"`
	} `json:"reach"`
}

type voiceList struct {
	mu        sync.Mutex
	chans     []channel
	wins      []window
	built     time.Time
	key       string // the assignment rules it was built for
	kinds     []string
	repeaters int
	digital   int // reachable repeaters left out because they're digital-only
	err       string
}

// voiceListFor is one dongle's list (two radios may watch different things).
func (e *engine) voiceListFor(dev string) *voiceList {
	e.voiceMu.Lock()
	defer e.voiceMu.Unlock()
	if e.voices == nil {
		e.voices = map[string]*voiceList{}
	}
	v := e.voices[dev]
	if v == nil {
		v = &voiceList{}
		e.voices[dev] = v
	}
	return v
}

func voiceKey(a Assignment) string {
	return strings.Join(a.voiceWatch(), ",") + "|" + strings.Join(a.Deny, ",")
}

// voiceChannels is the dongle's list, rebuilt hourly or when its rules
// (what it watches, what it must never tune) change.
func (e *engine) voiceChannels(a Assignment) ([]channel, []window) {
	v := e.voiceListFor(a.Device)
	v.mu.Lock()
	stale := time.Since(v.built) > time.Hour || v.key != voiceKey(a)
	chans, wins := v.chans, v.wins
	v.mu.Unlock()
	if stale || len(wins) == 0 {
		e.buildVoice(a)
		v.mu.Lock()
		chans, wins = v.chans, v.wins
		v.mu.Unlock()
	}
	return chans, wins
}

func (e *engine) buildVoice(a Assignment) {
	lat, lon := e.s.position()
	hw := freqdb.R820T
	kinds := a.voiceWatch()
	var chans []channel
	seen := map[int64]bool{}
	var cats []string
	wantRep := false
	for _, k := range kinds {
		if k == "repeaters" {
			wantRep = true
			continue
		}
		if c := voiceKindCat[k]; c != "" && !a.denies(c) {
			cats = append(cats, c)
		}
	}
	if len(cats) > 0 {
		for _, h := range e.s.db.Search(freqdb.Query{Lat: lat, Lon: lon, RadiusKm: 100, Categories: cats, Receivable: &hw}) {
			if seen[h.FreqHz] || a.denies(h.Category) || (h.Mode != "NFM" && h.Mode != "FM" && h.Mode != "") {
				continue // digital-only, AM/SSB or a denied category: not for this watch
			}
			seen[h.FreqHz] = true
			chans = append(chans, channel{FreqHz: h.FreqHz, BW: 12_500, Mode: "NFM", Category: h.Category, Name: h.Name, SignalID: h.ID})
		}
	}
	var reps []voiceRepeater
	var digital int
	var err error
	if wantRep && !a.denies(freqdb.CatHamRepeater) {
		reps, digital, err = e.reachableRepeaters(lat, lon)
	}
	for _, r := range reps {
		if seen[r.OutputHz] {
			continue
		}
		seen[r.OutputHz] = true
		name := r.Call
		if r.City != "" {
			name += " " + r.City
		}
		chans = append(chans, channel{FreqHz: r.OutputHz, BW: 12_500, Mode: "NFM", Category: freqdb.CatHamRepeater,
			Name: name, SignalID: "repeater:" + r.ID, DistKm: r.Reach.DistKm})
	}
	sort.Slice(chans, func(i, j int) bool { return chans[i].FreqHz < chans[j].FreqHz })
	wins := makeWindows(chans, float64(e.s.cfg.Rate))
	v := e.voiceListFor(a.Device)
	v.mu.Lock()
	v.chans, v.wins, v.built, v.repeaters, v.digital = chans, wins, time.Now(), len(reps), digital
	v.key, v.kinds = voiceKey(a), kinds
	v.err = ""
	if err != nil {
		v.err = err.Error()
	}
	v.mu.Unlock()
	e.s.log.Info("voice watch list", "device", a.Device, "watch", kinds, "deny", a.Deny, "channels", len(chans), "windows", len(wins), "repeaters", len(reps), "digital_skipped", digital, "err", err)
}

// reachableRepeaters asks the hub which analog repeaters this station can
// hear (reach "likely" or "marginal" on the listening side), falling back
// to the last list it saved.
func (e *engine) reachableRepeaters(lat, lon float64) ([]voiceRepeater, int, error) {
	cache := filepath.Join(e.s.cfg.DataDir, "scanner", "voice-repeaters.json")
	var all []voiceRepeater
	err := func() error {
		if e.s.cfg.TripURL == "" {
			return errors.New("TRIP_URL not set (the hub's console)")
		}
		u := fmt.Sprintf("%s/api/repeaters/near?lat=%.5f&lon=%.5f&radius_km=120&reach=1&limit=1000", e.s.cfg.TripURL, lat, lon)
		if _, err := url.Parse(u); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("repeaters: %s", res.Status)
		}
		var page struct {
			Results []voiceRepeater `json:"results"`
		}
		if err := json.NewDecoder(res.Body).Decode(&page); err != nil {
			return err
		}
		all = page.Results
		if b, err := json.Marshal(all); err == nil {
			_ = writeFileAtomic(cache, b)
		}
		return nil
	}()
	if err != nil {
		if b, rerr := os.ReadFile(cache); rerr == nil && json.Unmarshal(b, &all) == nil {
			err = fmt.Errorf("%v (using the saved list)", err)
		}
	}
	hw := freqdb.R820T
	var out []voiceRepeater
	digital := 0
	for _, r := range all {
		if r.Reach == nil || (r.Reach.Hear != "likely" && r.Reach.Hear != "marginal") || r.Status == "off-air" || !hw.Receivable(r.OutputHz) {
			continue
		}
		if !r.Analog {
			digital++
			continue
		}
		out = append(out, r)
	}
	return out, digital, err
}

// voiceLoop hops the voice list on a leased dongle until the lease is
// revoked or the task changes, recording and transcribing every hit.
func (e *engine) voiceLoop(ctx context.Context, lease *sdrpool.Lease) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-lease.Revoked():
			cancel()
		case <-ctx.Done():
		}
	}()
	dev := lease.Dev.ID
	return e.withTCP(ctx, lease, func(conn *rtltcp.Conn) error {
		if envBool("VOICE_CHANNELIZE", true) {
			return e.voiceChannelized(ctx, lease, conn)
		}
		rate := e.s.cfg.Rate
		var hops int64
		t0 := time.Now()
		for i := 0; ctx.Err() == nil; i++ {
			chans, wins := e.voiceChannels(e.s.tasks.get(lease.Dev))
			if len(wins) == 0 {
				e.setDuty(dev, "voice", "no channels to watch yet")
				select {
				case <-ctx.Done():
				case <-time.After(30 * time.Second):
				}
				continue
			}
			e.setDuty(dev, "voice", e.voiceReason(dev))
			w := wins[i%len(wins)]
			spec, err := e.measure(conn, w.Center)
			if err != nil {
				return err
			}
			e.s.spec.tap(dev, "voice", w.Center, float64(rate), spec)
			if hops++; hops%20 == 0 {
				r := float64(hops) / time.Since(t0).Seconds()
				e.setWorker(dev, func(ws *workerState) { ws.State, ws.Hops, ws.HopRate, ws.FreqHz = "hopping", hops, r, w.Center })
			}
			floor := noiseFloor(spec.Linear())
			e.mu.Lock()
			sq := e.squelchDB
			best, bestSNR := -1, sq
			now := time.Now()
			for _, k := range w.Chans {
				c := chans[k]
				if e.lockouts[c.FreqHz] || e.capturing[c.FreqHz] != "" || now.Before(e.cooldown[c.FreqHz]) {
					continue
				}
				if snr := channelSNR(spec.Linear(), floor, w.Center, float64(rate), c); snr >= bestSNR {
					best, bestSNR = k, snr
				}
			}
			if best >= 0 {
				e.capturing[chans[best].FreqHz] = dev
			}
			e.mu.Unlock()
			if best < 0 {
				continue
			}
			err = e.listen(ctx, lease, conn, chans[best], bestSNR, listenOpts{source: "voice", forceRec: true, transcribe: true})
			e.mu.Lock()
			delete(e.capturing, chans[best].FreqHz)
			e.mu.Unlock()
			if err != nil {
				return err
			}
			if err := setup(conn, rate, e.s.gainFor(lease.Dev), e.s.ppmFor(lease.Dev)); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
}

// voiceChannelized is the channelized voice watch: the FRS/GMRS window(s) get
// every other visit and watch all their channels at once; the repeater
// windows take turns in between (a busy one gets a longer stay), and any
// window stays put while a channel in it is open.
func (e *engine) voiceChannelized(ctx context.Context, lease *sdrpool.Lease, conn *rtltcp.Conn) error {
	dev := lease.Dev.ID
	var sched *voiceSchedule
	var built time.Time
	visits := 0
	for ctx.Err() == nil {
		chans, wins := e.voiceChannels(e.s.tasks.get(lease.Dev))
		if len(wins) == 0 {
			e.setDuty(dev, "voice", "no channels to watch yet")
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
			continue
		}
		vl := e.voiceListFor(dev)
		vl.mu.Lock()
		vb := vl.built
		vl.mu.Unlock()
		if sched == nil || !vb.Equal(built) {
			sched, built = newVoiceSchedule(wins, chans), vb
			voiceScheds.mu.Lock()
			voiceScheds.m[dev] = sched
			voiceScheds.mu.Unlock()
		}
		i, dwell := sched.next()
		w := wins[i]
		e.setDuty(dev, "voice", e.voiceReason(dev))
		e.setWorker(dev, func(ws *workerState) { ws.State, ws.FreqHz, ws.Channel, ws.SNR = "watching", w.Center, nil, 0 })
		n, err := e.watchWindow(ctx, lease, conn, w, chans, watchOpts{
			listenOpts: listenOpts{source: "voice", forceRec: true, transcribe: true},
			dwell:      dwell, untilQ: true})
		sched.leave(i, n)
		if err != nil {
			return err
		}
		if visits++; visits%10 == 0 {
			e.setWorker(dev, func(ws *workerState) { ws.Hops = int64(visits) })
		}
	}
	return ctx.Err()
}

func (e *engine) voiceReason(dev string) string {
	v := e.voiceListFor(dev)
	v.mu.Lock()
	defer v.mu.Unlock()
	mode := "hopping"
	if envBool("VOICE_CHANNELIZE", true) {
		mode = fmt.Sprintf("channelized, %d windows", len(v.wins))
	}
	s := fmt.Sprintf("watching %d channels (%s): %s, %d reachable repeaters", len(v.chans), mode, strings.Join(v.kinds, " "), v.repeaters)
	if v.digital > 0 {
		s += fmt.Sprintf(" (%d digital-only skipped)", v.digital)
	}
	if v.err != "" {
		s += "; " + v.err
	}
	return s
}
