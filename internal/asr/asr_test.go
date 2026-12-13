package asr

import (
	"math"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"Highs in the mid-60s. East winds around 5 mph.": "highs in the mid sixties east winds around five miles an hour",
		".TONIGHT...Clear. Lows in the upper 30s.":       "tonight clear lows in the upper thirties",
		"Pressure 30.44 inches, relative humidity 79%.":  "pressure thirty point four four inches relative humidity seventy nine percent",
		"At 7 a.m. at Morgantown, it was clear.":         "at seven am at morgantown it was clear",
		"Highs around 70. Don't":                         "highs around seventy don t",
		"KWN35 on 162.475":                               "kwn35 on one hundred sixty two point four seven five",
		"Highs in the mid sixties":                       "highs in the mid sixties",
		"Lows in the 40s":                                "lows in the forties",
		"winds 15 to 25 mph":                             "winds fifteen to twenty five miles an hour",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSpanErrors(t *testing.T) {
	ref := Words("Patchy fog this morning. Mostly sunny. Highs in the mid 60s.")
	// the clip starts early and stops late; one substitution, one insertion
	hyp := Words("which of next week. For today, Apache fog this morning. Mostly sunny, sunny. Highs in the mid-60s. East winds")
	n, ops := SpanErrors(ref, hyp)
	if n != 2 {
		t.Fatalf("edits = %d (%v), want 2", n, ops)
	}
	if ops[0].Ref != "patchy" || ops[0].Hyp != "apache" {
		t.Errorf("first op %+v, want patchy→apache", ops[0])
	}
	if n, _ := SpanErrors(ref, ref); n != 0 {
		t.Errorf("identical: %d edits", n)
	}
	if n, _ := SpanErrors(ref, nil); n != len(ref) {
		t.Errorf("empty hyp: %d edits, want %d", n, len(ref))
	}
	rs, re, _, _, _ := LocalAlign(Words("a b c patchy fog this morning mostly sunny x y z"), Words("q patchy fog this morning mostly sunny r"))
	if rs != 3 || re != 9 {
		t.Errorf("local align ref span %d..%d, want 3..9", rs, re)
	}
}

func TestCompressionAndDeloop(t *testing.T) {
	loop := "All stations, all stations, all stations, all stations, all stations. Good luck to our higher valley, good luck to our higher valley, good luck to our higher valley"
	if r := CompressionRatio(loop); r < 2.4 {
		t.Errorf("looping text ratio %.2f, want > 2.4", r)
	}
	if r := CompressionRatio("For today, patchy fog this morning. Mostly sunny. Highs in the mid 60s."); r > 2.4 {
		t.Errorf("plain text ratio %.2f, want < 2.4", r)
	}
	got := Deloop(loop)
	if strings.Count(strings.ToLower(got), "all stations") != 1 || strings.Count(strings.ToLower(got), "good luck") != 1 {
		t.Errorf("Deloop = %q", got)
	}
	if s := "the the cat"; Deloop(s) != s {
		t.Errorf("two repeats should stay: %q", Deloop(s))
	}
}

func seg(text string, logp, nosp float64, ps ...float64) Segment {
	s := Segment{Text: text, Start: 0, End: 2, AvgLogprob: logp, NoSpeechProb: nosp}
	for i, w := range strings.Fields(text) {
		p := 0.9
		if i < len(ps) {
			p = ps[i]
		}
		s.Words = append(s.Words, Word{Word: " " + w, P: p})
	}
	return s
}

func TestFilter(t *testing.T) {
	th := DefaultThresholds
	// silence the decoder knows is silence
	text, q := Filter(Result{Text: " Thank you.", Segments: []Segment{seg(" Thank you.", -1.3, 0.8)}}, th)
	if text != "" || q.Verdict != "dropped" {
		t.Errorf("silence: %q %+v", text, q)
	}
	// a stock phrase the decoder is unsure of
	text, q = Filter(Result{Segments: []Segment{seg(" Thank you.", -0.7, 0.1)}}, th)
	if text != "" || q.Verdict != "dropped" {
		t.Errorf("stock phrase: %q %+v", text, q)
	}
	// ...but a confident "okay" on a radio stays
	text, _ = Filter(Result{Segments: []Segment{seg(" Okay.", -0.1, 0.05)}}, th)
	if text != "Okay." {
		t.Errorf("confident okay dropped: %q", text)
	}
	// always-stock phrases go regardless
	if text, _ = Filter(Result{Segments: []Segment{seg(" Thanks for watching!", -0.1, 0.01)}}, th); text != "" {
		t.Errorf("thanks for watching kept: %q", text)
	}
	// real speech is untouched and scored
	text, q = Filter(Result{Segments: []Segment{seg(" Highs in the mid 60s. Apache fog.", -0.3, 0.02, 0.9, 0.9, 0.9, 0.9, 0.9, 0.2, 0.9)}}, th)
	if text != "Highs in the mid 60s. Apache fog." || q.Verdict != "ok" {
		t.Errorf("speech: %q %+v", text, q)
	}
	if len(q.Uncertain) != 1 || q.Uncertain[0] != "Apache" {
		t.Errorf("uncertain = %v, want [Apache]", q.Uncertain)
	}
	want := math.Exp((6*math.Log(0.9) + math.Log(0.2)) / 7)
	if math.Abs(q.Confidence-want) > 0.002 {
		t.Errorf("confidence %.3f, want %.3f", q.Confidence, want)
	}
	// tags only
	if text, q = Filter(Result{Segments: []Segment{seg(" [BLANK_AUDIO]", -0.2, 0.9)}}, th); text != "" || q.Verdict != "empty" {
		t.Errorf("tags: %q %+v", text, q)
	}
}

func TestMergeWords(t *testing.T) {
	ws := mergeWords([]Word{{Word: " Morg", P: 0.86}, {Word: "ant", P: 0.81}, {Word: "own", P: 0.99}, {Word: ",", P: 0.95}, {Word: " Fair", P: 0.9}})
	if len(ws) != 2 || ws[0].Word != "Morgantown" || math.Abs(ws[0].P-0.81) > 1e-9 {
		t.Errorf("merge = %+v", ws)
	}
}

func TestPhonetics(t *testing.T) {
	got, fx := Phonetics("This is kilo delta eight alpha bravo charlie, over.")
	if got != "This is KD8ABC, over." || len(fx) != 1 {
		t.Errorf("Phonetics = %q %v", got, fx)
	}
	// ordinary words that happen to be in the alphabet aren't a call
	if got, _ := Phonetics("I'll meet you at the hotel at one five"); got != "I'll meet you at the hotel at one five" {
		t.Errorf("non-call changed: %q", got)
	}
}

func TestCallsigns(t *testing.T) {
	got, fx := Callsigns("This is NOAA weather radio, KWM35, operating on 162.475 MHz", []string{"KWN35"})
	if got != "This is NOAA weather radio, KWN35, operating on 162.475 MHz" || len(fx) != 1 {
		t.Errorf("Callsigns = %q %v", got, fx)
	}
	got, _ = Callsigns("KD8 ABC here", []string{"KD8ABC"})
	if got != "KD8ABC here" {
		t.Errorf("spacing: %q", got)
	}
	// two characters off: left alone
	if got, _ := Callsigns("W8ZZZ", []string{"KD8ABC"}); got != "W8ZZZ" {
		t.Errorf("far call changed: %q", got)
	}
}

func TestWAVRoundTrip(t *testing.T) {
	x := []float32{0, 0.5, -0.5, 0.25}
	y, rate, err := DecodeWAV(EncodeWAV(x, 16000))
	if err != nil || rate != 16000 || len(y) != 4 {
		t.Fatal(err, rate, len(y))
	}
	for i := range x {
		if math.Abs(float64(x[i]-y[i])) > 1e-4 {
			t.Errorf("sample %d: %v vs %v", i, x[i], y[i])
		}
	}
}
