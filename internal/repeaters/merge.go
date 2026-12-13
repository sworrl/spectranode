package repeaters

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Source names, and the order they are trusted in when they disagree:
// a frequency coordinator's own file first (it is the authority for its
// region), then RepeaterBook (curated, dated), then OpenStreetMap (mapped
// sites: best for WHERE, thin on the rest), then HearHam (community list,
// positions stated to be approximate).
const (
	SrcCoordinator  = "coordinator"
	SrcRepeaterBook = "repeaterbook"
	SrcOSM          = "osm"
	SrcHearHam      = "hearham"
)

var priority = map[string]int{SrcCoordinator: 0, SrcRepeaterBook: 1, SrcOSM: 2, SrcHearHam: 3}

func prio(src string) int {
	if strings.HasPrefix(src, SrcCoordinator) {
		return 0
	}
	if p, ok := priority[src]; ok {
		return p
	}
	return 9
}

// Matching thresholds.
const (
	freqTolHz = 2500 // same output (and input) within ±2.5 kHz
	nearKm    = 3.0  // same site
	// A listing at a city centre and one at the hilltop can be well apart;
	// with the same call sign and one position marked approximate, still
	// the same repeater.
	approxSameCallKm = 30.0
)

func distKm(lat1, lon1, lat2, lon2 float64) float64 {
	r := math.Pi / 180
	a := math.Pow(math.Sin((lat2-lat1)*r/2), 2) + math.Cos(lat1*r)*math.Cos(lat2*r)*math.Pow(math.Sin((lon2-lon1)*r/2), 2)
	return 12742 * math.Asin(math.Min(1, math.Sqrt(a)))
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func baseCall(c string) string {
	c = strings.ToUpper(strings.TrimSpace(c))
	if i := strings.IndexAny(c, "/- "); i > 0 {
		c = c[:i]
	}
	return c
}

// why returns the reason two single-source rows are the same repeater, or
// "" if they are not.
func why(a, b *Repeater) string {
	if abs64(a.OutputHz-b.OutputHz) > freqTolHz || abs64(a.InputHz-b.InputHz) > freqTolHz {
		return ""
	}
	if !a.HasLoc || !b.HasLoc {
		return ""
	}
	sameCall := a.Call != "" && baseCall(a.Call) == baseCall(b.Call)
	toneOK := a.ToneEncode == nil || b.ToneEncode == nil || a.ToneEncode.Equal(b.ToneEncode)
	if !toneOK && !sameCall {
		return "" // different tones and nothing else tying them: two machines
	}
	d := distKm(a.Lat, a.Lon, b.Lat, b.Lon)
	switch {
	case d <= nearKm:
		return fmt.Sprintf("same frequencies, %.1f km apart", d)
	case sameCall && d <= approxSameCallKm && (a.LocPrecision == "approx" || b.LocPrecision == "approx"):
		return fmt.Sprintf("same frequencies and call, %.1f km apart with an approximate position", d)
	}
	return ""
}

// MergeStats reports a Merge.
type MergeStats struct {
	Input   int            `json:"input"`   // single-source rows
	Output  int            `json:"output"`  // repeaters after merging
	Merged  int            `json:"merged"`  // rows folded into another
	Groups  map[string]int `json:"groups"`  // "hearham+osm" → count of merged groups
	Reasons map[string]int `json:"reasons"` // why rows matched
}

// Merge folds single-source rows that describe the same repeater into one
// record. Two rows from the same source are never merged (a source listing
// two machines is believed). Deterministic: rows are visited in a fixed
// order and every choice has a tie-breaker.
func Merge(rows []Repeater) ([]Repeater, MergeStats) {
	st := MergeStats{Input: len(rows), Groups: map[string]int{}, Reasons: map[string]int{}}
	rs := make([]Repeater, len(rows))
	copy(rs, rows)
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].OutputHz != rs[j].OutputHz {
			return rs[i].OutputHz < rs[j].OutputHz
		}
		if pi, pj := prio(rs[i].Sources[0].Source), prio(rs[j].Sources[0].Source); pi != pj {
			return pi < pj
		}
		return rs[i].ID < rs[j].ID
	})
	parent := make([]int, len(rs))
	srcs := make([]map[string]bool, len(rs))
	for i := range rs {
		parent[i] = i
		srcs[i] = map[string]bool{rs[i].Sources[0].Source: true}
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for i := range rs {
		for j := i + 1; j < len(rs) && rs[j].OutputHz-rs[i].OutputHz <= freqTolHz; j++ {
			ri, rj := find(i), find(j)
			if ri == rj {
				continue
			}
			// Never put two rows of one source in a group.
			clash := false
			for s := range srcs[rj] {
				if srcs[ri][s] {
					clash = true
				}
			}
			if clash {
				continue
			}
			w := why(&rs[i], &rs[j])
			if w == "" {
				continue
			}
			st.Reasons[strings.SplitN(w, ",", 2)[0]]++
			if ri > rj {
				ri, rj = rj, ri
			}
			parent[rj] = ri
			for s := range srcs[rj] {
				srcs[ri][s] = true
			}
		}
	}
	groups := map[int][]int{}
	var roots []int
	for i := range rs {
		r := find(i)
		if _, ok := groups[r]; !ok {
			roots = append(roots, r)
		}
		groups[r] = append(groups[r], i)
	}
	out := make([]Repeater, 0, len(roots))
	for _, r := range roots {
		g := groups[r]
		if len(g) == 1 {
			one := rs[g[0]]
			one.Members = []string{one.ID}
			out = append(out, one)
			continue
		}
		members := make([]*Repeater, len(g))
		for k, i := range g {
			members[k] = &rs[i]
		}
		m := combine(members)
		st.Merged += len(g) - 1
		var names []string
		for _, s := range m.Sources {
			names = append(names, s.Source)
		}
		sort.Strings(names)
		st.Groups[strings.Join(names, "+")]++
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OutputHz != out[j].OutputHz {
			return out[i].OutputHz < out[j].OutputHz
		}
		return out[i].ID < out[j].ID
	})
	st.Output = len(out)
	return out, st
}

// combine builds one record from rows of different sources. Each field
// comes from the most trusted source that has it; location prefers a
// surveyed site over an approximate one. Every source's value is kept in
// Provenance, and fields that disagree are listed in Conflicts.
func combine(g []*Repeater) Repeater {
	sort.SliceStable(g, func(i, j int) bool { return prio(g[i].Sources[0].Source) < prio(g[j].Sources[0].Source) })
	m := *g[0]
	m.Sources, m.Members, m.Provenance = nil, nil, map[string][]FieldValue{}
	m.Linked, m.Notes = nil, ""
	for _, r := range g {
		m.Sources = append(m.Sources, r.Sources...)
		m.Members = append(m.Members, r.ID)
	}
	// Field by field: the first (most trusted) non-empty value wins.
	pick := func(name string, get func(*Repeater) string, set func(*Repeater)) {
		var vals []FieldValue
		distinct := map[string]bool{}
		chosen := false
		for _, r := range g {
			v := get(r)
			if v == "" {
				continue
			}
			vals = append(vals, FieldValue{Source: r.Sources[0].Source, Value: v})
			distinct[v] = true
			if !chosen {
				set(r)
				chosen = true
			}
		}
		if len(vals) > 0 {
			m.Provenance[name] = vals
		}
		if len(distinct) > 1 {
			m.Conflicts = append(m.Conflicts, name)
		}
	}
	pick("output", func(r *Repeater) string { return fmtMHz(r.OutputHz) }, func(r *Repeater) { m.OutputHz = r.OutputHz })
	pick("input", func(r *Repeater) string { return fmtMHz(r.InputHz) }, func(r *Repeater) { m.InputHz = r.InputHz })
	pick("tone_encode", func(r *Repeater) string { return r.ToneEncode.String() }, func(r *Repeater) { m.ToneEncode = r.ToneEncode })
	pick("tone_decode", func(r *Repeater) string { return r.ToneDecode.String() }, func(r *Repeater) { m.ToneDecode = r.ToneDecode })
	pick("call", func(r *Repeater) string { return r.Call }, func(r *Repeater) { m.Call = r.Call })
	pick("city", func(r *Repeater) string { return r.City }, func(r *Repeater) { m.City = r.City })
	pick("state", func(r *Repeater) string { return r.State }, func(r *Repeater) { m.State = r.State })
	pick("site", func(r *Repeater) string { return r.Site }, func(r *Repeater) { m.Site = r.Site })
	pick("status", func(r *Repeater) string {
		if r.Status == "unknown" {
			return ""
		}
		return r.Status
	}, func(r *Repeater) { m.Status = r.Status })
	pick("use", func(r *Repeater) string {
		if r.Use == "unknown" {
			return ""
		}
		return r.Use
	}, func(r *Repeater) { m.Use = r.Use })
	pick("modes", func(r *Repeater) string { return strings.Join(r.Modes, "/") }, func(r *Repeater) { m.Modes, m.Analog, m.Narrow = r.Modes, r.Analog, r.Narrow })
	pick("erp_w", func(r *Repeater) string { return num(r.ERPW) }, func(r *Repeater) { m.ERPW = r.ERPW })
	pick("antenna_agl_m", func(r *Repeater) string { return num(r.AntennaAGLm) }, func(r *Repeater) { m.AntennaAGLm = r.AntennaAGLm })
	pick("antenna_amsl_m", func(r *Repeater) string { return num(r.AntennaAMSLm) }, func(r *Repeater) { m.AntennaAMSLm = r.AntennaAMSLm })
	if m.Status == "" {
		m.Status = "unknown"
	}
	if m.Use == "" {
		m.Use = "unknown"
	}
	// Position: a surveyed site beats any approximate one; then trust order.
	loc := g[0]
	for _, r := range g {
		if r.LocPrecision == "site" && loc.LocPrecision != "site" {
			loc = r
		}
	}
	m.Lat, m.Lon, m.HasLoc, m.LocPrecision = loc.Lat, loc.Lon, loc.HasLoc, loc.LocPrecision
	var lv []FieldValue
	for _, r := range g {
		lv = append(lv, FieldValue{Source: r.Sources[0].Source, Value: fmt.Sprintf("%.5f,%.5f (%s)", r.Lat, r.Lon, r.LocPrecision)})
	}
	m.Provenance["location"] = lv
	// Links and notes are additive.
	seen := map[string]bool{}
	var notes []string
	for _, r := range g {
		for _, l := range r.Linked {
			if !seen[l] {
				seen[l] = true
				m.Linked = append(m.Linked, l)
			}
		}
		if r.Notes != "" {
			notes = append(notes, r.Sources[0].Source+": "+r.Notes)
		}
	}
	m.Notes = strings.Join(notes, " | ")
	m.ID = g[0].ID
	return m
}

func num(v float64) string {
	if v == 0 {
		return ""
	}
	return fmt.Sprintf("%g", math.Round(v*10)/10)
}
