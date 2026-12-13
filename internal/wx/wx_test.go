package wx

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

type fixtureLine struct {
	ID       string    `json:"id"`
	Start    time.Time `json:"start"`
	FreqHz   int64     `json:"freq_hz"`
	Name     string    `json:"name"`
	Category string    `json:"category"`
	Text     string    `json:"text"`
}

// testdata/kwn35-2026-10-23.json is 246 real whisper transcripts of
// KWN35 (162.475 MHz, Morgantown WV) recorded by the scanner on
// 2026-10-22/23.
func loadFixture(t *testing.T) []fixtureLine {
	b, err := os.ReadFile("testdata/kwn35-2026-10-23.json")
	if err != nil {
		t.Fatal(err)
	}
	var ls []fixtureLine
	if err := json.Unmarshal(b, &ls); err != nil {
		t.Fatal(err)
	}
	return ls
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"Temperature 53 degrees, 2.44, relative humidity 71%.":  "Temperature 53 degrees, dew point 44, relative humidity 71%.",
		"For Saturday, mostly sunny. Eyes in the mid-60s.":      "For Saturday, mostly sunny. Highs in the mid-60s.",
		"Clarksburg, Sonny 53, Wheeling-Sani 56":                "Clarksburg, sunny 53, Wheeling sunny 56",
		"Sunrise today is at 7.38 am and sunset is at 6.29 pm.": "Sunrise today is at 7:38 am and sunset is at 6:29 pm.",
		"East winds surround five miles an hour.":               "East winds around five miles an hour.",
		"Wind column. Pressure 30.26 inches in rising.":         "Wind calm. Pressure 30.26 inches and rising.",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestParseObservation(t *testing.T) {
	heard := time.Date(2026, 10, 23, 15, 38, 34, 0, time.FixedZone("EDT", -4*3600))
	r := Parse("At 3 p.m. at Morgantown, it was sunny. Temperature 63 degrees, 2.43, relative humidity 48%. Wind calm. Pressure 30.32 inches and falling. Conditions around West Virginia, Clarksburg Sunny 63, Elk and Sunny 63, Bluefield Sunny 61", heard, "x")
	if len(r.Obs) == 0 || r.Obs[0].Regional {
		t.Fatalf("no home observation: %+v", r.Obs)
	}
	o := r.Obs[0]
	if o.Place != "Morgantown" || o.ObsTime.Hour() != 15 || *o.TempF != 63 || *o.DewF != 43 || *o.RH != 48 ||
		o.WindDir != "calm" || *o.PressureInHg != 30.32 || o.PressureTrend != "falling" || o.Sky != "sunny" {
		t.Errorf("observation %+v", o)
	}
	var places []string
	for _, o := range r.Obs[1:] {
		places = append(places, o.Place)
		if o.State != "West Virginia" {
			t.Errorf("%s state %q", o.Place, o.State)
		}
	}
	if len(places) < 2 {
		t.Errorf("roundup %v", places)
	}
}

func TestParseObservationPrecipitation(t *testing.T) {
	heard := time.Date(2026, 11, 27, 15, 11, 28, 0, time.FixedZone("EST", -5*3600))
	txt := "At 3 pm, at Morgantown, light rain and fog were reported. Temperature 38 degrees, dew point 34, relative humidity 85%. Wind southwest at 14 miles an hour, gusting to 22. Pressure 29.55 inches and rising. Once again, at Morgantown, 38 degrees with light rain and fog."
	r := Parse(txt, heard, "kwn35-3pm")
	if len(r.Obs) == 0 || r.Obs[0].Regional {
		t.Fatalf("expected home observation, got %+v", r.Obs)
	}
	o := r.Obs[0]
	if o.Place != "Morgantown" || o.ObsTime.Hour() != 15 || o.Sky != "light rain and fog" ||
		o.TempF == nil || *o.TempF != 38 || o.DewF == nil || *o.DewF != 34 || o.RH == nil || *o.RH != 85 ||
		o.WindDir != "SW" || o.WindMPH == nil || *o.WindMPH != 14 || o.PressureInHg == nil || *o.PressureInHg != 29.55 || o.PressureTrend != "rising" {
		t.Fatalf("unexpected observation: %+v", o)
	}

	rSnow := Parse("At 4 pm, at Morgantown, snow was falling. Temperature 31 degrees, dew point 28, relative humidity 88%.", heard.Add(time.Hour), "kwn35-4pm")
	if len(rSnow.Obs) == 0 || rSnow.Obs[0].Sky != "snow" || *rSnow.Obs[0].TempF != 31 {
		t.Fatalf("unexpected snow observation: %+v", rSnow.Obs)
	}

	rAgain := Parse("Once again, at Morgantown, 38 degrees with light rain and fog.", heard, "kwn35-again")
	if len(rAgain.Obs) != 1 || !rAgain.Obs[0].Regional || rAgain.Obs[0].Place != "Morgantown" || *rAgain.Obs[0].TempF != 38 || rAgain.Obs[0].Sky != "light rain and fog" {
		t.Fatalf("unexpected Once again fallback observation: %+v", rAgain.Obs)
	}
}

func TestFixture(t *testing.T) {
	ls := loadFixture(t)
	st := NewState(Station{Call: "KWN35", FreqHz: 162475000})
	cx := NewCodex()
	loc := time.FixedZone("EDT", -4*3600)
	nsent := 0
	for _, l := range ls {
		heard := l.Start.In(loc)
		r := Parse(l.Text, heard, l.ID)
		st.Merge(r, nil)
		nsent += len(r.Sentences)
		cx.Add(Line{ID: l.ID, Start: heard, FreqHz: l.FreqHz, Name: l.Name, Category: l.Category, Text: l.Text}, r.Sentences)
	}
	now := time.Date(2026, 10, 23, 15, 45, 0, 0, loc)
	v := st.View(now)
	b, _ := json.MarshalIndent(v, "", " ")
	os.WriteFile(os.TempDir()+"/wx-view.json", b, 0o644)

	if v.Current == nil || v.Current.Place != "Morgantown" || v.Current.ObsTime.Hour() != 15 || *v.Current.TempF != 63 {
		t.Errorf("current %+v", v.Current)
	}
	if len(v.History) < 10 {
		t.Errorf("only %d hourly observations", len(v.History))
	}
	for _, h := range v.History {
		t.Logf("obs %s %-10s %v°F dew %v rh %v wind %s %v p %v %s", h.ObsTime.Format("01-02 15:04"), h.Place, deref(h.TempF), deref(h.DewF), deref(h.RH), h.WindDir, deref(h.WindMPH), derefF(h.PressureInHg), h.PressureTrend)
	}
	if len(v.Regional) < 10 {
		t.Errorf("only %d roundup towns", len(v.Regional))
	}
	for _, o := range v.Regional {
		t.Logf("roundup %-14s %-14s %-14s %v", o.Place, o.State, o.Sky, deref(o.TempF))
	}
	if len(v.Forecast.Periods) < 8 {
		t.Errorf("only %d forecast periods", len(v.Forecast.Periods))
	}
	for _, p := range v.Forecast.Periods {
		t.Logf("fcst %s %-15s %v–%v pop %v wind %-18q sky %-22q partial=%v | %s", p.Date, p.Name, deref(p.TMinF), deref(p.TMaxF), deref(p.PoP), p.Wind, p.Sky, p.Partial, p.Text)
	}
	if v.Synopsis == nil {
		t.Error("no synopsis")
	} else {
		t.Logf("synopsis %q", v.Synopsis.Text)
	}
	if v.Climate == nil || v.Climate.HighF == nil || *v.Climate.HighF != 64 || *v.Climate.LowF != 35 {
		t.Errorf("climate %+v", v.Climate)
	} else {
		b, _ := json.Marshal(v.Climate)
		t.Logf("climate %s", b)
	}
	if v.Sun == nil || v.Sun.Sunrise != "7:38" || v.Sun.Sunset != "18:29" {
		t.Errorf("sun %+v", v.Sun)
	}
	for _, r := range v.Rivers {
		t.Logf("river %-16s %-14s %.1f ft", r.Gauge, r.River, r.StageFt)
	}
	t.Logf("zone %q office %q power %d quiet %v alerts %d", v.Forecast.Zone, v.Station.Office, v.Station.PowerW, v.Quiet != nil, len(v.Alerts))

	all := make([]Entry, 0, len(cx.entries))
	for i := len(cx.entries) - 1; i >= 0; i-- {
		all = append(all, *cx.entries[i])
	}
	kinds := map[string]int{}
	for _, e := range all {
		kinds[e.Kind]++
	}
	t.Logf("codex: %d sentences → %d entries %v", nsent, len(all), kinds)
	if len(all) == 0 || len(all) > nsent/2 {
		t.Errorf("codex coalesced %d sentences into %d entries", nsent, len(all))
	}
	for _, e := range all[:min(15, len(all))] {
		t.Logf("  %s ×%-3d %-9s %s", e.FirstHeard.Format("15:04"), e.Count, e.Kind, e.Text)
	}
}

func deref(p *int) any {
	if p == nil {
		return "-"
	}
	return *p
}

func derefF(p *float64) any {
	if p == nil {
		return "-"
	}
	return *p
}
