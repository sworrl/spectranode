package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Real sightings, by hand: SN_SENSOR_EVAL=/data/scanner/sensors go test -run SensorLocateReal -v
func TestSensorLocateReal(t *testing.T) {
	dir := os.Getenv("SN_SENSOR_EVAL")
	if dir == "" {
		t.Skip("set SN_SENSOR_EVAL to the sensors directory")
	}
	tmp := t.TempDir()
	b, err := os.ReadFile(filepath.Join(dir, "sensors.json"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(tmp, "sensors.json"), b, 0o644)
	st := newSensorStore(tmp)
	counts := map[string]int{}
	for k := range st.byID {
		f, _ := st.locate(k)
		counts[f.Status]++
		if counts[f.Status] <= 3 {
			t.Logf("%s: %s %s (sightings %d, spots %d)", k, f.Status, f.Reason, f.Sightings, f.Spots)
		}
	}
	t.Logf("%v", counts)
}
