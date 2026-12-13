package main

import (
	"fmt"
	"math"
	"sort"
)

// Call signs as speaker hints. A ham who says "this is KD8ABC" has very
// likely just named themselves, so the call heard in a turn becomes a
// suggestion beside the voice match ("probably KD8ABC, 80%"). It is only
// ever a hint: nothing is named or assigned from it, the owner decides.
//
// Which call is the speaker's: one said after "this is" / "de", or one
// closing the transmission ("... KD8ABC clear"), counts fully; a call
// with no telling words around it counts half; the station being called
// ("N8XYZ, this is ...") and the repeater's own ID don't count.

type spkCall struct {
	Call       string  `json:"call"`
	Confidence float64 `json:"confidence"`
	Name       string  `json:"name,omitempty"` // as on the licence
	City       string  `json:"city,omitempty"`
	State      string  `json:"state,omitempty"`
	Licensed   bool    `json:"licensed"`
	Why        string  `json:"why"`
	N          int     `json:"n,omitempty"`  // speaker summaries: clips it was heard in
	Of         int     `json:"of,omitempty"` // ... out of
}

func callRoleWeight(role string) float64 {
	switch role {
	case "own":
		return 1
	case "":
		return 0.5
	}
	return 0 // called, repeater
}

// callHintForTurn: the speaker's own call in one turn of a hit, if one
// was heard with enough confidence. segs is the number of turns in the
// clip; with more than one, only calls said inside this turn count.
func callHintForTurn(t *spkTurn, h Hit, segs int) *spkCall {
	var best *spkCall
	bs := 0.0
	for _, c := range h.Calls {
		w := callRoleWeight(c.Role)
		if w == 0 {
			continue
		}
		if segs > 1 && c.AtS != nil && (*c.AtS < t.T0-0.5 || *c.AtS > t.T1+0.5) {
			continue
		}
		sc := c.Confidence * w
		if !c.Licensed {
			sc *= 0.5
		}
		if sc > bs {
			bs = sc
			why := "said “this is " + c.Call + "” in this clip"
			if c.Role == "" {
				why = c.Call + " was heard in this clip"
			}
			best = &spkCall{Call: c.Call, Name: c.Name, City: c.City, State: c.State, Licensed: c.Licensed, Why: why}
		}
	}
	if best == nil || bs < 0.3 {
		return nil
	}
	best.Confidence = math.Round(bs*100) / 100
	return best
}

// callHintsLocked: the calls heard across a speaker's turns, as votes.
// A call is suggested when it carries most of the weight and was heard
// more than once or very clearly once. Best first, at most three.
func (sp *spkHub) callHintsLocked(p *spkProfile, hits map[string]Hit) []spkCall {
	type vote struct {
		h   spkCall
		sum float64
		n   int
	}
	votes := map[string]*vote{}
	segs := sp.segsLocked()
	turns := 0
	var total float64
	for _, t := range sp.st.Turns {
		if sp.resolveLocked(t.Speaker) != p || t.NotVoice || t.EchoOf != "" {
			continue
		}
		turns++
		h, ok := hits[t.Hit]
		if !ok {
			continue
		}
		c := callHintForTurn(t, h, segs[t.Hit])
		if c == nil {
			continue
		}
		v := votes[c.Call]
		if v == nil {
			v = &vote{h: *c}
			votes[c.Call] = v
		}
		v.sum += c.Confidence
		v.n++
		total += c.Confidence
	}
	var out []spkCall
	for _, v := range votes {
		share := v.sum / total
		conf := share * (1 - math.Exp(-1.2*v.sum))
		if conf < 0.3 {
			continue
		}
		h := v.h
		h.Confidence, h.N, h.Of = math.Round(conf*100)/100, v.n, turns
		h.Why = fmt.Sprintf("heard as their call in %d of %d clip%s", v.n, turns, plS(turns))
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Confidence > out[j].Confidence })
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

func plS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
