package main

// The worker's modelling side of speakers.go: the background model, each
// speaker's model, grouping a conversation's turns, linking groups to
// speakers, and learning from the owner's labels.

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/sworrl/spectranode/internal/voiceid"
)

const (
	spkRadioW   = 0.5 // weight of the radio's log likelihood ratio next to the voice's log odds
	spkRadioCap = 3.0 // and its cap either way: a clue, not a veto (people swap radios)
	spkMatchP   = 0.5 // a group joins a known speaker at this probability or more
	spkShortP   = 0.6 // a short turn (under 1 s of speech) needs more
	spkAdoptP   = 0.8 // an unassigned turn is assigned on a later look at this or more
	spkModelP   = 0.7 // automatic matches this sure feed the speaker's model
	spkLongF    = 100 // frames: 1 s of speech makes a turn worth clustering
	spkNewF     = 150 // 1.5 s of speech to start a new speaker
	spkUBMMin   = 3000
	spkPerTurn  = 300 // frames per turn into the UBM, so no one voice dominates it
	spkCohortN  = 30
	spkQueueMax = 150
)

func (sp *spkHub) ubmPath() string { return filepath.Join(sp.dir, "ubm.json") }

func (sp *spkHub) loadUBM() {
	b, err := os.ReadFile(sp.ubmPath())
	if err != nil {
		return
	}
	var g voiceid.GMM
	if json.Unmarshal(b, &g) != nil || g.K() == 0 {
		return
	}
	g.Prepare()
	sp.mm.Lock()
	sp.ubm = &g
	sp.mm.Unlock()
	sp.afterUBM()
}

// usable turns: real speech, not an echo of another channel's copy
func usable(t *spkTurn) bool { return !t.NotVoice && t.EchoOf == "" }

func (sp *spkHub) wantUBM() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	n := 0
	for _, t := range sp.st.Turns {
		if usable(t) {
			n += min(t.Frames, spkPerTurn)
		}
	}
	u := sp.st.UBM
	sp.mm.Lock()
	none := sp.ubm == nil
	sp.mm.Unlock()
	switch {
	case none:
		return n >= spkUBMMin
	case float64(n) >= 1.3*float64(u.Frames) && time.Since(u.Trained) > time.Hour:
		return true
	case float64(n) >= 1.05*float64(u.Frames) && time.Since(u.Trained) > 24*time.Hour:
		return true
	}
	return false
}

// trainUBM fits the background model to every voice heard so far, at
// most spkPerTurn frames per turn. K grows with the data: too many
// components on too little speech fits noise (measured: K = 8 separated
// best on the first 12 000 frames; see the research note).
func (sp *spkHub) trainUBM() {
	sp.mu.Lock()
	var keys []string
	for _, t := range sp.st.Turns {
		if usable(t) {
			keys = append(keys, t.Key)
		}
	}
	sp.mu.Unlock()
	var train [][]float32
	for _, k := range keys {
		fr, err := sp.frames(k)
		if err != nil {
			continue
		}
		step := max(1, (len(fr)+spkPerTurn-1)/spkPerTurn)
		for i := 0; i < len(fr); i += step {
			train = append(train, fr[i])
		}
	}
	if len(train) < spkUBMMin {
		return
	}
	K := 8
	if len(train) >= 40_000 {
		K = 16
	}
	if len(train) >= 150_000 {
		K = 32
	}
	t0 := time.Now()
	g := voiceid.TrainUBM(train, K, 10)
	ms := time.Since(t0).Milliseconds()
	if b, err := json.Marshal(g); err == nil {
		os.MkdirAll(sp.dir, 0o755)
		tmp := sp.ubmPath() + ".tmp"
		if os.WriteFile(tmp, b, 0o644) == nil {
			os.Rename(tmp, sp.ubmPath())
		}
	}
	sp.mm.Lock()
	sp.ubm = g
	sp.mm.Unlock()
	sp.mu.Lock()
	sp.st.UBM = spkUBMInfo{K: K, Frames: len(train), Turns: len(keys), Trained: time.Now(), Ms: ms}
	sp.dirt = true
	sp.mu.Unlock()
	sp.s.log.Info("speakers: background model trained", "k", K, "frames", len(train), "turns", len(keys), "ms", ms)
	sp.afterUBM()
}

// afterUBM recomputes everything that depends on the UBM.
func (sp *spkHub) afterUBM() {
	sp.mu.Lock()
	var keys []string
	for _, t := range sp.st.Turns {
		keys = append(keys, t.Key)
	}
	sp.mu.Unlock()
	sp.mm.Lock()
	sp.tstat = map[string]*spkTurnStat{}
	sp.prof = map[string]*voiceid.Prepared{}
	sp.profFor = map[string]int{}
	sp.mm.Unlock()
	for _, k := range keys {
		sp.statTurn(k)
	}
	sp.buildCohort()
	sp.mu.Lock()
	sp.resuggest, sp.recalib = true, true
	sp.mu.Unlock()
}

func (sp *spkHub) statTurn(key string) {
	fr, err := sp.frames(key)
	if err != nil || len(fr) == 0 {
		return
	}
	sp.mm.Lock()
	defer sp.mm.Unlock()
	if sp.ubm == nil {
		return
	}
	sp.tstat[key] = &spkTurnStat{G: voiceid.GaussOf(fr), St: sp.ubm.Stats(fr)}
}

// buildCohort picks the s-norm cohort: up to 30 of the longest turns, one
// per conversation and per speaker, so it's a spread of different voices.
func (sp *spkHub) buildCohort() {
	sp.mu.Lock()
	var cand []*spkTurn
	for _, t := range sp.st.Turns {
		if usable(t) && t.Frames >= spkNewF {
			cand = append(cand, t)
		}
	}
	sort.Slice(cand, func(i, j int) bool { return cand[i].Frames > cand[j].Frames })
	seenC, seenS := map[string]bool{}, map[string]bool{}
	var keys []string
	for _, t := range cand {
		if seenC[t.Conv] || t.Speaker != "" && seenS[t.Speaker] {
			continue
		}
		seenC[t.Conv] = true
		if t.Speaker != "" {
			seenS[t.Speaker] = true
		}
		keys = append(keys, t.Key)
		if len(keys) >= spkCohortN {
			break
		}
	}
	cal := sp.st.Calib
	sp.mu.Unlock()
	sp.mm.Lock()
	defer sp.mm.Unlock()
	if sp.ubm == nil {
		return
	}
	var cs []*voiceid.Model
	var ck []string
	for _, k := range keys {
		fr, err := sp.frames(k)
		if err != nil {
			continue
		}
		m := sp.ubm.NewModel(fr)
		if len(m.Fr) > spkPerTurn {
			m.Fr = m.Fr[:spkPerTurn]
		}
		cs = append(cs, m)
		ck = append(ck, k)
	}
	sp.sc = &voiceid.Scorer{U: sp.ubm, Cohort: cs, Cal: cal}
	sp.cohortK = ck
	sp.prof = map[string]*voiceid.Prepared{} // their cohort scores are stale
	sp.profFor = map[string]int{}
}

// skipFor returns the cohort filter for a model: leave out cohort turns of
// this speaker, of this conversation, or the turns themselves.
func (sp *spkHub) skipFor(speaker, conv string, own map[string]bool) func(int) bool {
	sp.mu.Lock()
	spk := make([]string, len(sp.cohortK))
	cv := make([]string, len(sp.cohortK))
	for i, k := range sp.cohortK {
		if t := sp.byK[k]; t != nil {
			spk[i], cv[i] = t.Speaker, t.Conv
		}
	}
	sp.mu.Unlock()
	keys := sp.cohortK
	return func(i int) bool {
		return speaker != "" && spk[i] == speaker || conv != "" && cv[i] == conv || own[keys[i]]
	}
}

// members of a speaker's model: the owner's labels, new-speaker seeds, and
// automatic matches the model was sure of.
func (sp *spkHub) membersLocked(id string) []*spkTurn {
	var out []*spkTurn
	for _, t := range sp.st.Turns {
		if t.Speaker == id && usable(t) && (t.By == byOwner || t.By == byNew || t.By == byAuto && t.P >= spkModelP) {
			out = append(out, t)
		}
	}
	return out
}

// rebuildProfiles refreshes the models of speakers that changed.
func (sp *spkHub) rebuildProfiles() {
	sp.mu.Lock()
	var ids []string
	for _, p := range sp.st.Profiles {
		if p.MergedInto != "" {
			continue
		}
		n := len(sp.membersLocked(p.ID))
		sp.mm.Lock()
		_, have := sp.prof[p.ID]
		stale := !have || sp.profFor[p.ID] != n
		sp.mm.Unlock()
		if stale || sp.reprofile[p.ID] {
			ids = append(ids, p.ID)
		}
	}
	sp.reprofile = map[string]bool{}
	sp.mu.Unlock()
	for _, id := range ids {
		sp.rebuildProfile(id)
	}
	if len(ids) > 0 {
		sp.mu.Lock()
		sp.resuggest = true
		sp.mu.Unlock()
		sp.similar()
	}
}

func (sp *spkHub) rebuildProfile(id string) {
	sp.mu.Lock()
	ms := sp.membersLocked(id)
	keys := make([]string, len(ms))
	for i, t := range ms {
		keys[i] = t.Key
	}
	// frames for the model's sample: the owner's labels first, then the longest
	sort.SliceStable(ms, func(i, j int) bool {
		if (ms[i].By == byOwner) != (ms[j].By == byOwner) {
			return ms[i].By == byOwner
		}
		return ms[i].Frames > ms[j].Frames
	})
	var sample []string
	for _, t := range ms {
		if len(sample) < 12 {
			sample = append(sample, t.Key)
		}
	}
	sp.mu.Unlock()
	sp.mm.Lock()
	if sp.ubm == nil || sp.sc == nil {
		sp.mm.Unlock()
		return
	}
	if len(keys) == 0 {
		delete(sp.prof, id)
		delete(sp.profFor, id)
		sp.mm.Unlock()
		return
	}
	m := &voiceid.Model{St: voiceid.NewStats(sp.ubm.K(), voiceid.Dim)}
	for _, k := range keys {
		if ts := sp.tstat[k]; ts != nil {
			m.G = m.G.Plus(ts.G)
			m.St.Add(ts.St)
		}
	}
	sp.mm.Unlock()
	per := voiceid.MaxModelFrames / max(1, len(sample))
	for _, k := range sample {
		fr, err := sp.frames(k)
		if err != nil {
			continue
		}
		step := max(1, len(fr)/per)
		for i := 0; i < len(fr) && i/step < per; i += step {
			m.Fr = append(m.Fr, fr[i])
		}
	}
	skip := sp.skipFor(id, "", nil)
	sp.mm.Lock()
	defer sp.mm.Unlock()
	if m.G.N == 0 || len(m.Fr) == 0 {
		return
	}
	m.Mu = sp.ubm.Adapt(m.St)
	sp.prof[id] = sp.sc.Prepare(m, skip)
	sp.profFor[id] = len(keys)
}

// turnModel is a turn's full model (frames read back from disk).
func (sp *spkHub) turnModel(key string) *voiceid.Model {
	fr, err := sp.frames(key)
	if err != nil || len(fr) == 0 {
		return nil
	}
	sp.mm.Lock()
	defer sp.mm.Unlock()
	if sp.ubm == nil {
		return nil
	}
	return sp.ubm.NewModel(fr)
}

// profPrints are the radios a speaker has been heard on (one print per
// distinct tone and ppm).
func (sp *spkHub) profPrintsLocked(id string) []radioPrint {
	seen := map[string]bool{}
	var out []radioPrint
	for _, t := range sp.membersLocked(id) {
		k := t.Print.Tone
		if t.Print.PPM != nil {
			k += strconv.Itoa(int(math.Round(*t.Print.PPM)))
		}
		if !seen[k] && len(out) < 15 {
			seen[k] = true
			out = append(out, t.Print)
		}
	}
	return out
}

func bestRadio(ps []radioPrint, qs []radioPrint) float64 {
	best := math.Inf(-1)
	for _, p := range ps {
		for _, q := range qs {
			v, _ := radioLLR(p, q)
			best = math.Max(best, v)
		}
	}
	if math.IsInf(best, -1) {
		return 0
	}
	return best
}

func sigmoid(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

// radioTerm is the radio's share of the fused log odds.
func radioTerm(r float64) float64 {
	return spkRadioW * math.Max(-spkRadioCap, math.Min(spkRadioCap, r))
}
func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

// rank scores a model against every speaker and returns them best first.
// not lists speakers the owner ruled out.
func (sp *spkHub) rank(m *voiceid.Prepared, prints []radioPrint, not map[string]bool) []spkSugg {
	sp.mu.Lock()
	type cand struct {
		id     string
		prints []radioPrint
	}
	var cs []cand
	for _, p := range sp.st.Profiles {
		if p.MergedInto == "" && !not[p.ID] {
			cs = append(cs, cand{p.ID, sp.profPrintsLocked(p.ID)})
		}
	}
	sp.mu.Unlock()
	sp.mm.Lock()
	defer sp.mm.Unlock()
	var out []spkSugg
	for _, c := range cs {
		pm := sp.prof[c.id]
		if pm == nil {
			continue
		}
		pr := sp.sc.Compare(m, pm)
		r := bestRadio(prints, c.prints)
		out = append(out, spkSugg{ID: c.id, P: round3(sigmoid(pr.LogOdds + radioTerm(r))), Voice: round3(pr.LogOdds), Radio: round3(r)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].P > out[j].P })
	return out
}

func top(s []spkSugg, n int) []spkSugg {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ---------------------------------------------------------------- conversations

type spkCluster struct {
	idx    []int // into the conversation's turns
	m      *voiceid.Prepared
	prints []radioPrint
	owner  string
	frames int
}

// diarize groups one conversation's turns by voice and links each group
// to a speaker. Per-transmission is the strong prior: a turn is one
// person (BIC already split the rare clip with two). Groups merge
// bottom-up, the pair with the best odds first, voice and radio
// together, while those odds say "same person" (log odds > 0). The
// owner's labels are fixed points: two turns labelled the same person
// start together, two labelled different people never merge.
func (sp *spkHub) diarize(conv string) {
	hits := map[string]Hit{}
	for _, h := range sp.s.hits.list(0, time.Time{}) {
		hits[h.ID] = h
	}
	sp.mu.Lock()
	var ts []*spkTurn
	for _, t := range sp.st.Turns {
		if t.Conv == conv && !t.NotVoice {
			ts = append(ts, t)
		}
	}
	type snap struct {
		key, owner string
		not        map[string]bool
		frames     int
		print      radioPrint
	}
	sn := make([]snap, len(ts))
	for i, t := range ts {
		s := snap{key: t.Key, frames: t.Frames, print: t.Print, not: map[string]bool{}}
		if t.By == byOwner {
			s.owner = t.Speaker
		}
		for _, n := range t.Not {
			s.not[n] = true
		}
		sn[i] = s
	}
	sp.mu.Unlock()
	if len(ts) == 0 {
		return
	}
	echo := make([]string, len(ts))
	for i, t := range ts {
		echo[i] = sp.echoParent(t, hits)
	}
	own := map[string]bool{}
	for _, s := range sn {
		own[s.key] = true
	}
	skip := sp.skipFor("", conv, own)
	var cl []*spkCluster
	var short []int
	models := make([]*voiceid.Model, len(ts))
	for i, s := range sn {
		if echo[i] != "" {
			continue
		}
		m := sp.turnModel(s.key)
		if m == nil {
			continue
		}
		models[i] = m
		if s.frames < spkLongF && s.owner == "" {
			short = append(short, i)
			continue
		}
		cl = append(cl, &spkCluster{idx: []int{i}, prints: []radioPrint{s.print}, owner: s.owner, frames: s.frames})
	}
	prep := func(c *spkCluster) {
		ms := make([]*voiceid.Model, len(c.idx))
		for j, i := range c.idx {
			ms[j] = models[i]
		}
		sp.mm.Lock()
		var m *voiceid.Model
		if len(ms) == 1 {
			m = ms[0]
		} else {
			m = sp.ubm.Pool(ms)
		}
		c.m = sp.sc.Prepare(m, skip)
		sp.mm.Unlock()
	}
	for _, c := range cl {
		prep(c)
	}
	// the owner's "same person" first
	for a := 0; a < len(cl); a++ {
		for b := a + 1; b < len(cl); b++ {
			if cl[a].owner != "" && cl[a].owner == cl[b].owner {
				cl[a].idx = append(cl[a].idx, cl[b].idx...)
				cl[a].prints = append(cl[a].prints, cl[b].prints...)
				cl[a].frames += cl[b].frames
				cl = append(cl[:b], cl[b+1:]...)
				b--
				prep(cl[a])
			}
		}
	}
	blocked := func(a, b *spkCluster) bool {
		if a.owner != "" && b.owner != "" && a.owner != b.owner {
			return true
		}
		for _, i := range a.idx {
			if b.owner != "" && sn[i].not[b.owner] {
				return true
			}
		}
		for _, i := range b.idx {
			if a.owner != "" && sn[i].not[a.owner] {
				return true
			}
		}
		return false
	}
	odds := func(a, b *spkCluster) float64 {
		sp.mm.Lock()
		p := sp.sc.Compare(a.m, b.m)
		sp.mm.Unlock()
		var r float64
		for _, x := range a.prints {
			for _, y := range b.prints {
				v, _ := radioLLR(x, y)
				r += v
			}
		}
		r /= float64(len(a.prints) * len(b.prints))
		return p.LogOdds + radioTerm(r)
	}
	for len(cl) > 1 && len(cl) <= 80 {
		best, ba, bb := 0.0, -1, -1
		for a := range cl {
			for b := a + 1; b < len(cl); b++ {
				if blocked(cl[a], cl[b]) {
					continue
				}
				if v := odds(cl[a], cl[b]); v > best {
					best, ba, bb = v, a, b
				}
			}
		}
		if ba < 0 {
			break
		}
		a, b := cl[ba], cl[bb]
		a.idx = append(a.idx, b.idx...)
		a.prints = append(a.prints, b.prints...)
		a.frames += b.frames
		if a.owner == "" {
			a.owner = b.owner
		}
		cl = append(cl[:bb], cl[bb+1:]...)
		prep(a)
	}
	// link each group to a speaker, or start a new one
	type result struct {
		speaker, by string
		p           float64
		voice, rad  float64
		sugg        []spkSugg
	}
	res := map[int]result{}
	for _, c := range cl {
		not := map[string]bool{}
		for _, i := range c.idx {
			for n := range sn[i].not {
				not[n] = true
			}
		}
		ranked := sp.rank(c.m, c.prints, not)
		r := result{sugg: top(ranked, 3)}
		switch {
		case c.owner != "": // grouped with a turn the owner labelled
			r.speaker, r.by, r.p = c.owner, byAuto, spkModelP
			for _, g := range ranked {
				if g.ID == c.owner {
					r.p, r.voice, r.rad = math.Max(g.P, spkMatchP), g.Voice, g.Radio
				}
			}
		case len(ranked) > 0 && ranked[0].P >= spkMatchP:
			r.speaker, r.by, r.p, r.voice, r.rad = ranked[0].ID, byAuto, ranked[0].P, ranked[0].Voice, ranked[0].Radio
		case c.frames >= spkNewF:
			r.speaker, r.by = sp.newProfile(), byNew
			sp.rebuildAfterNew(r.speaker, c, models)
		}
		for _, i := range c.idx {
			rr := r
			if sn[i].owner != "" {
				rr.speaker, rr.by = sn[i].owner, byOwner
			}
			res[i] = rr
		}
	}
	for _, i := range short {
		sp.mm.Lock()
		m := sp.sc.Prepare(models[i], skip)
		sp.mm.Unlock()
		ranked := sp.rank(m, []radioPrint{sn[i].print}, sn[i].not)
		r := result{sugg: top(ranked, 3)}
		if len(ranked) > 0 && ranked[0].P >= spkShortP {
			r.speaker, r.by, r.p, r.voice, r.rad = ranked[0].ID, byAuto, ranked[0].P, ranked[0].Voice, ranked[0].Radio
		}
		res[i] = r
	}
	sp.mu.Lock()
	for i, t := range ts {
		t.Done = true
		t.EchoOf = echo[i]
		if t.By == byOwner || echo[i] != "" {
			if echo[i] != "" && t.By != byOwner {
				t.By = byEcho
			}
			continue
		}
		r, ok := res[i]
		if !ok {
			continue
		}
		if t.Speaker != "" && t.Speaker != r.speaker {
			sp.reprofile[t.Speaker] = true
		}
		t.Speaker, t.By, t.P, t.Voice, t.RadioLO, t.Sugg = r.speaker, r.by, r.p, r.voice, r.rad, r.sugg
		if r.speaker == "" {
			t.By = ""
		} else {
			sp.reprofile[r.speaker] = true
		}
	}
	sp.dirt = true
	sp.mu.Unlock()
	sp.rebuildProfiles()
}

// newProfile starts an "Unknown N" speaker.
func (sp *spkHub) newProfile() string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.st.Seq++
	p := &spkProfile{ID: "s" + strconv.Itoa(sp.st.Seq), Kind: kindUnknown, Seq: sp.st.Seq, Created: time.Now()}
	sp.st.Profiles = append(sp.st.Profiles, p)
	sp.byID[p.ID] = p
	sp.dirt = true
	return p.ID
}

// rebuildAfterNew gives a just-started speaker a model straight away, so
// the next group in the same conversation can match it.
func (sp *spkHub) rebuildAfterNew(id string, c *spkCluster, models []*voiceid.Model) {
	ms := make([]*voiceid.Model, 0, len(c.idx))
	for _, i := range c.idx {
		ms = append(ms, models[i])
	}
	skip := sp.skipFor(id, "", nil)
	sp.mm.Lock()
	defer sp.mm.Unlock()
	m := ms[0]
	if len(ms) > 1 {
		m = sp.ubm.Pool(ms)
	}
	sp.prof[id] = sp.sc.Prepare(m, skip)
	sp.profFor[id] = -1 // rebuilt properly from its members once they're written
}

// echoParent finds the transmission a turn is an echo of: the scanner's own
// echo label (echoes.go: an image, intermod or a neighbour's skirt), or
// failing that, the same moment heard 3 dB or more stronger on another
// channel (an overloaded dongle hears one talker on several channels).
func (sp *spkHub) echoParent(t *spkTurn, hits map[string]Hit) string {
	h, ok := hits[t.Hit]
	if !ok {
		return t.EchoOf
	}
	best, bestSNR := "", h.PeakSNRdB+3
	for _, o := range hits {
		if o.ID == h.ID || o.FreqHz == h.FreqHz {
			continue
		}
		d := math.Abs(o.Start.Sub(h.Start).Seconds())
		if d > 1 {
			continue
		}
		parent := h.EchoOf != nil && (o.FreqHz == h.EchoOf.ParentHz || o.FreqHz == h.EchoOf.Parent2Hz)
		if !parent && (d > 0.6 || o.PeakSNRdB < bestSNR) {
			continue
		}
		sp.mu.Lock()
		_, have := sp.byK[o.ID]
		sp.mu.Unlock()
		if !have {
			continue
		}
		if parent {
			return o.ID
		}
		best, bestSNR = o.ID, o.PeakSNRdB
	}
	return best
}

// resolveEchoes copies each echo's speaker from the transmission it echoes.
func (sp *spkHub) resolveEchoes() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, t := range sp.st.Turns {
		if t.EchoOf == "" || t.By == byOwner {
			continue
		}
		if p := sp.byK[t.EchoOf]; p != nil && p.Speaker != t.Speaker {
			t.Speaker, t.By, t.P = p.Speaker, byEcho, p.P
			sp.dirt = true
		}
	}
}

// ---------------------------------------------------------------- feedback

// followUps redoes what the owner's labels changed: suggestions for the
// queue, the calibration, and how the speakers compare with each other.
func (sp *spkHub) followUps() {
	sp.noteTestHits()
	sp.mu.Lock()
	resug, recal := sp.resuggest, sp.recalib
	sp.resuggest, sp.recalib = false, false
	sp.mu.Unlock()
	if recal {
		sp.setBusy("learning from your labels")
		sp.calibrate()
	}
	if resug {
		sp.setBusy("updating suggestions")
		sp.suggest()
	}
}

// suggest re-ranks speakers for the turns waiting for the owner, and
// assigns the ones the latest labels made clear.
func (sp *spkHub) suggest() {
	sp.mu.Lock()
	var q []*spkTurn
	for i := len(sp.st.Turns) - 1; i >= 0 && len(q) < spkQueueMax; i-- {
		t := sp.st.Turns[i]
		if t.inQueue() || t.Done && t.Speaker == "" && !t.Reviewed && usable(t) {
			q = append(q, t)
		}
	}
	type job struct {
		key, conv, spk, by string
		prints             []radioPrint
		not                map[string]bool
	}
	jobs := make([]job, len(q))
	for i, t := range q {
		j := job{key: t.Key, conv: t.Conv, spk: t.Speaker, by: t.By, prints: []radioPrint{t.Print}, not: map[string]bool{}}
		for _, n := range t.Not {
			j.not[n] = true
		}
		jobs[i] = j
	}
	sp.mu.Unlock()
	for _, j := range jobs {
		m := sp.turnModel(j.key)
		if m == nil {
			continue
		}
		skip := sp.skipFor("", j.conv, map[string]bool{j.key: true})
		sp.mm.Lock()
		pm := sp.sc.Prepare(m, skip)
		sp.mm.Unlock()
		ranked := sp.rank(pm, j.prints, j.not)
		sp.mu.Lock()
		if t := sp.byK[j.key]; t != nil && t.By != byOwner && !t.Reviewed {
			t.Sugg = top(ranked, 5)
			if len(ranked) > 0 {
				switch {
				case t.Speaker == "" && ranked[0].P >= spkAdoptP:
					t.Speaker, t.By = ranked[0].ID, byAuto
					fallthrough
				case t.Speaker == ranked[0].ID:
					t.P, t.Voice, t.RadioLO = ranked[0].P, ranked[0].Voice, ranked[0].Radio
				}
			}
			sp.dirt = true
		}
		sp.mu.Unlock()
	}
}

// calibrate refits the score-to-probability curve on the owner's labels:
// each labelled turn against its own speaker (with that turn taken out of
// the model) is a "same" pair; against other labelled speakers, or ones
// the owner ruled out, a "different" pair. Until there are a few of each,
// the station's measured default stands.
func (sp *spkHub) calibrate() {
	sp.mu.Lock()
	var lab []*spkTurn
	speakers := map[string]bool{}
	for i := len(sp.st.Turns) - 1; i >= 0 && len(lab) < 80; i-- {
		t := sp.st.Turns[i]
		if t.By == byOwner && t.Speaker != "" && usable(t) {
			lab = append(lab, t)
			speakers[t.Speaker] = true
		}
	}
	type job struct {
		key, spk, conv string
		not            []string
	}
	var jobs []job
	for _, t := range lab {
		jobs = append(jobs, job{t.Key, t.Speaker, t.Conv, append([]string(nil), t.Not...)})
	}
	sp.mu.Unlock()
	if len(speakers) < 2 {
		return
	}
	var same, diff []float64
	for _, j := range jobs {
		m := sp.turnModel(j.key)
		if m == nil {
			continue
		}
		skip := sp.skipFor("", j.conv, map[string]bool{j.key: true})
		sp.mm.Lock()
		tm := sp.sc.Prepare(m, skip)
		// its own speaker without it
		if pm := sp.prof[j.spk]; pm != nil && sp.tstat[j.key] != nil && pm.G.N-sp.tstat[j.key].G.N > float64(voiceid.MinFrames) {
			loo := &voiceid.Model{G: pm.G.Minus(sp.tstat[j.key].G), St: voiceid.NewStats(sp.ubm.K(), voiceid.Dim), Fr: pm.Fr}
			loo.St.Add(pm.St)
			loo.St.Sub(sp.tstat[j.key].St)
			loo.Mu = sp.ubm.Adapt(loo.St)
			lp := &voiceid.Prepared{Model: loo, MC: pm.MC, TC: pm.TC}
			same = append(same, sp.sc.Compare(tm, lp).Fused)
		}
		n := 0
		for id := range speakers {
			if id == j.spk || n >= 4 {
				continue
			}
			if pm := sp.prof[id]; pm != nil {
				diff = append(diff, sp.sc.Compare(tm, pm).Fused)
				n++
			}
		}
		for _, id := range j.not {
			if pm := sp.prof[id]; pm != nil {
				diff = append(diff, sp.sc.Compare(tm, pm).Fused)
			}
		}
		sp.mm.Unlock()
	}
	c := voiceid.FitCalib(same, diff, voiceid.DefaultCalib)
	if c.N == 0 || c.A <= 0 {
		return
	}
	sp.mu.Lock()
	sp.st.Calib = c
	sp.dirt = true
	sp.mu.Unlock()
	sp.mm.Lock()
	if sp.sc != nil {
		sp.sc.Cal = c
	}
	sp.mm.Unlock()
	sp.s.log.Info("speakers: calibration refitted on labels", "a", c.A, "b", c.B, "pairs", c.N)
}

// similar finds, for each speaker, the closest others: candidates to merge.
func (sp *spkHub) similar() {
	sp.mu.Lock()
	var ids []string
	prints := map[string][]radioPrint{}
	for _, p := range sp.st.Profiles {
		if p.MergedInto == "" {
			ids = append(ids, p.ID)
			prints[p.ID] = sp.profPrintsLocked(p.ID)
		}
	}
	sp.mu.Unlock()
	if len(ids) > 150 {
		ids = ids[len(ids)-150:]
	}
	sim := map[string][]spkSugg{}
	sp.mm.Lock()
	for a := 0; a < len(ids); a++ {
		for b := a + 1; b < len(ids); b++ {
			pa, pb := sp.prof[ids[a]], sp.prof[ids[b]]
			if pa == nil || pb == nil {
				continue
			}
			pr := sp.sc.Compare(pa, pb)
			r := bestRadio(prints[ids[a]], prints[ids[b]])
			p := round3(sigmoid(pr.LogOdds + radioTerm(r)))
			same := r >= 2
			if p < 0.3 && !same {
				continue
			}
			sim[ids[a]] = append(sim[ids[a]], spkSugg{ID: ids[b], P: p, Voice: round3(pr.LogOdds), Radio: round3(r), SameRadio: same})
			sim[ids[b]] = append(sim[ids[b]], spkSugg{ID: ids[a], P: p, Voice: round3(pr.LogOdds), Radio: round3(r), SameRadio: same})
		}
	}
	sp.mm.Unlock()
	sp.mu.Lock()
	for _, id := range ids {
		s := sim[id]
		sort.Slice(s, func(i, j int) bool { return s[i].P > s[j].P })
		if p := sp.byID[id]; p != nil {
			p.Similar = top(s, 3)
		}
	}
	sp.dirt = true
	sp.mu.Unlock()
}

// shift is a speaker's "voice map" for the console: how far each of the
// UBM's sound classes moved for them, per static cepstrum, in units of
// that class's spread. Rows are sound classes, columns c1…c12.
func (sp *spkHub) shift(id string) [][]float64 {
	sp.mm.Lock()
	defer sp.mm.Unlock()
	pm := sp.prof[id]
	if pm == nil || sp.ubm == nil {
		return nil
	}
	u := sp.ubm
	out := make([][]float64, u.K())
	for k := range out {
		row := make([]float64, voiceid.NCep)
		for d := range row {
			row[d] = math.Round((pm.Mu[k][d]-u.Mu[k][d])/math.Sqrt(u.Var[k][d])*100) / 100
		}
		out[k] = row
	}
	return out
}
