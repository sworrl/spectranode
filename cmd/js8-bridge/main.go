// Command js8-bridge connects JS8Call's TCP API to the MQTT broker.
//
// Published (prefix "spectranode/js8"):
//
//	status              online/offline (retained, MQTT last-will)
//	link                {"connected":bool,"addr":...} to JS8Call (retained)
//	station             callsign / grid / dial frequency (retained)
//	rx/directed         every directed message, normalised
//	rx/spot             every heard station, with lat/lon from its grid
//	rx/activity         all decoded band text
//	net/<NAME>          directed messages to a watched group, e.g. net/GHOSTNET
//	raw/<type>          every API frame verbatim, e.g. raw/rx/directed
//	tx/result           outcome of each tx request
//	tx/config           whether tx is enabled + its limits, for UIs (retained)
//
// Subscribed:
//
//	tx                  {"to":"@GHOSTNET","text":"..."} — only when JS8_TX_ENABLED=true
//	$JS8_DIAL_TOPIC     hf-audio state; JS8Call's dial is kept equal to the
//	                    SDR's frequency so decoded frequencies are right
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/js8"
)

type config struct {
	Addr      string
	Nets      []string // upper-case, with leading '@'; "*" = every group
	TXEnabled bool
	TXAllowTo []string // empty = any destination
	TXRanges  []freqRange
	Raw       bool
	DialTopic string
}

func loadConfig() (config, error) {
	var errs env.Errors
	var c config
	var err error
	c.Addr = env.String("JS8_ADDR", "host.docker.internal:2442")
	for _, n := range env.List("JS8_NETS", []string{"@GHOSTNET"}) {
		n = strings.ToUpper(n)
		if n != "*" && !strings.HasPrefix(n, "@") {
			n = "@" + n
		}
		c.Nets = append(c.Nets, n)
	}
	c.TXEnabled, err = env.Bool("JS8_TX_ENABLED", false)
	errs.Add(err)
	for _, t := range env.List("JS8_TX_ALLOW_TO", nil) {
		c.TXAllowTo = append(c.TXAllowTo, strings.ToUpper(t))
	}
	for _, r := range env.List("JS8_TX_RANGES", nil) {
		fr, perr := parseRange(r)
		errs.Add(perr)
		c.TXRanges = append(c.TXRanges, fr)
	}
	c.DialTopic = env.String("JS8_DIAL_TOPIC", "")
	c.Raw, err = env.Bool("JS8_PUBLISH_RAW", true)
	errs.Add(err)
	return c, errs.Err()
}

// publisher is the slice of *bus.Bus the bridge needs (faked in tests).
type publisher interface {
	Topic(parts ...string) string
	PublishJSON(topic string, retained bool, v any) error
	Publish(topic string, retained bool, payload []byte) error
}

type sender interface {
	Send(js8.Message) error
}

type bridge struct {
	cfg config
	pub publisher
	js8 sender
	log *slog.Logger

	mu      sync.Mutex
	station map[string]any
	dialHz  int64 // SDR frequency to mirror into JS8Call, 0 = unknown
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	b, err := bus.Connect(bus.ConfigFromEnv("js8"), log)
	if err != nil {
		return err
	}
	defer b.Close()

	client := &js8.Client{Addr: cfg.Addr, Log: log}
	br := &bridge{cfg: cfg, pub: b, js8: client, log: log, station: map[string]any{}}
	client.OnMessage = br.onFrame
	client.OnState = br.onLink

	if err := b.Subscribe(b.Topic("tx"), br.onTX); err != nil {
		return err
	}
	if cfg.DialTopic != "" {
		if err := b.Subscribe(cfg.DialTopic, br.onDial); err != nil {
			return err
		}
	}
	b.PublishJSON(b.Topic("tx", "config"), true, map[string]any{
		"enabled": cfg.TXEnabled, "allow_to": cfg.TXAllowTo, "ranges": cfg.TXRanges, "max_len": maxTXLen,
	})
	log.Info("js8 bridge starting", "js8call", cfg.Addr, "nets", cfg.Nets, "tx_enabled", cfg.TXEnabled)
	client.Run(ctx)
	return nil
}

func (b *bridge) onLink(up bool) {
	b.pub.PublishJSON(b.pub.Topic("link"), true, map[string]any{"connected": up, "addr": b.cfg.Addr})
	if up {
		b.pushDial()
	}
}

// onDial mirrors the SDR's tuned frequency into JS8Call (which has no rig
// attached in a receive-only SDR setup, so it can't know the dial itself).
// Needs "Accept TCP Requests" enabled in JS8Call.
func (b *bridge) onDial(_ string, payload []byte) {
	var st struct {
		FreqHz int64 `json:"freq_hz"`
	}
	if json.Unmarshal(payload, &st) != nil || st.FreqHz <= 0 {
		return
	}
	b.mu.Lock()
	changed := st.FreqHz != b.dialHz
	b.dialHz = st.FreqHz
	b.mu.Unlock()
	if changed {
		b.pushDial()
	}
}

func (b *bridge) pushDial() {
	b.mu.Lock()
	hz := b.dialHz
	b.mu.Unlock()
	if hz == 0 {
		return
	}
	err := b.js8.Send(js8.Message{Type: "RIG.SET_FREQ", Params: map[string]any{"DIAL": hz}})
	switch {
	case errors.Is(err, js8.ErrNotConnected):
		// sent again on connect
	case err != nil:
		b.log.Warn("set js8call dial", "err", err)
	default:
		b.log.Info("js8call dial set from sdr", "freq_hz", hz)
	}
}

func (b *bridge) onFrame(m js8.Message) {
	if b.cfg.Raw {
		raw, _ := json.Marshal(m)
		b.pub.Publish(b.pub.Topic(rawTopic(m.Type)...), false, raw)
	}
	switch m.Type {
	case "RX.DIRECTED":
		d, _ := m.Directed()
		b.pub.PublishJSON(b.pub.Topic("rx", "directed"), false, d)
		if net, ok := b.watched(d); ok {
			b.pub.PublishJSON(b.pub.Topic("net", strings.TrimPrefix(net, "@")), false, d)
		}
	case "RX.SPOT":
		s, _ := m.Spot()
		b.pub.PublishJSON(b.pub.Topic("rx", "spot"), false, s)
	case "RX.ACTIVITY":
		a, _ := m.Activity()
		b.pub.PublishJSON(b.pub.Topic("rx", "activity"), false, a)
	case "STATION.CALLSIGN", "STATION.GRID", "STATION.INFO", "STATION.STATUS", "RIG.FREQ":
		b.updateStation(m)
	}
}

// watched returns the group a directed message belongs to, if monitored.
func (b *bridge) watched(d js8.Directed) (string, bool) {
	if !d.Group {
		return "", false
	}
	to := strings.ToUpper(d.To)
	for _, n := range b.cfg.Nets {
		if n == "*" || n == to {
			return to, true
		}
	}
	return "", false
}

func (b *bridge) updateStation(m js8.Message) {
	b.mu.Lock()
	switch m.Type {
	case "STATION.CALLSIGN":
		b.station["callsign"] = m.Value
	case "STATION.GRID":
		b.station["grid"] = m.Value
	case "STATION.INFO":
		b.station["info"] = m.Value
	case "STATION.STATUS":
		b.station["status"] = m.Value
	case "RIG.FREQ":
		for k, v := range m.Params {
			if k != "_ID" {
				b.station[strings.ToLower(k)] = v
			}
		}
	}
	snap := make(map[string]any, len(b.station))
	for k, v := range b.station {
		snap[k] = v
	}
	b.mu.Unlock()
	b.pub.PublishJSON(b.pub.Topic("station"), true, snap)
}

type txRequest struct {
	To   string `json:"to"`
	Text string `json:"text"`
}

type txResult struct {
	OK    bool   `json:"ok"`
	Sent  string `json:"sent,omitempty"`
	Error string `json:"error,omitempty"`
}

const maxTXLen = 500 // JS8 is ~10–50 WPM; anything longer is a mistake

func (b *bridge) onTX(_ string, payload []byte) {
	res := txResult{}
	text, err := b.buildTX(payload)
	if err == nil {
		err = b.js8.Send(js8.SendMessage(text))
	}
	if err != nil {
		res.Error = err.Error()
		b.log.Warn("tx rejected", "err", err)
	} else {
		res.OK, res.Sent = true, text
		b.log.Info("tx queued in js8call", "text", text)
	}
	b.pub.PublishJSON(b.pub.Topic("tx", "result"), false, res)
}

func (b *bridge) buildTX(payload []byte) (string, error) {
	if !b.cfg.TXEnabled {
		return "", errors.New("transmit disabled (set JS8_TX_ENABLED=true; requires a licensed control operator)")
	}
	var req txRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", fmt.Errorf("tx payload must be JSON {\"to\":..,\"text\":..}: %w", err)
	}
	to := strings.ToUpper(strings.TrimSpace(req.To))
	text := strings.Join(strings.Fields(req.Text), " ") // no newlines/control runs
	if text == "" {
		return "", errors.New("tx: empty text")
	}
	if to == "" && len(b.cfg.TXAllowTo) > 0 {
		return "", errors.New("tx: destination required when JS8_TX_ALLOW_TO is set")
	}
	if to != "" && len(b.cfg.TXAllowTo) > 0 && !contains(b.cfg.TXAllowTo, to) {
		return "", fmt.Errorf("tx: destination %s not in JS8_TX_ALLOW_TO", to)
	}
	if to != "" {
		text = to + " " + text
	}
	if len(text) > maxTXLen {
		return "", fmt.Errorf("tx: %d characters, max %d", len(text), maxTXLen)
	}
	if err := b.checkFreq(); err != nil {
		return "", err
	}
	return text, nil
}

// freqRange is an inclusive RF range in Hz that transmissions may use.
type freqRange struct {
	Lo int64 `json:"lo_hz"`
	Hi int64 `json:"hi_hz"`
}

// parseRange reads "28000000-28300000" (Hz).
func parseRange(s string) (freqRange, error) {
	lo, hi, ok := strings.Cut(s, "-")
	var r freqRange
	var err1, err2 error
	r.Lo, err1 = strconv.ParseInt(strings.TrimSpace(lo), 10, 64)
	r.Hi, err2 = strconv.ParseInt(strings.TrimSpace(hi), 10, 64)
	if !ok || err1 != nil || err2 != nil || r.Lo <= 0 || r.Hi <= r.Lo {
		return r, fmt.Errorf("JS8_TX_RANGES: bad range %q (want LOHZ-HIHZ)", s)
	}
	return r, nil
}

// checkFreq refuses to transmit outside JS8_TX_RANGES (e.g. a Technician's
// 10 m data segment). The RF frequency is JS8Call's dial + audio offset as
// last reported by RIG.FREQ; unknown frequency means no transmit.
func (b *bridge) checkFreq() error {
	if len(b.cfg.TXRanges) == 0 {
		return nil
	}
	b.mu.Lock()
	freq, ok := b.station["freq"].(float64)
	b.mu.Unlock()
	if !ok || freq <= 0 {
		return errors.New("tx: JS8Call frequency unknown, refusing (JS8_TX_RANGES is set)")
	}
	// JS8 signals are ≤ 50 Hz wide (Turbo 160 Hz); require the whole signal inside.
	const halfBW = 100
	for _, r := range b.cfg.TXRanges {
		if int64(freq)-halfBW >= r.Lo && int64(freq)+halfBW <= r.Hi {
			return nil
		}
	}
	return fmt.Errorf("tx: %.3f kHz is outside JS8_TX_RANGES", freq/1000)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// rawTopic maps "RX.DIRECTED" to ["raw","rx","directed"], dropping any
// characters MQTT treats specially.
func rawTopic(typ string) []string {
	parts := []string{"raw"}
	for _, p := range strings.Split(strings.ToLower(typ), ".") {
		p = strings.Map(func(r rune) rune {
			if r == '+' || r == '#' || r == '/' || r < ' ' {
				return -1
			}
			return r
		}, p)
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}
