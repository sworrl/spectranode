package rfpath

import (
	"bufio"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

// NTIA's own point-to-point regression cases (github.com/NTIA/itm, p2p.csv
// with the terrain in pfls.csv), expected loss to 0.01 dB.
func TestITMNTIACases(t *testing.T) {
	rows := func(path string) [][]float64 {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var out [][]float64
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var r []float64
			for _, s := range strings.Split(sc.Text(), ",") {
				v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if err != nil {
					r = nil
					break
				}
				r = append(r, v)
			}
			if r != nil {
				out = append(out, r)
			}
		}
		return out
	}
	cases, pfls := rows("testdata/itm-p2p.csv"), rows("testdata/itm-pfls.csv")
	if len(cases) != len(pfls) || len(cases) == 0 {
		t.Fatalf("%d cases, %d profiles", len(cases), len(pfls))
	}
	for i, c := range cases {
		// h_tx,h_rx,epsilon,sigma,N_0,f,pol,climate,time,location,situation,mdvar,A
		par := ITMParams{Epsilon: c[2], Sigma: c[3], N0: c[4], Pol: int(c[6]), Climate: int(c[7]), Time: c[8], Location: c[9], Situation: c[10], MDVar: int(c[11])}
		r, err := ITMP2P(c[0], c[1], pfls[i], c[5], par)
		if err != nil {
			t.Errorf("case %d: %v", i, err)
			continue
		}
		if math.Abs(r.LossDB-c[12]) > 0.006 {
			t.Errorf("case %d (%.0f MHz, %.1f km): loss %.3f dB, NTIA %.2f", i, c[5], pfls[i][0]*pfls[i][1]/1000, r.LossDB, c[12])
		} else {
			t.Logf("case %d: %.0f MHz %.1f km %s: %.2f dB (NTIA %.2f)", i, c[5], pfls[i][0]*pfls[i][1]/1000, r.Mode, r.LossDB, c[12])
		}
	}
}

// Over flat ground well inside the horizon ITM is close to free space
// plus two-ray ground reflection; far past it, much more.
func TestITMFlat(t *testing.T) {
	flat := func(km float64) []float64 {
		n := int(km * 10)
		p := make([]float64, n+3)
		p[0], p[1] = float64(n), 100
		return p
	}
	r, err := ITMP2P(30, 10, flat(5), 162.475, DefaultITM())
	if err != nil {
		t.Fatal(err)
	}
	if r.Mode != "line of sight" || math.Abs(r.ExcessDB) > 12 {
		t.Errorf("5 km flat: %s, excess %.1f dB", r.Mode, r.ExcessDB)
	}
	far, err := ITMP2P(30, 10, flat(80), 162.475, DefaultITM())
	if err != nil {
		t.Fatal(err)
	}
	if far.Mode == "line of sight" || far.ExcessDB < 20 {
		t.Errorf("80 km flat: %s, excess %.1f dB", far.Mode, far.ExcessDB)
	}
	t.Logf("5 km: %s %.1f dB over free space; 80 km: %s %.1f dB", r.Mode, r.ExcessDB, far.Mode, far.ExcessDB)
}
