// Package gpsd reads position fixes from a gpsd daemon over its JSON
// protocol (TCP port 2947). gpsd itself runs on the host so ultrafeeder,
// node-agent and anything else can share one USB GPS.
package gpsd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"time"
)

// Fix is the latest position report.
type Fix struct {
	Time     time.Time `json:"time"`
	Mode     int       `json:"mode"` // 0/1 = no fix, 2 = 2D, 3 = 3D
	Lat      float64   `json:"lat"`
	Lon      float64   `json:"lon"`
	AltM     float64   `json:"alt_m"`
	SpeedMPS float64   `json:"speed_mps"`
	TrackDeg float64   `json:"track_deg"`
	EPHm     float64   `json:"eph_m,omitempty"` // horizontal error estimate
	SatsUsed int       `json:"sats_used"`
	SatsSeen int       `json:"sats_seen"`
}

func (f Fix) Valid() bool { return f.Mode >= 2 }

type report struct {
	Class  string  `json:"class"`
	Mode   int     `json:"mode"`
	Time   string  `json:"time"`
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Alt    float64 `json:"alt"`    // gpsd < 3.20
	AltMSL float64 `json:"altMSL"` // gpsd ≥ 3.20
	Speed  float64 `json:"speed"`
	Track  float64 `json:"track"`
	EPH    float64 `json:"eph"`
	USat   *int    `json:"uSat"`
	NSat   *int    `json:"nSat"`
	Sats   []struct {
		Used bool `json:"used"`
	} `json:"satellites"`
}

// Watch streams fixes to fn until ctx ends, reconnecting as needed.
// fn is called on every TPV report.
func Watch(ctx context.Context, addr string, log *slog.Logger, fn func(Fix)) {
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		err := session(ctx, addr, fn)
		if ctx.Err() != nil {
			return
		}
		log.Warn("gpsd session ended", "addr", addr, "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func session(ctx context.Context, addr string, fn func(Fix)) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if _, err := conn.Write([]byte(`?WATCH={"enable":true,"json":true};` + "\n")); err != nil {
		return err
	}
	var fix Fix
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		conn.SetReadDeadline(time.Now().Add(30 * time.Second)) // gpsd sends ≥ 1 Hz
		var r report
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch r.Class {
		case "SKY":
			fix.SatsSeen = len(r.Sats)
			if r.NSat != nil {
				fix.SatsSeen = *r.NSat
			}
			fix.SatsUsed = 0
			for _, s := range r.Sats {
				if s.Used {
					fix.SatsUsed++
				}
			}
			if r.USat != nil {
				fix.SatsUsed = *r.USat
			}
		case "TPV":
			fix.Mode = r.Mode
			fix.Time, _ = time.Parse(time.RFC3339Nano, r.Time)
			if fix.Time.IsZero() {
				fix.Time = time.Now().UTC()
			}
			if r.Mode >= 2 {
				fix.Lat, fix.Lon = r.Lat, r.Lon
				fix.SpeedMPS, fix.TrackDeg, fix.EPHm = r.Speed, r.Track, r.EPH
			}
			if r.Mode >= 3 {
				fix.AltM = r.AltMSL
				if fix.AltM == 0 {
					fix.AltM = r.Alt
				}
			}
			fn(fix)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return fmt.Errorf("gpsd closed the connection")
}
