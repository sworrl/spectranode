package voiceid

// Separation on the station's own recordings. Skipped unless
// SN_VOICE_CORPUS names a directory of decoded clips (<hit id>.wav) with the
// scanner's hits.jsonl beside them:
//
//	SN_VOICE_CORPUS=/var/tmp/spk-corpus go test -run RealSeparation -v ./internal/voiceid/
//
// There is no labelled speaker set here, so the pairs are the ones whose
// answer is known without anyone's say-so:
//
//   - same voice: the two halves of one transmission; two NOAA Weather
//     Radio clips hours apart (one synthetic voice); two Coast Guard
//     broadcast clips minutes apart (one reader);
//   - different voice: clips from different sources (NWR, Coast Guard,
//     FRS/GMRS, aviation).
//
// Split halves share the radio, the path and the moment, so they flatter
// the method; the cross-clip pairs are the honest test.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

type realClip struct {
	id, group string
	start     time.Time
	f         Features
	a, b      [][]float32 // halves of the (normalized) speech frames
}

type realHit struct {
	ID       string    `json:"id"`
	Start    time.Time `json:"start"`
	FreqHz   int64     `json:"freq_hz"`
	Category string    `json:"category"`
	Source   string    `json:"source"`
	Text     string    `json:"transcript"`
	DCS      string    `json:"dcs"`
	CTCSS    float64   `json:"ctcss_hz"`
}

func loadCorpus(t *testing.T) []realHit {
	dir := os.Getenv("SN_VOICE_CORPUS")
	if dir == "" {
		t.Skip("SN_VOICE_CORPUS not set")
	}
	f, err := os.Open(filepath.Join(dir, "hits.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	by := map[string]realHit{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var h realHit
		if json.Unmarshal(sc.Bytes(), &h) == nil {
			by[h.ID] = h
		}
	}
	var out []realHit
	for _, h := range by {
		if fi, err := os.Stat(filepath.Join(dir, h.ID+".wav")); err == nil && fi.Size() > 1000 {
			out = append(out, h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func groupOf(h realHit) string {
	switch {
	case h.Category == "nwr":
		return "nwr"
	case h.FreqHz == 462_712_500 && (h.DCS == "D654N" || h.CTCSS == 110.9) && h.Start.Format("2006-01-02") == "2026-10-24":
		// the owner's T801 (D654N) and Baofeng (PL 110.9) tests on FRS 7,
		// as the owner described them; assumed, not confirmed by a label
		return "owner"
	case h.FreqHz == 157_100_000:
		return "uscg"
	case h.Category == "frs" || h.Category == "gmrs":
		return "frs"
	case h.Category == "aviation":
		return fmt.Sprintf("air%d", h.FreqHz/1000)
	}
	return ""
}

func readWAV(t *testing.T, p string) []float32 {
	b, err := os.ReadFile(p)
	if err != nil || len(b) < 44 {
		return nil
	}
	x := make([]float32, (len(b)-44)/2)
	for i := range x {
		x[i] = float32(int16(uint16(b[44+2*i])|uint16(b[45+2*i])<<8)) / 32768
	}
	return x
}

func TestRealSeparation(t *testing.T) {
	hits := loadCorpus(t)
	dir := os.Getenv("SN_VOICE_CORPUS")
	var clips []*realClip
	nwr := 0
	t0 := time.Now()
	var audioS float64
	for _, h := range hits {
		g := groupOf(h)
		if g == "" {
			continue
		}
		if g == "nwr" {
			if nwr++; nwr%8 != 0 { // every 8th NWR clip is plenty
				continue
			}
		}
		x := readWAV(t, filepath.Join(dir, h.ID+".wav"))
		if len(x) > 30*Rate {
			x = x[:30*Rate] // NWR clips run to 2 min; 30 s each is enough
		}
		audioS += float64(len(x)) / Rate
		f := Extract(x)
		if len(f.Frames) < 2*MinFrames {
			continue
		}
		c := &realClip{id: h.ID, group: g, start: h.Start, f: f}
		clips = append(clips, c)
	}
	t.Logf("features: %d clips, %.0f s of audio in %v (%.1f ms per audio second)", len(clips), audioS, time.Since(t0).Round(time.Millisecond), float64(time.Since(t0).Milliseconds())/audioS)
	cnt := map[string]int{}
	for _, c := range clips {
		cnt[c.group]++
	}
	t.Logf("groups: %v", cnt)
	for _, cfg := range []struct {
		variant string
		k       int
		r       float64
		perClip int
	}{{"CMN", 8, 6, 300}, {"CMN", 16, 6, 300}, {"CMVN", 8, 6, 300}} {
		variant := fmt.Sprintf("%s K=%d r=%g cap=%d", cfg.variant, cfg.k, cfg.r, cfg.perClip)
		Relevance = cfg.r
		for _, c := range clips {
			fr := c.f.Frames
			if cfg.variant == "CMVN" {
				fr = c.f.Normalize()
			}
			if len(fr) > 600 {
				fr = fr[:600]
			}
			h := len(fr) / 2
			c.a, c.b = fr[:h], fr[h:]
		}
		// the UBM: every clip, at most perClip frames each, so one long
		// synthetic NWR voice doesn't become "everyone"
		var train [][]float32
		for _, c := range clips {
			all := append(append([][]float32{}, c.a...), c.b...)
			step := 1
			if cfg.perClip > 0 && len(all) > cfg.perClip {
				step = (len(all) + cfg.perClip - 1) / cfg.perClip
			}
			for i := 0; i < len(all); i += step {
				train = append(train, all[i])
			}
		}
		t1 := time.Now()
		g := TrainUBM(train, cfg.k, 10)
		t.Logf("%s: UBM on %d frames in %v", variant, len(train), time.Since(t1).Round(time.Millisecond))
		realScores(t, variant, g, clips)
	}
	Relevance = 6
	t.Logf("PIPELINE Denoise=%v", Denoise)
	pipelineScores(t, clips)
	if os.Getenv("SN_VOICE_DENOISE") != "" { // the same with log-MMSE before the cepstra
		Denoise = !Denoise
		defer func() { Denoise = !Denoise }()
		for _, c := range clips {
			x := readWAV(t, filepath.Join(dir, c.id+".wav"))
			if len(x) > 30*Rate {
				x = x[:30*Rate]
			}
			c.f = Extract(x)
		}
		t.Logf("PIPELINE Denoise=%v", Denoise)
		pipelineScores(t, clips)
	}
}

// pipelineScores measures exactly what the scanner runs: CMN features,
// K = 8, r = 6, Scorer.Prepare/Compare (four-way s-norm plus BIC), and
// fits the calibration DefaultCalib should hold.
func pipelineScores(t *testing.T, clips []*realClip) {
	var train [][]float32
	var kept []*realClip
	for _, c := range clips {
		if len(c.f.Frames) >= 2*MinFrames {
			kept = append(kept, c)
		}
	}
	clips = kept
	for _, c := range clips {
		fr := c.f.Frames
		if len(fr) > 600 {
			fr = fr[:600]
		}
		h := len(fr) / 2
		c.a, c.b = fr[:h], fr[h:]
		step := max(1, (len(fr)+299)/300)
		for i := 0; i < len(fr); i += step {
			train = append(train, fr[i])
		}
	}
	g := TrainUBM(train, 8, 10)
	type half struct {
		c *realClip
		p *Prepared
	}
	var cohort []*Model
	var cg []string
	for i, c := range clips {
		if i%2 == 0 && len(cohort) < 30 {
			m := g.NewModel(c.a)
			cohort = append(cohort, m)
			cg = append(cg, c.group)
		}
	}
	sc := &Scorer{U: g, Cohort: cohort, Cal: DefaultCalib}
	var hs []half
	for _, c := range clips {
		grp := c.group
		skip := func(i int) bool { return cg[i] == grp }
		hs = append(hs, half{c, sc.Prepare(g.NewModel(c.a), skip)}, half{c, sc.Prepare(g.NewModel(c.b), skip)})
	}
	var same, diff, split, sameU, diffU, sameO, diffO []float64
	for i := 0; i < len(hs); i += 2 {
		split = append(split, sc.Compare(hs[i].p, hs[i+1].p).Fused)
		for j := i + 2; j < len(hs); j += 2 {
			a, b := hs[i], hs[j+1]
			if math.Abs(a.c.start.Sub(b.c.start).Seconds()) < 2 {
				continue
			}
			f := sc.Compare(a.p, b.p).Fused
			switch {
			case a.c.group == "frs" && b.c.group == "owner" || a.c.group == "owner" && b.c.group == "frs":
				continue // other FRS clips may be the owner too
			case a.c.group == b.c.group && a.c.group == "owner":
				sameO = append(sameO, f)
			case a.c.group == "owner" || b.c.group == "owner":
				diffO = append(diffO, f)
				diff = append(diff, f)
			case a.c.group == b.c.group && (a.c.group == "nwr" || a.c.group == "uscg"):
				same = append(same, f)
				if a.c.group == "uscg" {
					sameU = append(sameU, f)
				}
			case a.c.group != b.c.group:
				diff = append(diff, f)
				if a.c.group == "uscg" || b.c.group == "uscg" {
					diffU = append(diffU, f)
				}
			}
		}
	}
	e, thr := EER(same, diff)
	eu, _ := EER(sameU, diffU)
	es, _ := EER(split, diff)
	c := FitCalib(same, diff, DefaultCalib)
	eo, _ := EER(sameO, diffO)
	t.Logf("PIPELINE owner (T801 + Baofeng, assumed one person): same %s (n=%d), against other services %s (n=%d), EER %.1f%%", ms(sameO), len(sameO), ms(diffO), len(diffO), 100*eo)
	t.Logf("PIPELINE fused: same %s (n=%d), different %s (n=%d), split halves %s", ms(same), len(same), ms(diff), len(diff), ms(split))
	t.Logf("PIPELINE EER cross-clip %.1f%% (threshold %.2f), Coast Guard only %.1f%% (%d pairs), split halves vs different %.1f%%", 100*e, thr, 100*eu, len(sameU), 100*es)
	t.Logf("PIPELINE calibration: A=%.2f B=%.2f; P(same) at the EER threshold %.2f", c.A, c.B, c.Prob(thr))

	// "Have we heard them before?" as the scanner asks it: a whole turn
	// against a speaker pooled from that speaker's other turns (leave one
	// out), and against the other speakers' pools.
	groups := map[string][]*realClip{}
	for _, c := range clips {
		if c.group == "owner" || c.group == "uscg" || c.group == "nwr" {
			groups[c.group] = append(groups[c.group], c)
		}
	}
	whole := func(c *realClip) *Model {
		fr := c.f.Frames
		if len(fr) > 600 {
			fr = fr[:600]
		}
		return g.NewModel(fr)
	}
	pool := func(grp string, except *realClip) *Prepared {
		var ms []*Model
		for _, c := range groups[grp] {
			if c != except && (except == nil || math.Abs(c.start.Sub(except.start).Seconds()) > 2) {
				ms = append(ms, whole(c))
			}
		}
		skip := func(i int) bool { return cg[i] == grp }
		return sc.Prepare(g.Pool(ms), skip)
	}
	pools := map[string]*Prepared{}
	for grp := range groups {
		pools[grp] = pool(grp, nil)
	}
	var pSame, pDiff []float64
	var probs []string
	for grp, cs := range groups {
		for _, c := range cs {
			gg := grp
			tm := sc.Prepare(whole(c), func(i int) bool { return cg[i] == gg })
			own := sc.Compare(tm, pool(grp, c))
			pSame = append(pSame, own.Fused)
			if grp == "owner" {
				probs = append(probs, sprintf2(c.f.Pros.Speech, sc.Cal.Prob(own.Fused)))
			}
			for other, op := range pools {
				if other != grp {
					pDiff = append(pDiff, sc.Compare(tm, op).Fused)
				}
			}
		}
	}
	ep, _ := EER(pSame, pDiff)
	t.Logf("PIPELINE turn vs speaker (leave one out): same %s (n=%d), other speakers %s (n=%d), EER %.1f%%", ms(pSame), len(pSame), ms(pDiff), len(pDiff), 100*ep)
	t.Logf("PIPELINE owner turns against the owner's other turns (speech s → P same, default calibration): %s", strings.Join(probs, " "))
}

func sprintf2(a, b float64) string { return fmt.Sprintf("%.1f→%.2f", a, b) }

func realScores(t *testing.T, variant string, g *GMM, clips []*realClip) {
	type half struct {
		c  *realClip
		fr [][]float32
		mu [][]float64
		sv []float64
		ga Gauss
	}
	var hs []*half
	for _, c := range clips {
		for _, fr := range [][][]float32{c.a, c.b} {
			mu := g.Adapt(g.Stats(fr))
			hs = append(hs, &half{c: c, fr: fr, mu: mu, sv: g.Supervector(mu), ga: GaussOf(fr)})
		}
	}
	// cohort for s-norm: up to 40 halves, every group, one per clip
	cohort := func(excl ...string) []*half {
		var out []*half
		for i := 0; i < len(hs) && len(out) < 40; i += 2 {
			ok := true
			for _, e := range excl {
				if hs[i].c.group == e {
					ok = false
				}
			}
			if ok {
				out = append(out, hs[i])
			}
		}
		return out
	}
	type kind struct{ llr, snorm, cos, bic []float64 }
	res := map[string]*kind{}
	add := func(k string, a, b *half) {
		r := res[k]
		if r == nil {
			r = &kind{}
			res[k] = r
		}
		s := 0.5 * (g.LLR(b.fr, a.mu) + g.LLR(a.fr, b.mu))
		var mc, tc []float64
		for _, c := range cohort(a.c.group, b.c.group) {
			mc = append(mc, g.LLR(c.fr, a.mu))
			tc = append(tc, g.LLR(b.fr, c.mu))
		}
		r.llr = append(r.llr, s)
		r.snorm = append(r.snorm, SNorm(s, mc, tc))
		r.cos = append(r.cos, Cosine(a.sv, b.sv))
		r.bic = append(r.bic, -DeltaBIC(a.ga, b.ga)/(a.ga.N+b.ga.N))
	}
	for i := 0; i < len(hs); i += 2 {
		add("same:split", hs[i], hs[i+1])
	}
	for i := 0; i < len(hs); i += 2 {
		for j := i + 2; j < len(hs); j += 2 {
			a, b := hs[i], hs[j+1]
			if math.Abs(a.c.start.Sub(b.c.start).Seconds()) < 2 {
				continue // one transmission heard on two channels
			}
			switch {
			case a.c.group == b.c.group && (a.c.group == "nwr" || a.c.group == "uscg"):
				add("same:"+a.c.group, a, b)
			case a.c.group == b.c.group && a.c.group == "frs":
				add("frs-frs (unlabelled)", a, b)
			case a.c.group != b.c.group && !strings.HasPrefix(a.c.group, "air") || !strings.HasPrefix(b.c.group, "air"):
				if a.c.group != b.c.group {
					add("diff:"+pairName(a.c.group, b.c.group), a, b)
				}
			}
		}
	}
	keys := make([]string, 0, len(res))
	for k := range res {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sameAll, diffAll kind
	for _, k := range keys {
		r := res[k]
		if os.Getenv("SN_VOICE_DETAIL") != "" || strings.HasPrefix(variant, "CMN K=16 r=6") {
			t.Logf("%s %-22s n=%4d  LLR %s  s-norm %s  cos %s  −ΔBIC/N %s", variant, k, len(r.llr), ms(r.llr), ms(r.snorm), ms(r.cos), ms(r.bic))
		}
		if strings.HasPrefix(k, "same:") && k != "same:split" {
			sameAll.llr, sameAll.snorm, sameAll.cos, sameAll.bic = append(sameAll.llr, r.llr...), append(sameAll.snorm, r.snorm...), append(sameAll.cos, r.cos...), append(sameAll.bic, r.bic...)
		}
		if strings.HasPrefix(k, "diff:") {
			diffAll.llr, diffAll.snorm, diffAll.cos, diffAll.bic = append(diffAll.llr, r.llr...), append(diffAll.snorm, r.snorm...), append(diffAll.cos, r.cos...), append(diffAll.bic, r.bic...)
		}
	}
	split := res["same:split"]
	// fusion: s-norm plus the Gaussian similarity in units of 0.1
	for _, c := range []float64{0, 0.5, 1, 2, 4} {
		fuse := func(r *kind) []float64 {
			out := make([]float64, len(r.snorm))
			for i := range out {
				out[i] = r.snorm[i] + c*r.bic[i]/0.1
			}
			return out
		}
		e, _ := EER(fuse(&sameAll), fuse(&diffAll))
		var uscg []float64
		var dU []float64
		if r := res["same:uscg"]; r != nil {
			uscg = fuse(r)
		}
		for _, k := range keys {
			if strings.HasPrefix(k, "diff:") && strings.Contains(k, "uscg") {
				dU = append(dU, fuse(res[k])...)
			}
		}
		eu, _ := EER(uscg, dU)
		es, _ := EER(fuse(split), fuse(&diffAll))
		t.Logf("%s fused s-norm + %.1f·(−ΔBIC/N)/0.1: EER all cross-clip %.1f%%, Coast Guard only %.1f%% (%d same pairs), split halves %.1f%%", variant, c, 100*e, 100*eu, len(uscg), 100*es)
		if c == 0.5 {
			cal := FitCalib(fuse(&sameAll), fuse(&diffAll), DefaultCalib)
			t.Logf("%s fused calibration: A=%.2f B=%.2f", variant, cal.A, cal.B)
		}
	}
	for _, x := range []struct {
		name       string
		same, diff []float64
	}{{"LLR", sameAll.llr, diffAll.llr}, {"s-norm", sameAll.snorm, diffAll.snorm}, {"cosine", sameAll.cos, diffAll.cos}, {"−ΔBIC/N", sameAll.bic, diffAll.bic}} {
		e, thr := EER(x.same, x.diff)
		var sp []float64
		switch x.name {
		case "LLR":
			sp = split.llr
		case "s-norm":
			sp = split.snorm
		case "cosine":
			sp = split.cos
		default:
			sp = split.bic
		}
		e2, _ := EER(sp, x.diff)
		t.Logf("%s %-8s EER cross-clip same vs different: %.1f%% (threshold %.2f); split halves vs different: %.1f%%", variant, x.name, 100*e, thr, 100*e2)
		if x.name == "s-norm" {
			c := FitCalib(x.same, x.diff, DefaultCalib)
			t.Logf("%s calibration fitted on these pairs: A=%.2f B=%.2f", variant, c.A, c.B)
		}
	}
}

func pairName(a, b string) string {
	if strings.HasPrefix(a, "air") {
		a = "air"
	}
	if strings.HasPrefix(b, "air") {
		b = "air"
	}
	if a > b {
		a, b = b, a
	}
	return a + "/" + b
}

func ms(x []float64) string {
	if len(x) == 0 {
		return "—"
	}
	m := mean(x)
	var v float64
	for _, y := range x {
		v += (y - m) * (y - m)
	}
	return fmt.Sprintf("%6.2f±%5.2f", m, math.Sqrt(v/float64(len(x))))
}
