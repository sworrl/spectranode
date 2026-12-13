// Package rtltcp drives an upstream rtl_tcp server: a TCP stream of
// unsigned 8-bit IQ plus 5-byte commands for frequency, rate and gain.
// Retuning a running stream takes milliseconds instead of the second or so
// it takes to restart rtl_fm, which is what makes quick-hop scanning work.
package rtltcp

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Commands from rtl_tcp.c.
const (
	cmdFreq       = 0x01
	cmdRate       = 0x02
	cmdGainMode   = 0x03
	cmdGain       = 0x04
	cmdPPM        = 0x05
	cmdTestMode   = 0x07
	cmdAGC        = 0x08
	cmdDirect     = 0x09
	cmdOffsetTune = 0x0a
	cmdBiasTee    = 0x0e
)

// Conn is a client connection.
type Conn struct {
	c      net.Conn
	r      *bufio.Reader
	mu     sync.Mutex
	Tuner  uint32
	NGains uint32
	rate   int
	ppm    int
}

// Dial connects and reads the 12-byte "RTL0" header.
func Dial(ctx context.Context, addr string) (*Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	hdr := make([]byte, 12)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, hdr); err != nil {
		c.Close()
		return nil, fmt.Errorf("rtl_tcp header: %w", err)
	}
	c.SetReadDeadline(time.Time{})
	if string(hdr[:4]) != "RTL0" {
		c.Close()
		return nil, errors.New("not an rtl_tcp server")
	}
	return &Conn{c: c, r: bufio.NewReaderSize(c, 1<<18),
		Tuner: binary.BigEndian.Uint32(hdr[4:]), NGains: binary.BigEndian.Uint32(hdr[8:])}, nil
}

// Close ends the connection.
func (c *Conn) Close() error { return c.c.Close() }

func (c *Conn) cmd(code byte, v uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := [5]byte{code}
	binary.BigEndian.PutUint32(b[1:], v)
	c.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := c.c.Write(b[:])
	return err
}

// SetFreq tunes the centre frequency.
func (c *Conn) SetFreq(hz int64) error { return c.cmd(cmdFreq, uint32(hz)) }

// SetRate sets the sample rate (225001–300000 or 900001–3200000).
func (c *Conn) SetRate(r int) error {
	c.rate = r
	return c.cmd(cmdRate, uint32(r))
}

// Rate is the last sample rate set.
func (c *Conn) Rate() int { return c.rate }

// SetGain sets manual gain in tenths of a dB, or automatic gain when tenths < 0.
func (c *Conn) SetGain(tenths int) error {
	if tenths < 0 {
		return c.cmd(cmdGainMode, 0)
	}
	if err := c.cmd(cmdGainMode, 1); err != nil {
		return err
	}
	return c.cmd(cmdGain, uint32(tenths))
}

// SetPPM sets the frequency correction.
func (c *Conn) SetPPM(ppm int) error { c.ppm = ppm; return c.cmd(cmdPPM, uint32(int32(ppm))) }

// PPM is the last frequency correction set (0 if never set).
func (c *Conn) PPM() int { return c.ppm }

// SetTestMode switches the RTL2832U's test mode, in which it sends an
// incrementing byte counter instead of samples (see internal/hop).
func (c *Conn) SetTestMode(on bool) error {
	v := uint32(0)
	if on {
		v = 1
	}
	return c.cmd(cmdTestMode, v)
}

// SetDirectSampling selects direct sampling (0 off, 1 I, 2 Q) for HF on V3/V4-type dongles.
func (c *Conn) SetDirectSampling(mode int) error { return c.cmd(cmdDirect, uint32(mode)) }

// Read fills b with raw IQ bytes.
func (c *Conn) Read(b []byte) error {
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := io.ReadFull(c.r, b)
	return err
}

// Discard drops n bytes (samples captured before a retune took effect).
func (c *Conn) Discard(n int) error {
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := c.r.Discard(n)
	return err
}

// Server is an rtl_tcp process we started for one dongle.
type Server struct {
	cmd  *exec.Cmd
	Addr string
	done chan struct{}
	err  error
}

// Start runs `rtl_tcp -a 127.0.0.1 -p port -d device` and waits until it
// accepts connections. device is an index or a serial.
func Start(ctx context.Context, device string, port int, rate int) (*Server, error) {
	addr := "127.0.0.1:" + strconv.Itoa(port)
	cmd := exec.CommandContext(ctx, "rtl_tcp", "-a", "127.0.0.1", "-p", strconv.Itoa(port), "-d", device, "-s", strconv.Itoa(rate))
	// rtl_tcp prints a line for every command; keep only what matters.
	qw := &quietWriter{}
	cmd.Stdout, cmd.Stderr = io.Discard, qw
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start rtl_tcp: %w", err)
	}
	s := &Server{cmd: cmd, Addr: addr, done: make(chan struct{})}
	go func() { s.err = cmd.Wait(); close(s.done) }()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-s.done:
			detail := qw.last()
			if detail == "" {
				detail = "dongle missing or busy?"
			}
			return nil, fmt.Errorf("rtl_tcp exited: %v (%s)", s.err, detail)
		default:
		}
		if ok, hasProc := tcpListening(port); ok {
			return s, nil
		} else if !hasProc {
			if c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
				c.Close()
				time.Sleep(150 * time.Millisecond)
				return s, nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.Stop()
	return nil, errors.New("rtl_tcp did not start listening")
}

// tcpListening checks /proc/net/tcp for a socket in TCP_LISTEN (0A) on port
// without opening and closing a throwaway TCP connection (which in rtl_tcp
// starts and immediately cancels rtlsdr_read_async, racing libusb).
func tcpListening(port int) (listening bool, hasProc bool) {
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return false, false
	}
	needle := fmt.Sprintf(":%04X 00000000:0000 0A ", port)
	return strings.Contains(string(b), needle), true
}

// quietWriter passes rtl_tcp's stderr through, minus the per-command chatter.
type quietWriter struct {
	mu      sync.Mutex
	lastMsg string
}

func (q *quietWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(string(p), "\n") {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "set ") || strings.HasPrefix(l, "ll+") || strings.HasPrefix(l, "client accepted") ||
			strings.HasPrefix(l, "listening") || strings.HasPrefix(l, "Use the device") || strings.HasPrefix(l, "worker cond") ||
			strings.HasPrefix(l, "all threads") || strings.HasPrefix(l, "comm recv") || strings.HasPrefix(l, "Signal caught") {
			continue
		}
		q.mu.Lock()
		q.lastMsg = l
		q.mu.Unlock()
		os.Stderr.WriteString("rtl_tcp: " + l + "\n")
	}
	return len(p), nil
}

func (q *quietWriter) last() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.lastMsg
}

// Done is closed when the process exits.
func (s *Server) Done() <-chan struct{} { return s.done }

// Alive reports whether the rtl_tcp process is still running.
func (s *Server) Alive() bool {
	if s == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// Stop kills the process and waits for it, which releases the dongle cleanly.
func (s *Server) Stop() {
	if s == nil {
		return
	}
	if s.cmd.Process != nil {
		s.cmd.Process.Signal(os.Interrupt)
		select {
		case <-s.done:
			return
		case <-time.After(4 * time.Second):
			s.cmd.Process.Kill()
		}
	}
	<-s.done
}
