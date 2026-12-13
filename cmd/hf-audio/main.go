// Command hf-audio turns an HF-capable RTL-SDR (Blog V4, or V3 in direct
// sampling) into a network "sound card" for JS8Call: rtl_fm demodulates
// USB at the dial frequency and every TCP client on HF_LISTEN receives the
// raw audio (signed 16-bit little-endian, mono, HF_RATE Hz). Receive only —
// there is no transmit path anywhere in this service.
//
//	spectranode/hf/state         {"freq_hz","mode","rate","clients","running"} (retained)
//	spectranode/hf/cmd/freq  ←   dial frequency in Hz, e.g. 7078000 (send retained to persist)
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
)

type config struct {
	Device string
	FreqHz int64
	Mode   string
	Rate   int
	Gain   string
	PPM    int
	Direct string // "", "direct" or "direct2" (V3 Q-branch)
	Listen string
}

type status struct {
	FreqHz  int64     `json:"freq_hz"`
	Mode    string    `json:"mode"`
	Rate    int       `json:"rate"`
	Format  string    `json:"format"`
	Clients int       `json:"clients"`
	Running bool      `json:"running"`
	Since   time.Time `json:"since"`
	Error   string    `json:"error,omitempty"`
}

type server struct {
	cfg config
	log *slog.Logger
	bus *bus.Bus

	mu      sync.Mutex
	freq    int64
	clients map[chan []byte]struct{}
	st      status
	retune  chan struct{}
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	var errs env.Errors
	var c config
	var err error
	c.Device = env.String("HF_DEVICE", "0")
	f, err := env.Int("HF_FREQ_HZ", 7_078_000) // JS8 40 m dial
	errs.Add(err)
	c.FreqHz = int64(f)
	c.Mode = env.String("HF_MODE", "usb")
	c.Rate, err = env.Int("HF_RATE", 12000)
	errs.Add(err)
	c.Gain = env.String("HF_GAIN", "")
	c.PPM, err = env.Int("HF_PPM", 0)
	errs.Add(err)
	c.Direct = env.String("HF_DIRECT_SAMPLING", "")
	c.Listen = env.String("HF_LISTEN", ":7355")
	if err := errs.Err(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	b, err := bus.Connect(bus.ConfigFromEnv("hf"), log)
	if err != nil {
		return err
	}
	defer b.Close()

	s := &server{cfg: c, log: log, bus: b, freq: c.FreqHz, clients: map[chan []byte]struct{}{}, retune: make(chan struct{}, 1)}
	if err := b.Subscribe(b.Topic("cmd", "freq"), s.onFreq); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	go s.accept(ctx, ln)
	log.Info("hf-audio serving", "listen", c.Listen, "freq_hz", c.FreqHz, "mode", c.Mode, "rate", c.Rate)
	s.demodLoop(ctx)
	return nil
}

func (s *server) onFreq(_ string, payload []byte) {
	txt := strings.TrimSpace(string(payload))
	var v struct {
		FreqHz int64 `json:"freq_hz"`
	}
	hz, err := strconv.ParseInt(txt, 10, 64)
	if err != nil && json.Unmarshal(payload, &v) == nil {
		hz, err = v.FreqHz, nil
	}
	// RTL-SDR Blog V4 HF coverage starts at 500 kHz; tuner tops out ~1.7 GHz.
	if err != nil || hz < 500_000 || hz > 1_766_000_000 {
		s.log.Warn("ignoring cmd/freq", "payload", txt)
		return
	}
	s.mu.Lock()
	changed := hz != s.freq
	s.freq = hz
	s.mu.Unlock()
	if changed {
		s.log.Info("retuning", "freq_hz", hz)
		select {
		case s.retune <- struct{}{}:
		default:
		}
	}
}

func (s *server) args(freq int64) []string {
	a := []string{"-d", s.cfg.Device, "-f", strconv.FormatInt(freq, 10), "-M", s.cfg.Mode,
		"-s", strconv.Itoa(s.cfg.Rate), "-p", strconv.Itoa(s.cfg.PPM)}
	if s.cfg.Gain != "" {
		a = append(a, "-g", s.cfg.Gain)
	}
	if s.cfg.Direct != "" {
		a = append(a, "-E", s.cfg.Direct)
	}
	return append(a, "-")
}

// demodLoop keeps rtl_fm running, restarting on retune or crash.
func (s *server) demodLoop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		s.mu.Lock()
		freq := s.freq
		s.mu.Unlock()
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		start := time.Now()
		go func() { done <- s.runRTL(rctx, freq) }()
		var err error
		select {
		case <-s.retune:
			cancel()
			<-done
			backoff = time.Second
			continue
		case err = <-done:
		case <-ctx.Done():
			cancel()
			<-done
			return
		}
		cancel()
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		s.setStatus(false, fmt.Sprint(err))
		s.log.Error("rtl_fm exited", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-s.retune:
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (s *server) runRTL(ctx context.Context, freq int64) error {
	cmd := exec.CommandContext(ctx, "rtl_fm", s.args(freq)...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 3 * time.Second
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start rtl_fm: %w", err)
	}
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			s.log.Debug("rtl_fm", "msg", sc.Text())
		}
	}()
	s.setStatus(true, "")
	buf := make([]byte, s.cfg.Rate/10*2) // 100 ms chunks
	for {
		n, err := io.ReadFull(out, buf)
		if n > 0 {
			s.broadcast(append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			werr := cmd.Wait()
			if ctx.Err() != nil {
				return nil
			}
			return errors.Join(errors.New("rtl_fm stream ended"), werr)
		}
	}
}

func (s *server) broadcast(chunk []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		select {
		case c <- chunk:
		default: // slow client: drop audio rather than stall everyone
		}
	}
}

func (s *server) accept(ctx context.Context, ln net.Listener) {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("accept", "err", err)
			}
			return
		}
		go s.serve(ctx, conn)
	}
}

func (s *server) serve(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	ch := make(chan []byte, 50) // 5 s of slack for WiFi hiccups
	s.mu.Lock()
	s.clients[ch] = struct{}{}
	s.mu.Unlock()
	s.log.Info("audio client connected", "remote", conn.RemoteAddr())
	s.setStatus(s.running(), "")
	defer func() {
		s.mu.Lock()
		delete(s.clients, ch)
		s.mu.Unlock()
		s.log.Info("audio client disconnected", "remote", conn.RemoteAddr())
		s.setStatus(s.running(), "")
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case chunk := <-ch:
			conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := conn.Write(chunk); err != nil {
				return
			}
		}
	}
}

func (s *server) running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Running
}

func (s *server) setStatus(running bool, errMsg string) {
	s.mu.Lock()
	if running != s.st.Running || s.st.Since.IsZero() {
		s.st.Since = time.Now().UTC()
	}
	s.st = status{FreqHz: s.freq, Mode: s.cfg.Mode, Rate: s.cfg.Rate, Format: "s16le mono",
		Clients: len(s.clients), Running: running, Since: s.st.Since, Error: errMsg}
	st := s.st
	s.mu.Unlock()
	s.bus.PublishJSON(s.bus.Topic("state"), true, st)
}
