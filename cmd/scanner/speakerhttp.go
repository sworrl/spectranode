package main

// Speaker API, for the console on the local network only. Every route
// checks that the request and every proxy hop it came through are on a
// private, loopback or link-local address, so a public reverse proxy in
// front of the console can't hand speaker data (profiles, voice and radio
// fingerprints, labels, pictures) to the internet. None of it is ever
// published on MQTT or included in an export.
//
//	GET    /api/scanner/speakers                  speakers and worker status
//	GET    /api/scanner/speakers/queue            turns waiting for the owner
//	GET    /api/scanner/speakers/hits?ids=a,b     speaker chips for hits
//	GET    /api/scanner/speakers/conv/{conv}      who spoke when in a conversation
//	GET    /api/scanner/speakers/p/{id}           one speaker in full
//	POST   /api/scanner/speakers/p/{id}           {label, kind, notes}
//	POST   /api/scanner/speakers/p/{id}/merge     {into}
//	GET    /api/scanner/speakers/p/{id}/picture
//	PUT    /api/scanner/speakers/p/{id}/picture   image/webp|jpeg|png|avif body, ≤ 256 KB
//	DELETE /api/scanner/speakers/p/{id}/picture
//	POST   /api/scanner/speakers/assign           {keys, to: id|new|unknown|notvoice} → {undo}
//	POST   /api/scanner/speakers/reject           {key, speaker} ("that's not them") → {undo}
//	POST   /api/scanner/speakers/undo             {token}
//	POST   /api/scanner/speakers/reprocess        {mode: recluster|rescan}
//	GET    /api/scanner/speakers/self             the owner's radio setups (hints)
//	PUT    /api/scanner/speakers/self             {radios, hits}

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/voiceid"
)

// lanOnly refuses requests from, or forwarded for, a public address.
func lanOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		addrs := []string{r.RemoteAddr}
		for _, v := range r.Header.Values("X-Forwarded-For") {
			addrs = append(addrs, strings.Split(v, ",")...)
		}
		addrs = append(addrs, r.Header.Values("X-Real-Ip")...)
		for _, a := range addrs {
			a = strings.TrimSpace(a)
			if host, _, err := net.SplitHostPort(a); err == nil {
				a = host
			}
			ip := net.ParseIP(strings.Trim(a, "[]"))
			if ip == nil || !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
				httpErr(w, http.StatusForbidden, errors.New("speaker data is only served on the local network"))
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		h(w, r)
	}
}

func (s *service) registerSpeakers(mux *http.ServeMux) {
	sp := s.spk
	if sp == nil {
		return
	}
	mux.HandleFunc("GET /api/scanner/speakers", lanOnly(sp.handleList))
	mux.HandleFunc("GET /api/scanner/speakers/queue", lanOnly(sp.handleQueue))
	mux.HandleFunc("GET /api/scanner/speakers/hits", lanOnly(sp.handleHits))
	mux.HandleFunc("GET /api/scanner/speakers/conv/{conv}", lanOnly(sp.handleConv))
	mux.HandleFunc("GET /api/scanner/speakers/p/{id}", lanOnly(sp.handleDetail))
	mux.HandleFunc("POST /api/scanner/speakers/p/{id}", lanOnly(sp.handleEdit))
	mux.HandleFunc("POST /api/scanner/speakers/p/{id}/merge", lanOnly(sp.handleMerge))
	mux.HandleFunc("GET /api/scanner/speakers/p/{id}/picture", lanOnly(sp.handlePicGet))
	mux.HandleFunc("PUT /api/scanner/speakers/p/{id}/picture", lanOnly(sp.handlePicPut))
	mux.HandleFunc("DELETE /api/scanner/speakers/p/{id}/picture", lanOnly(sp.handlePicDel))
	mux.HandleFunc("POST /api/scanner/speakers/assign", lanOnly(sp.handleAssign))
	mux.HandleFunc("POST /api/scanner/speakers/reject", lanOnly(sp.handleReject))
	mux.HandleFunc("POST /api/scanner/speakers/undo", lanOnly(sp.handleUndo))
	mux.HandleFunc("POST /api/scanner/speakers/reprocess", lanOnly(sp.handleReprocess))
	mux.HandleFunc("GET /api/scanner/speakers/self", lanOnly(sp.handleSelfGet))
	mux.HandleFunc("PUT /api/scanner/speakers/self", lanOnly(sp.handleSelfPut))
}

func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v); err != nil {
		httpErr(w, http.StatusBadRequest, err)
		return false
	}
	return true
}

// ---------------------------------------------------------------- views

type spkBrief struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Kind    string  `json:"kind"`
	Picture string  `json:"picture,omitempty"`
	P       float64 `json:"p,omitempty"`
	Voice   float64 `json:"voice_lo,omitempty"`
	Radio   float64 `json:"radio_lo,omitempty"`
	Same    bool    `json:"same_radio,omitempty"`
}

func (sp *spkHub) briefLocked(id string) *spkBrief {
	p := sp.resolveLocked(id)
	if p == nil {
		return nil
	}
	b := &spkBrief{ID: p.ID, Name: p.name(), Kind: p.Kind}
	if p.Picture != "" {
		b.Picture = "api/scanner/speakers/p/" + p.ID + "/picture?v=" + itoa64(p.PicVer)
	}
	return b
}

func itoa64(v int64) string { return sprintf("%d", v) }

// resolveLocked follows merges to the speaker an id now belongs to.
func (sp *spkHub) resolveLocked(id string) *spkProfile {
	for i := 0; i < 20; i++ {
		p := sp.byID[id]
		if p == nil {
			return nil
		}
		if p.MergedInto == "" {
			return p
		}
		id = p.MergedInto
	}
	return nil
}

// suggLocked turns suggestions into briefs, following merges: a list
// made before two speakers were merged names the survivor once, at the
// best score. skip leaves one speaker out (a speaker isn't like itself).
func (sp *spkHub) suggLocked(s []spkSugg, skip ...string) []*spkBrief {
	out := []*spkBrief{}
	seen := map[string]bool{}
	for _, id := range skip {
		if p := sp.resolveLocked(id); p != nil {
			seen[p.ID] = true
		}
	}
	for _, g := range s {
		if b := sp.briefLocked(g.ID); b != nil && !seen[b.ID] {
			seen[b.ID] = true
			b.P, b.Voice, b.Radio, b.Same = g.P, g.Voice, g.Radio, g.SameRadio
			out = append(out, b)
		}
	}
	return out
}

type spkTurnView struct {
	Key       string      `json:"key"`
	Hit       string      `json:"hit"`
	Seg       int         `json:"seg"`
	Segs      int         `json:"segs"` // turns in this clip
	T0        float64     `json:"t0"`
	T1        float64     `json:"t1"`
	Start     time.Time   `json:"start"`
	DurationS float64     `json:"duration_s"`
	FreqHz    int64       `json:"freq_hz"`
	Name      string      `json:"name,omitempty"`
	Category  string      `json:"category,omitempty"`
	Conv      string      `json:"conv"`
	Text      string      `json:"transcript,omitempty"`
	Audio     string      `json:"audio,omitempty"`
	SpeechS   float64     `json:"speech_s"`
	Speaker   *spkBrief   `json:"speaker,omitempty"`
	By        string      `json:"by,omitempty"`
	P         float64     `json:"p,omitempty"`
	Voice     float64     `json:"voice_lo,omitempty"`
	RadioLO   float64     `json:"radio_lo,omitempty"`
	Sugg      []*spkBrief `json:"sugg,omitempty"`
	EchoOf    string      `json:"echo_of,omitempty"`
	NotVoice  bool        `json:"not_voice,omitempty"`
	Reviewed  bool        `json:"reviewed,omitempty"`
	Pending   bool        `json:"pending,omitempty"` // not grouped yet
	Print     radioPrint  `json:"radio"`
	F0        float64     `json:"f0_hz,omitempty"`
	Hint      string      `json:"self_hint,omitempty"`
	Call      *spkCall    `json:"call_hint,omitempty"` // the call sign they gave: a hint only (speakercalls.go)
}

func (sp *spkHub) hitMap() map[string]Hit {
	m := map[string]Hit{}
	for _, h := range sp.s.hits.list(0, time.Time{}) {
		m[h.ID] = h
	}
	return m
}

func (sp *spkHub) viewLocked(t *spkTurn, hits map[string]Hit, segs map[string]int) spkTurnView {
	v := spkTurnView{Key: t.Key, Hit: t.Hit, Seg: t.Seg, Segs: max(1, segs[t.Hit]), T0: t.T0, T1: t.T1, Start: t.Start, FreqHz: t.FreqHz, Conv: t.Conv,
		SpeechS: math.Round(t.speechS()*10) / 10, By: t.By, P: t.P, Voice: t.Voice, RadioLO: t.RadioLO, EchoOf: t.EchoOf,
		NotVoice: t.NotVoice, Reviewed: t.Reviewed, Pending: !t.Done, Print: t.Print, F0: t.Pros.F0Med, Hint: sp.selfHintLocked(t)}
	if h, ok := hits[t.Hit]; ok {
		v.Name, v.Category, v.Text, v.Audio, v.DurationS = h.Name, h.Category, h.Transcript, h.Audio, h.DurationS
		v.Call = callHintForTurn(t, h, v.Segs)
	}
	if t.Speaker != "" {
		v.Speaker = sp.briefLocked(t.Speaker)
	}
	v.Sugg = sp.suggLocked(t.Sugg)
	return v
}

func (sp *spkHub) segsLocked() map[string]int {
	m := map[string]int{}
	for _, t := range sp.st.Turns {
		m[t.Hit]++
	}
	return m
}

type spkSummary struct {
	spkBrief
	Label    string         `json:"label,omitempty"`
	Notes    string         `json:"notes,omitempty"`
	Turns    int            `json:"turns"`
	Convs    int            `json:"conversations"`
	SpeechS  float64        `json:"speech_s"`
	First    *time.Time     `json:"first_heard,omitempty"`
	Last     *time.Time     `json:"last_heard,omitempty"`
	Channels []spkChannel   `json:"channels"`
	Radios   []spkRadioView `json:"radios"`
	Hint     string         `json:"self_hint,omitempty"`
	Similar  []*spkBrief    `json:"similar,omitempty"`
	Created  time.Time      `json:"created"`
	Owner    int            `json:"owner_labels"` // turns the owner labelled
	Calls    []spkCall      `json:"call_hints,omitempty"` // call signs heard as theirs: hints only (speakercalls.go)
}

type spkChannel struct {
	FreqHz int64  `json:"freq_hz"`
	Name   string `json:"name,omitempty"`
	N      int    `json:"n"`
}

type spkRadioView struct {
	Tone   string    `json:"tone,omitempty"`
	PPM    *float64  `json:"ppm,omitempty"` // median
	DevRMS *float64  `json:"dev_rms_hz,omitempty"`
	TiltDB float64   `json:"tilt_db_oct"`
	N      int       `json:"n"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	Freqs  []int64   `json:"freqs"`
}

func medianPtr(v []float64) *float64 {
	if len(v) == 0 {
		return nil
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	m := math.Round(s[len(s)/2]*10) / 10
	return &m
}

func (sp *spkHub) summaryLocked(p *spkProfile, hits map[string]Hit) spkSummary {
	out := spkSummary{spkBrief: *sp.briefLocked(p.ID), Label: p.Label, Notes: p.Notes, Created: p.Created, Channels: []spkChannel{}, Radios: []spkRadioView{}}
	ch := map[int64]*spkChannel{}
	convs := map[string]bool{}
	type rkey struct {
		tone string
		ppm  int
	}
	rad := map[rkey]*spkRadioView{}
	ppms := map[rkey][]float64{}
	devs := map[rkey][]float64{}
	hint := ""
	for _, t := range sp.st.Turns {
		if t.Speaker != p.ID || t.NotVoice || t.EchoOf != "" {
			continue
		}
		out.Turns++
		if t.By == byOwner {
			out.Owner++
		}
		out.SpeechS += t.speechS()
		convs[t.Conv] = true
		st := t.Start
		if out.First == nil || st.Before(*out.First) {
			out.First = &st
		}
		if out.Last == nil || st.After(*out.Last) {
			l := st
			out.Last = &l
		}
		c := ch[t.FreqHz]
		if c == nil {
			c = &spkChannel{FreqHz: t.FreqHz}
			if h, ok := hits[t.Hit]; ok {
				c.Name = h.Name
			}
			ch[t.FreqHz] = c
		}
		c.N++
		k := rkey{tone: t.Print.Tone}
		if t.Print.PPM != nil {
			k.ppm = int(math.Round(*t.Print.PPM))
		}
		r := rad[k]
		if r == nil {
			r = &spkRadioView{Tone: k.tone, First: st, Last: st}
			rad[k] = r
		}
		r.N++
		if st.Before(r.First) {
			r.First = st
		}
		if st.After(r.Last) {
			r.Last = st
		}
		if !containsI64(r.Freqs, t.FreqHz) {
			r.Freqs = append(r.Freqs, t.FreqHz)
		}
		if t.Print.PPM != nil {
			ppms[k] = append(ppms[k], *t.Print.PPM)
		}
		if t.Print.DevRMS != nil {
			devs[k] = append(devs[k], *t.Print.DevRMS)
		}
		r.TiltDB += t.Print.TiltDB
		if hint == "" {
			hint = sp.selfHintLocked(t)
		}
	}
	out.SpeechS = math.Round(out.SpeechS*10) / 10
	out.Convs = len(convs)
	for _, c := range ch {
		out.Channels = append(out.Channels, *c)
	}
	sort.Slice(out.Channels, func(i, j int) bool { return out.Channels[i].N > out.Channels[j].N })
	for k, r := range rad {
		r.PPM, r.DevRMS = medianPtr(ppms[k]), medianPtr(devs[k])
		r.TiltDB = math.Round(r.TiltDB/float64(r.N)*10) / 10
		out.Radios = append(out.Radios, *r)
	}
	sort.Slice(out.Radios, func(i, j int) bool { return out.Radios[i].N > out.Radios[j].N })
	out.Calls = sp.callHintsLocked(p, hits)
	if p.Kind != kindMe {
		out.Hint = hint
	}
	out.Similar = sp.suggLocked(p.Similar, p.ID)
	return out
}

func containsI64(s []int64, v int64) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func (sp *spkHub) handleList(w http.ResponseWriter, r *http.Request) {
	hits := sp.hitMap()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	out := struct {
		Speakers []spkSummary   `json:"speakers"`
		Status   any            `json:"status"`
		Self     []spkSelfRadio `json:"self_radios"`
	}{Speakers: []spkSummary{}}
	for _, p := range sp.st.Profiles {
		if p.MergedInto == "" {
			out.Speakers = append(out.Speakers, sp.summaryLocked(p, hits))
		}
	}
	sort.SliceStable(out.Speakers, func(i, j int) bool {
		a, b := out.Speakers[i], out.Speakers[j]
		if (a.Kind == kindIgnore) != (b.Kind == kindIgnore) {
			return b.Kind == kindIgnore
		}
		if a.Last == nil || b.Last == nil {
			return a.Last != nil
		}
		return a.Last.After(*b.Last)
	})
	out.Status = sp.statusLocked()
	out.Self = append([]spkSelfRadio{}, sp.st.Self...)
	writeJSON(w, out)
}

func (sp *spkHub) statusLocked() map[string]any {
	queue, turns, unassigned := 0, 0, 0
	for _, t := range sp.st.Turns {
		if !usable(t) {
			continue
		}
		turns++
		if t.inQueue() {
			queue++
		}
		if t.Speaker == "" {
			unassigned++
		}
	}
	skipped := map[string]int{}
	for _, why := range sp.st.Done {
		if why != "" {
			skipped[why]++
		}
	}
	st := map[string]any{"turns": turns, "queue": queue, "unassigned": unassigned, "backlog": sp.backlog, "busy": sp.busy,
		"last_step": sp.lastStep, "error": sp.lastErr, "ubm": sp.st.UBM, "calibration": sp.st.Calib,
		"extract_ms_per_s": math.Round(sp.extractMs*10) / 10, "skipped": skipped, "local_only": true,
		"cohort": len(sp.cohortK)}
	if sp.st.UBM.K == 0 {
		st["waiting"] = "The background model needs about 30 s of speech from the voice watch before it can tell voices apart."
	}
	return st
}

func (sp *spkHub) handleQueue(w http.ResponseWriter, r *http.Request) {
	hits := sp.hitMap()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	segs := sp.segsLocked()
	out := []spkTurnView{}
	for i := len(sp.st.Turns) - 1; i >= 0 && len(out) < 100; i-- {
		if t := sp.st.Turns[i]; t.inQueue() {
			out = append(out, sp.viewLocked(t, hits, segs))
		}
	}
	writeJSON(w, map[string]any{"turns": out, "status": sp.statusLocked()})
}

func (sp *spkHub) handleHits(w http.ResponseWriter, r *http.Request) {
	ids := map[string]bool{}
	for _, id := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if id = strings.TrimSpace(id); id != "" && len(ids) < 500 {
			ids[id] = true
		}
	}
	type chip struct {
		Key     string    `json:"key"`
		Speaker *spkBrief `json:"speaker,omitempty"`
		By      string    `json:"by,omitempty"`
		P       float64   `json:"p,omitempty"`
		T0      float64   `json:"t0"`
		T1      float64   `json:"t1"`
		EchoOf  string    `json:"echo_of,omitempty"`
		Pending bool      `json:"pending,omitempty"`
		Conv    string    `json:"conv"`
	}
	out := map[string][]chip{}
	sp.mu.Lock()
	for _, t := range sp.st.Turns {
		if !ids[t.Hit] || t.NotVoice {
			continue
		}
		c := chip{Key: t.Key, By: t.By, P: t.P, T0: t.T0, T1: t.T1, EchoOf: t.EchoOf, Pending: !t.Done, Conv: t.Conv}
		if t.Speaker != "" {
			c.Speaker = sp.briefLocked(t.Speaker)
		}
		out[t.Hit] = append(out[t.Hit], c)
	}
	sp.mu.Unlock()
	writeJSON(w, out)
}

func (sp *spkHub) handleConv(w http.ResponseWriter, r *http.Request) {
	conv := r.PathValue("conv")
	all := sp.s.hits.list(0, time.Time{})
	hits := map[string]Hit{}
	var members []Hit
	for _, h := range all {
		hits[h.ID] = h
		c := h.Conv
		if c == "" {
			c = h.ID
		}
		if c == conv {
			members = append(members, h)
		}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	segs := sp.segsLocked()
	var turns []spkTurnView
	have := map[string]bool{}
	people := map[string]*spkBrief{}
	speech := map[string]float64{}
	unsure := 0
	for _, t := range sp.st.Turns {
		if t.Conv != conv {
			continue
		}
		have[t.Hit] = true
		v := sp.viewLocked(t, hits, segs)
		turns = append(turns, v)
		if !usable(t) {
			continue
		}
		if v.Speaker != nil {
			people[v.Speaker.ID] = v.Speaker
			speech[v.Speaker.ID] += t.speechS()
		} else {
			unsure++
		}
	}
	sort.Slice(turns, func(i, j int) bool {
		a, b := turns[i].Start.Add(dur(turns[i].T0)), turns[j].Start.Add(dur(turns[j].T0))
		return a.Before(b)
	})
	type other struct {
		Hit    string    `json:"hit"`
		Start  time.Time `json:"start"`
		Dur    float64   `json:"duration_s"`
		Why    string    `json:"why"`
		FreqHz int64     `json:"freq_hz"`
		Text   string    `json:"transcript,omitempty"`
		Audio  string    `json:"audio,omitempty"`
	}
	var rest []other
	for _, h := range members {
		if have[h.ID] {
			continue
		}
		why, done := sp.st.Done[h.ID]
		if !done {
			why = "not looked at yet"
		}
		rest = append(rest, other{h.ID, h.Start, h.DurationS, why, h.FreqHz, h.Transcript, h.Audio})
	}
	var ps []*spkBrief
	for _, b := range people {
		ps = append(ps, b)
	}
	sort.Slice(ps, func(i, j int) bool { return speech[ps[i].ID] > speech[ps[j].ID] })
	if turns == nil {
		turns = []spkTurnView{}
	}
	writeJSON(w, map[string]any{"conv": conv, "turns": turns, "speakers": ps, "distinct": len(people), "unsure": unsure, "other": rest})
}

func dur(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func (sp *spkHub) handleDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	hits := sp.hitMap()
	shift := sp.shift(id)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	p := sp.byID[id]
	if p == nil {
		http.NotFound(w, r)
		return
	}
	if p.MergedInto != "" {
		writeJSON(w, map[string]any{"merged_into": p.MergedInto})
		return
	}
	segs := sp.segsLocked()
	sum := sp.summaryLocked(p, hits)
	var turns []spkTurnView
	var f0 [voiceid.F0Bins]float64
	var voiced, jit, shim, tilt, nJ float64
	var fm [3][]float64
	var f0s []float64
	ltas := make([]float64, voiceid.LTASBins)
	nL := 0.0
	for i := len(sp.st.Turns) - 1; i >= 0; i-- {
		t := sp.st.Turns[i]
		if t.Speaker != id || t.NotVoice {
			continue
		}
		if len(turns) < 300 {
			turns = append(turns, sp.viewLocked(t, hits, segs))
		}
		if t.EchoOf != "" {
			continue
		}
		pr := t.Pros
		if pr.Voiced > 0 {
			for b := range f0 {
				f0[b] += pr.F0Hist[b] * pr.Voiced
			}
			voiced += pr.Voiced
			f0s = append(f0s, pr.F0Med)
			jit += pr.Jitter * pr.Voiced
			shim += pr.Shimmer * pr.Voiced
			nJ += pr.Voiced
			for k := range fm {
				if pr.Formants[k] > 0 {
					fm[k] = append(fm[k], pr.Formants[k])
				}
			}
		}
		if len(t.LTAS) == len(ltas) {
			w := t.speechS()
			for b := range ltas {
				ltas[b] += t.LTAS[b] * w
			}
			nL += w
			tilt += t.Print.TiltDB * w
		}
	}
	if voiced > 0 {
		for b := range f0 {
			f0[b] = math.Round(f0[b]/voiced*1000) / 1000
		}
	}
	if nL > 0 {
		for b := range ltas {
			ltas[b] = math.Round(ltas[b]/nL*10) / 10
		}
		tilt = math.Round(tilt/nL*10) / 10
	}
	var formants [3]*float64
	for k := range fm {
		formants[k] = medianPtr(fm[k])
	}
	ret := map[string]any{"speaker": sum, "turns": turns, "f0_hist": f0, "f0_edges": voiceid.F0Edges(), "f0_hz": medianPtr(f0s),
		"formants_hz": formants, "ltas_db": ltas, "ltas_lo_hz": voiceid.LoHz, "ltas_step_hz": 100, "tilt_db_oct": tilt,
		"shift": shift, "voiced_s": math.Round(voiced*10) / 10}
	if nJ > 0 {
		ret["jitter_pct"] = math.Round(jit/nJ*10) / 10
		ret["shimmer_db"] = math.Round(shim/nJ*100) / 100
	}
	writeJSON(w, ret)
}

// ---------------------------------------------------------------- changes

type spkUndo struct {
	Token    string
	At       time.Time
	Turns    []spkTurn
	Profiles []spkProfile // as they were
	Created  []string     // profiles this change made
	What     string
}

func newToken() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// remember snapshots turns and profiles before a change (caller holds mu).
func (sp *spkHub) rememberLocked(what string, turns []*spkTurn, profs []*spkProfile) *spkUndo {
	u := spkUndo{Token: newToken(), At: time.Now(), What: what}
	for _, t := range turns {
		u.Turns = append(u.Turns, jsonClone(*t))
	}
	for _, p := range profs {
		u.Profiles = append(u.Profiles, jsonClone(*p))
	}
	sp.undo = append(sp.undo, u)
	if len(sp.undo) > 30 {
		sp.undo = sp.undo[len(sp.undo)-30:]
	}
	return &sp.undo[len(sp.undo)-1]
}

func (sp *spkHub) changedLocked(ids ...string) {
	for _, id := range ids {
		if id != "" {
			sp.reprofile[id] = true
		}
	}
	sp.resuggest, sp.recalib, sp.dirt = true, true, true
	sp.saveLocked()
	sp.poke()
}

func (sp *spkHub) handleAssign(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Keys []string `json:"keys"`
		To   string   `json:"to"`
	}
	if !readBody(w, r, &req) {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var ts []*spkTurn
	for _, k := range req.Keys {
		if t := sp.byK[k]; t != nil {
			ts = append(ts, t)
		}
	}
	if len(ts) == 0 {
		httpErr(w, http.StatusBadRequest, errors.New("no such turns"))
		return
	}
	target := ""
	switch req.To {
	case "unknown", "notvoice":
	case "new":
	default:
		p := sp.resolveLocked(req.To)
		if p == nil {
			httpErr(w, http.StatusBadRequest, errors.New("no such speaker"))
			return
		}
		target = p.ID
	}
	u := sp.rememberLocked("assign", ts, nil)
	if req.To == "new" {
		sp.st.Seq++
		p := &spkProfile{ID: "s" + itoa64(int64(sp.st.Seq)), Kind: kindUnknown, Seq: sp.st.Seq, Created: time.Now()}
		sp.st.Profiles = append(sp.st.Profiles, p)
		sp.byID[p.ID] = p
		target = p.ID
		u.Created = append(u.Created, p.ID)
	}
	touched := []string{target}
	for _, t := range ts {
		prev := t.Speaker
		touched = append(touched, prev)
		switch req.To {
		case "unknown":
			t.Speaker, t.By, t.P, t.Reviewed, t.NotVoice = "", "", 0, true, false
		case "notvoice":
			t.Speaker, t.By, t.P, t.Reviewed, t.NotVoice = "", "", 0, true, true
		default:
			// a correction of the machine's guess is also "that's not them"
			if prev != "" && prev != target && t.By != byOwner && !t.rejects(prev) {
				t.Not = append(t.Not, prev)
			}
			var not []string
			for _, n := range t.Not {
				if n != target {
					not = append(not, n)
				}
			}
			t.Not = not
			t.Speaker, t.By, t.P, t.Reviewed, t.NotVoice = target, byOwner, 1, false, false
		}
	}
	sp.changedLocked(touched...)
	writeJSON(w, map[string]any{"undo": u.Token, "speaker": target})
}

func (sp *spkHub) handleReject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key     string `json:"key"`
		Speaker string `json:"speaker"`
	}
	if !readBody(w, r, &req) {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t := sp.byK[req.Key]
	if t == nil || req.Speaker == "" {
		httpErr(w, http.StatusBadRequest, errors.New("no such turn"))
		return
	}
	u := sp.rememberLocked("reject", []*spkTurn{t}, nil)
	if !t.rejects(req.Speaker) {
		t.Not = append(t.Not, req.Speaker)
	}
	if t.Speaker == req.Speaker {
		t.Speaker, t.By, t.P = "", "", 0
	}
	var sugg []spkSugg
	for _, s := range t.Sugg {
		if s.ID != req.Speaker {
			sugg = append(sugg, s)
		}
	}
	t.Sugg, t.Reviewed = sugg, false
	sp.changedLocked(req.Speaker)
	writeJSON(w, map[string]any{"undo": u.Token})
}

func (sp *spkHub) handleUndo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !readBody(w, r, &req) {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for i := len(sp.undo) - 1; i >= 0; i-- {
		u := sp.undo[i]
		if u.Token != req.Token {
			continue
		}
		var touched []string
		for _, snap := range u.Turns {
			if t := sp.byK[snap.Key]; t != nil {
				touched = append(touched, t.Speaker, snap.Speaker)
				*t = snap
			}
		}
		for _, snap := range u.Profiles {
			if p := sp.byID[snap.ID]; p != nil {
				*p = snap
				touched = append(touched, p.ID)
			}
		}
		for _, id := range u.Created { // drop speakers the change made, if nothing points at them now
			used := false
			for _, t := range sp.st.Turns {
				if t.Speaker == id {
					used = true
				}
			}
			if !used {
				sp.deleteProfileLocked(id)
			}
		}
		sp.undo = append(sp.undo[:i], sp.undo[i+1:]...)
		sp.changedLocked(touched...)
		writeJSON(w, map[string]string{"undone": u.What})
		return
	}
	httpErr(w, http.StatusNotFound, errors.New("nothing to undo (it may have expired)"))
}

func (sp *spkHub) deleteProfileLocked(id string) {
	for i, p := range sp.st.Profiles {
		if p.ID == id {
			if p.Picture != "" {
				os.Remove(filepath.Join(sp.dir, "pics", p.Picture))
			}
			sp.st.Profiles = append(sp.st.Profiles[:i], sp.st.Profiles[i+1:]...)
			delete(sp.byID, id)
			return
		}
	}
}

func (sp *spkHub) handleEdit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label *string `json:"label"`
		Kind  *string `json:"kind"`
		Notes *string `json:"notes"`
	}
	if !readBody(w, r, &req) {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	p := sp.resolveLocked(r.PathValue("id"))
	if p == nil {
		http.NotFound(w, r)
		return
	}
	u := sp.rememberLocked("edit", nil, []*spkProfile{p})
	if req.Label != nil {
		l := strings.TrimSpace(*req.Label)
		if len([]rune(l)) > 60 {
			l = string([]rune(l)[:60])
		}
		p.Label = l
	}
	if req.Kind != nil {
		switch *req.Kind {
		case kindMe, kindKnown, kindUnknown, kindIgnore:
			p.Kind = *req.Kind
		default:
			httpErr(w, http.StatusBadRequest, errors.New("kind is me, known, unknown or ignore"))
			return
		}
	}
	if req.Notes != nil {
		n := strings.TrimSpace(*req.Notes)
		if len(n) > 1000 {
			n = n[:1000]
		}
		p.Notes = n
	}
	now := time.Now()
	p.Updated = &now
	sp.dirt = true
	sp.saveLocked()
	writeJSON(w, map[string]any{"undo": u.Token, "speaker": sp.briefLocked(p.ID)})
}

func (sp *spkHub) handleMerge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Into string `json:"into"`
	}
	if !readBody(w, r, &req) {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	from, into := sp.resolveLocked(r.PathValue("id")), sp.resolveLocked(req.Into)
	if from == nil || into == nil || from == into {
		httpErr(w, http.StatusBadRequest, errors.New("pick two different speakers"))
		return
	}
	var ts []*spkTurn
	for _, t := range sp.st.Turns {
		if t.Speaker == from.ID || t.rejects(from.ID) {
			ts = append(ts, t)
		}
	}
	u := sp.rememberLocked("merge", ts, []*spkProfile{from, into})
	for _, t := range ts {
		if t.Speaker == from.ID {
			t.Speaker = into.ID
		}
		for i, n := range t.Not {
			if n == from.ID {
				t.Not[i] = into.ID
			}
		}
	}
	if into.Label == "" {
		into.Label = from.Label
	}
	if into.Kind == kindUnknown && from.Kind != kindUnknown {
		into.Kind = from.Kind
	}
	if into.Notes == "" {
		into.Notes = from.Notes
	}
	if into.Picture == "" && from.Picture != "" {
		into.Picture, into.PicVer = from.Picture, from.PicVer
		from.Picture = ""
	}
	from.MergedInto = into.ID
	sp.changedLocked(into.ID, from.ID)
	writeJSON(w, map[string]any{"undo": u.Token, "speaker": sp.briefLocked(into.ID)})
}

// ---------------------------------------------------------------- pictures

const spkPicMax = 256 << 10

func picKind(b []byte) string {
	switch {
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "webp"
	case len(b) > 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return "jpg"
	case len(b) > 8 && bytes.Equal(b[:8], []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case len(b) > 12 && string(b[4:8]) == "ftyp" && (string(b[8:12]) == "avif" || string(b[8:12]) == "avis"):
		return "avif"
	}
	return ""
}

var picTypes = map[string]string{"webp": "image/webp", "jpg": "image/jpeg", "png": "image/png", "avif": "image/avif"}

func (sp *spkHub) handlePicPut(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, spkPicMax+1))
	if err != nil || len(b) > spkPicMax {
		httpErr(w, http.StatusRequestEntityTooLarge, errors.New("picture too big: 256 KB at most (the console shrinks it to 256 px first)"))
		return
	}
	kind := picKind(b)
	if kind == "" {
		httpErr(w, http.StatusUnsupportedMediaType, errors.New("send a WebP, JPEG, PNG or AVIF picture"))
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	p := sp.resolveLocked(r.PathValue("id"))
	if p == nil {
		http.NotFound(w, r)
		return
	}
	dir := filepath.Join(sp.dir, "pics")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	name := p.ID + "." + kind
	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		httpErr(w, http.StatusInternalServerError, err)
		return
	}
	if p.Picture != "" && p.Picture != name {
		os.Remove(filepath.Join(dir, p.Picture))
	}
	p.Picture, p.PicVer = name, time.Now().Unix()
	sp.dirt = true
	sp.saveLocked()
	writeJSON(w, sp.briefLocked(p.ID))
}

func (sp *spkHub) handlePicGet(w http.ResponseWriter, r *http.Request) {
	sp.mu.Lock()
	p := sp.resolveLocked(r.PathValue("id"))
	name := ""
	if p != nil {
		name = p.Picture
	}
	sp.mu.Unlock()
	if name == "" {
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(filepath.Join(sp.dir, "pics", name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", picTypes[strings.TrimPrefix(filepath.Ext(name), ".")])
	w.Header().Set("Cache-Control", "private, max-age=86400") // the URL carries ?v=
	w.Write(b)
}

func (sp *spkHub) handlePicDel(w http.ResponseWriter, r *http.Request) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	p := sp.resolveLocked(r.PathValue("id"))
	if p == nil {
		http.NotFound(w, r)
		return
	}
	if p.Picture != "" {
		os.Remove(filepath.Join(sp.dir, "pics", p.Picture))
	}
	p.Picture, p.PicVer = "", 0
	sp.dirt = true
	sp.saveLocked()
	writeJSON(w, sp.briefLocked(p.ID))
}

// ---------------------------------------------------------------- upkeep

func (sp *spkHub) handleReprocess(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if !readBody(w, r, &req) {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	switch req.Mode {
	case "recluster": // group every conversation again (the owner's labels stay)
		for _, t := range sp.st.Turns {
			t.Done = false
		}
	case "rescan": // read every clip still on disk again, then regroup
		for id, why := range sp.st.Done {
			if why == "" || why == "audio unreadable" || strings.HasPrefix(why, "too little speech") {
				delete(sp.st.Done, id)
			}
		}
		for _, t := range sp.st.Turns {
			t.Done = false
		}
	default:
		httpErr(w, http.StatusBadRequest, errors.New("mode is recluster or rescan"))
		return
	}
	sp.dirt = true
	sp.saveLocked()
	sp.poke()
	writeJSON(w, sp.statusLocked())
}

func (sp *spkHub) handleSelfGet(w http.ResponseWriter, r *http.Request) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	writeJSON(w, map[string]any{"radios": append([]spkSelfRadio{}, sp.st.Self...), "hits": append([]string{}, sp.st.SelfHits...)})
}

func (sp *spkHub) handleSelfPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Radios []spkSelfRadio `json:"radios"`
		Hits   []string       `json:"hits"`
	}
	if !readBody(w, r, &req) {
		return
	}
	if len(req.Radios) > 20 || len(req.Hits) > 200 {
		httpErr(w, http.StatusBadRequest, errors.New("too many"))
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.st.Self, sp.st.SelfHits = req.Radios, req.Hits
	sp.dirt = true
	sp.saveLocked()
	writeJSON(w, map[string]any{"radios": sp.st.Self, "hits": sp.st.SelfHits})
}
