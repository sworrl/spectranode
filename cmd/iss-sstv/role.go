package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// rtlChoice is the dongle (and its frequency correction) to record on.
type rtlChoice struct {
	Device string
	PPM    int
}

var (
	roleMu   sync.Mutex
	roleLast rtlChoice
	roleAt   time.Time
)

// rtl asks the scanner which dongle has the passes task (SDR_ROLE_URL),
// falling back to RTL_DEVICE/RTL_PPM when it can't be reached. The
// scanner's per-dongle ppm wins when it has one.
func (s *service) rtl() rtlChoice {
	def := rtlChoice{Device: s.cfg.Device, PPM: s.cfg.PPM}
	if s.cfg.RoleURL == "" {
		return def
	}
	roleMu.Lock()
	defer roleMu.Unlock()
	if time.Since(roleAt) < 30*time.Second {
		return roleLast
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(s.cfg.RoleURL)
	if err != nil {
		return def
	}
	defer resp.Body.Close()
	var r struct {
		Device string `json:"device"`
		PPM    *int   `json:"ppm"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&r) != nil {
		return def
	}
	if r.Device == "" {
		roleLast, roleAt = rtlChoice{}, time.Now()
		return roleLast
	}
	out := rtlChoice{Device: r.Device, PPM: s.cfg.PPM}
	if r.PPM != nil {
		out.PPM = *r.PPM
	}
	if out.Device != def.Device && r.PPM == nil {
		out.PPM = 0 // another dongle: RTL_PPM was measured on the old one
	}
	roleLast, roleAt = out, time.Now()
	return out
}

// recoverDongle notifies the scanner's USB recovery service that dev stalled
// (e.g. rtl_sdr / rtl_fm produced 0 bytes) so it resets or re-attaches the
// dongle immediately.
func (s *service) recoverDongle(ctx context.Context, dev, why string) {
	if s.cfg.RoleURL == "" || dev == "" {
		return
	}
	base, ok := strings.CutSuffix(s.cfg.RoleURL, "/api/sdr/role/passes")
	if !ok || base == "" {
		return
	}
	u := base + "/api/sdr/usb/" + url.PathEscape(dev) + "/stalled?why=" + url.QueryEscape(why)
	rctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, u, nil)
	if err != nil {
		return
	}
	resp, err := (&http.Client{Timeout: 25 * time.Second}).Do(req)
	if err != nil {
		s.log.Warn("usb recovery request failed", "device", dev, "err", err)
		return
	}
	resp.Body.Close()
	s.log.Warn("requested dongle USB recovery", "device", dev, "why", why, "status", resp.StatusCode)
}
