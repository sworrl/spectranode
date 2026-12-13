package stations

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sworrl/spectranode/internal/terrain"
)

// TestRealBuild builds the full catalogue from real cached files. Skipped
// unless STATIONS_REAL_DIR names a directory holding fcc/ (the scanner's
// freqdb/raw/fcc). It writes catalogue.json.gz there.
//
//	STATIONS_FORMATS=1        fetch what the Wikipedia cache lacks (network)
//	STATIONS_OFFLINE=1        caches only
//	STATIONS_TERRAIN=<dir>    also profile every station within 150 km of the
//	                          receive position, writing reach-cache.json.gz
//	STATIONS_RESOLVE=host=ip,...  connect these hosts to fixed addresses, for
//	                          a network whose DNS filter answers them with a
//	                          block page
func TestRealBuild(t *testing.T) {
	dir := os.Getenv("STATIONS_REAL_DIR")
	if dir == "" {
		t.Skip("STATIONS_REAL_DIR not set")
	}
	o := Options{FCCDir: filepath.Join(dir, "fcc"), CacheDir: dir, Formats: os.Getenv("STATIONS_FORMATS") == "1",
		Offline: os.Getenv("STATIONS_OFFLINE") == "1", Log: func(f string, a ...any) { t.Logf(f, a...) }}
	if pins := os.Getenv("STATIONS_RESOLVE"); pins != "" {
		m := map[string]string{}
		for _, p := range strings.Split(pins, ",") {
			if h, ip, ok := strings.Cut(p, "="); ok {
				m[h] = ip
			}
		}
		var d net.Dialer
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if h, port, err := net.SplitHostPort(addr); err == nil {
				if ip, ok := m[h]; ok {
					addr = net.JoinHostPort(ip, port)
				}
			}
			return d.DialContext(ctx, network, addr)
		}
		o.Client = &http.Client{Timeout: 3 * time.Minute, Transport: tr}
	}
	t0 := time.Now()
	c, err := Build(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(t0)
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("Build: %d rows in %s, heap after GC %.0f MB", c.Len(), took.Round(time.Millisecond), float64(ms.HeapAlloc)/1e6)

	type agg struct{ n, fmt, pi, rb int }
	by := map[string]*agg{}
	for _, s := range c.All() {
		k := s.Country + " " + s.Service
		if by[k] == nil {
			by[k] = &agg{}
		}
		a := by[k]
		a.n++
		if s.Format != "" {
			a.fmt++
		}
		if s.PI != "" {
			a.pi++
		}
		if s.RadioBrowser != nil {
			a.rb++
		}
	}
	var keys []string
	for k := range by {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return by[keys[i]].n > by[keys[j]].n })
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-8s %8s %8s %6s %8s %8s\n", "", "rows", "format", "%", "with PI", "stream")
	for i, k := range keys {
		a := by[k]
		if i >= 14 {
			break
		}
		fmt.Fprintf(&b, "%-8s %8d %8d %5.1f%% %8d %8d\n", k, a.n, a.fmt, 100*float64(a.fmt)/float64(a.n), a.pi, a.rb)
	}
	t.Log(b.String())
	for _, s := range c.Sources() {
		t.Logf("source %q (%s): %d, fetched %s %s %s", s.Name, s.Licence, s.Count, s.Fetched.Format(time.RFC3339), s.Note, s.Error)
	}

	out := filepath.Join(dir, "catalogue.json.gz")
	if err := c.Save(out); err != nil {
		t.Fatal(err)
	}
	t0 = time.Now()
	c2, err := Load(out)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(out)
	t.Logf("Load: %s (%.1f MB on disk)", time.Since(t0).Round(time.Millisecond), float64(fi.Size())/1e6)

	t0 = time.Now()
	var near []Located
	const reps = 50
	for i := 0; i < reps; i++ {
		near = c2.Near(rxLat, rxLon, 150, nil, 0)
	}
	t.Logf("Near(150 km, FM/FX/FL): %d stations, %s per query", len(near), (time.Since(t0) / reps).Round(time.Microsecond))
	for _, l := range near[:min(12, len(near))] {
		rb := ""
		if l.RadioBrowser != nil {
			rb = " stream:" + l.RadioBrowser.Name
		}
		t.Logf("  %-8s %-3s %6.1f %5.1f km %3.0f deg score %5.1f %-10s pi %s  %s / %s%s", l.Call, l.Service, float64(l.KHz)/1000,
			l.DistanceKm, l.BearingDeg, l.Score, l.Reach.Verdict, l.PI, l.Format, l.Genre, rb)
	}
	for _, q := range []string{"WVAQ", "101.9", "country"} {
		t0 = time.Now()
		r := c2.Search(q, rxLat, rxLon, 5)
		t.Logf("Search(%q): %d in %s, first %v", q, len(r), time.Since(t0).Round(time.Microsecond), calls(r))
	}

	if td := os.Getenv("STATIONS_TERRAIN"); td != "" {
		dem := terrain.New(td)
		dem.Offline = o.Offline
		rc, err := OpenReachCache(filepath.Join(dir, "reach-cache.json.gz"))
		if err != nil {
			t.Log(err)
		}
		st, err := rc.AssessNear(context.Background(), dem, c2, rxLat, rxLon, 150, func(done, total int) {
			if done%100 == 0 {
				t.Logf("  reach %d/%d", done, total)
			}
		})
		t.Logf("AssessNear: %+v err=%v", st, err)
		c2.SetReachCache(rc)
		verd := map[string]int{}
		for _, l := range c2.Near(rxLat, rxLon, 150, nil, 0) {
			verd[l.Reach.Verdict+" / "+l.Reach.Terrain]++
		}
		t.Logf("verdicts within 150 km: %v", verd)
		for _, l := range c2.Near(rxLat, rxLon, 150, nil, 15) {
			p, loss, fr := 0.0, 0.0, 0.0
			if l.Reach.PredictedDBuV != nil {
				p = *l.Reach.PredictedDBuV
			}
			if l.Reach.TerrainLossDB != nil {
				loss = *l.Reach.TerrainLossDB
			}
			if l.Reach.Fresnel != nil {
				fr = *l.Reach.Fresnel
			}
			t.Logf("  %-8s %5.1f km %-10s %5.1f dBuV  %-18s loss %4.1f dB fresnel %5.2f", l.Call, l.DistanceKm, l.Reach.Verdict, p, l.Reach.Terrain, loss, fr)
		}
	}
}
