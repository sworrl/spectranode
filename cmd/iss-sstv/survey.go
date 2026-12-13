package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Spectrum surveys: rtl_power sweeps on this service's dongle, saved so
// antenna positions can be compared ("inside" vs "window"). A survey never
// overlaps a pass: it refuses to start when the next recording would begin
// before it ends, and the dongle is held by sdr so the two never collide.

// Survey is one sweep session. Freqs are bin centres; Mean and Max are
// dB (rtl_power's uncalibrated dBFS-like power) averaged / peak-held over
// every sweep in the session.
type Survey struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	Started  time.Time `json:"started"`
	Seconds  int       `json:"seconds"`
	Gain     string    `json:"gain"`
	StartHz  int64     `json:"start_hz"`
	StopHz   int64     `json:"stop_hz"`
	StepHz   int64     `json:"step_hz"`
	Sweeps   int       `json:"sweeps"`
	Error    string    `json:"error,omitempty"`
	Finished bool      `json:"finished"`
	Freqs    []int64   `json:"freqs,omitempty"`
	Mean     []float64 `json:"mean,omitempty"`
	Max      []float64 `json:"max,omitempty"`
}

type surveyReq struct {
	Label   string
	StartHz int64
	StopHz  int64
	StepHz  int64
	Seconds int
	Gain    string
}

var labelRe = regexp.MustCompile(`[^a-z0-9]+`)

func (s *service) surveyDir() string { return filepath.Join(s.cfg.DataDir, "surveys") }

// startSurvey validates the request and runs it in the background.
func (s *service) startSurvey(ctx context.Context, r surveyReq) (*Survey, error) {
	switch {
	case r.StartHz < 24e6 || r.StopHz > 1766e6 || r.StopHz <= r.StartHz:
		return nil, errors.New("range must be within 24–1766 MHz")
	case r.StepHz < 1000 || r.StepHz > 1e6:
		return nil, errors.New("step must be 1 kHz–1 MHz")
	case r.Seconds < 10 || r.Seconds > 600:
		return nil, errors.New("duration must be 10–600 s")
	}
	if p := s.nextScheduled(); p != nil {
		if until := time.Until(p.AOS.Add(-s.cfg.PreRoll)); until < time.Duration(r.Seconds+60)*time.Second {
			return nil, fmt.Errorf("%s pass recording starts in %s; survey after it", p.Name, until.Round(time.Second))
		}
	}
	if s.rtl().Device == "" {
		return nil, errors.New("no dongle has the satellite passes task enabled")
	}
	if !s.sdr.TryLock() {
		return nil, errors.New("the dongle is busy (recording or another survey)")
	}
	slug := strings.Trim(labelRe.ReplaceAllString(strings.ToLower(r.Label), "-"), "-")
	if slug == "" {
		slug = "survey"
	}
	sv := &Survey{
		ID:      time.Now().UTC().Format("20060102T150405Z") + "-" + slug,
		Label:   r.Label,
		Started: time.Now(),
		Seconds: r.Seconds,
		Gain:    r.Gain,
		StartHz: r.StartHz,
		StopHz:  r.StopHz,
		StepHz:  r.StepHz,
	}
	s.mu.Lock()
	s.survey = sv
	s.mu.Unlock()
	go func() {
		defer s.sdr.Unlock()
		err := s.runSurvey(ctx, sv)
		s.mu.Lock()
		sv.Finished = true
		if err != nil {
			sv.Error = err.Error()
		}
		s.mu.Unlock()
		if err != nil {
			s.log.Error("survey failed", "id", sv.ID, "err", err)
			return
		}
		s.log.Info("survey saved", "id", sv.ID, "sweeps", sv.Sweeps, "bins", len(sv.Freqs))
	}()
	return sv, nil
}

func (s *service) runSurvey(ctx context.Context, sv *Survey) error {
	args := []string{
		"-d", s.rtl().Device,
		"-f", fmt.Sprintf("%d:%d:%d", sv.StartHz, sv.StopHz, sv.StepHz),
		"-i", "10",
		"-e", strconv.Itoa(sv.Seconds),
		"-c", "0.2", // drop the roll-off at each hop's edges
		"-p", strconv.Itoa(s.rtl().PPM),
	}
	if sv.Gain != "" && sv.Gain != "auto" {
		args = append(args, "-g", sv.Gain)
	}
	args = append(args, "-")
	cctx, cancel := context.WithTimeout(ctx, time.Duration(sv.Seconds+120)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "rtl_power", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, _ := cmd.StderrPipe()
	s.log.Info("survey starting", "id", sv.ID, "args", strings.Join(args, " "))
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start rtl_power: %w", err)
	}
	var tail []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			s.log.Debug("rtl_power", "msg", sc.Text())
			// Keep rtl_power's complaints, not its setup chatter.
			if l := strings.ToLower(sc.Text()); strings.Contains(l, "fail") || strings.Contains(l, "no supported") || strings.Contains(l, "error") {
				if tail = append(tail, sc.Text()); len(tail) > 3 {
					tail = tail[1:]
				}
			}
		}
	}()
	agg, perr := parseRTLPower(stdout, sv.StepHz)
	<-done
	werr := cmd.Wait()
	if perr != nil {
		return perr
	}
	if len(agg.freqs) == 0 {
		return fmt.Errorf("rtl_power produced no data (%v): %s", werr, strings.Join(tail, " | "))
	}
	s.mu.Lock()
	sv.Freqs, sv.Mean, sv.Max, sv.Sweeps = agg.freqs, agg.mean, agg.max, agg.sweeps
	s.mu.Unlock()
	if err := os.MkdirAll(s.surveyDir(), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(sv)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.surveyDir(), sv.ID+".json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.surveyDir(), sv.ID+".json"))
}

type powerAgg struct {
	freqs     []int64
	mean, max []float64
	sweeps    int
}

// parseRTLPower reads rtl_power CSV ("date, time, hz_low, hz_high,
// hz_step, samples, dB, dB, ...") and averages / peak-holds each bin
// across sweeps. Bins are keyed to the requested step so hops line up.
func parseRTLPower(r io.Reader, step int64) (powerAgg, error) {
	type acc struct {
		sum, max float64
		n        int
	}
	bins := map[int64]*acc{}
	lowest := map[int64]int{} // hz_low → times seen, to count sweeps
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		f := strings.Split(sc.Text(), ",")
		if len(f) < 7 {
			continue
		}
		low, err1 := strconv.ParseFloat(strings.TrimSpace(f[2]), 64)
		st, err2 := strconv.ParseFloat(strings.TrimSpace(f[4]), 64)
		if err1 != nil || err2 != nil || st <= 0 {
			continue
		}
		lowest[int64(low)]++
		for i, v := range f[6:] {
			db, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || math.IsNaN(db) || math.IsInf(db, 0) {
				continue
			}
			centre := low + (float64(i)+0.5)*st
			key := int64(math.Floor(centre / float64(step)))
			a := bins[key]
			if a == nil {
				a = &acc{max: math.Inf(-1)}
				bins[key] = a
			}
			a.sum += db
			a.n++
			a.max = math.Max(a.max, db)
		}
	}
	if err := sc.Err(); err != nil {
		return powerAgg{}, err
	}
	keys := make([]int64, 0, len(bins))
	for k := range bins {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	var out powerAgg
	round := func(v float64) float64 { return math.Round(v*10) / 10 }
	for _, k := range keys {
		a := bins[k]
		out.freqs = append(out.freqs, k*step+step/2)
		out.mean = append(out.mean, round(a.sum/float64(a.n)))
		out.max = append(out.max, round(a.max))
	}
	for _, n := range lowest {
		out.sweeps = max(out.sweeps, n)
	}
	return out, nil
}

// surveys lists saved surveys, newest first, without their bins.
func (s *service) surveys() ([]Survey, error) {
	files, err := filepath.Glob(filepath.Join(s.surveyDir(), "*.json"))
	if err != nil {
		return nil, err
	}
	out := []Survey{}
	for _, f := range files {
		sv, err := readSurvey(f)
		if err != nil {
			continue
		}
		sv.Freqs, sv.Mean, sv.Max = nil, nil, nil
		out = append(out, sv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out, nil
}

func readSurvey(path string) (Survey, error) {
	var sv Survey
	b, err := os.ReadFile(path)
	if err != nil {
		return sv, err
	}
	return sv, json.Unmarshal(b, &sv)
}

// currentSurvey returns the running or last survey's progress, without bins.
func (s *service) currentSurvey() *Survey {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.survey == nil {
		return nil
	}
	c := *s.survey
	c.Freqs, c.Mean, c.Max = nil, nil, nil
	return &c
}

// nextScheduled is the next pass the recorder will take, any satellite.
func (s *service) nextScheduled() *Planned {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.schedule {
		if s.schedule[i].Status == "scheduled" && s.schedule[i].LOS.After(time.Now()) {
			p := s.schedule[i]
			return &p
		}
	}
	return nil
}
