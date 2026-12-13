package js8

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"
)

// Client keeps a TCP connection to JS8Call's API open, reconnecting with
// backoff (JS8Call is a desktop app and is restarted often).
type Client struct {
	Addr string
	Log  *slog.Logger
	// OnMessage is called for every received frame, on the reader goroutine.
	OnMessage func(Message)
	// OnState is called with true on connect and false on disconnect.
	OnState func(connected bool)

	mu   sync.Mutex
	conn net.Conn
}

var ErrNotConnected = errors.New("js8call: not connected")

// Run blocks until ctx is cancelled.
func (c *Client) Run(ctx context.Context) {
	backoff := time.Second
	for {
		start := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second // it was a healthy session; retry fast
		}
		c.Log.Warn("js8call connection ended; retrying", "addr", c.Addr, "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (c *Client) session(ctx context.Context) error {
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", c.Addr)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	c.Log.Info("connected to js8call", "addr", c.Addr)
	if c.OnState != nil {
		c.OnState(true)
	}
	defer func() {
		c.mu.Lock()
		c.conn = nil
		c.mu.Unlock()
		conn.Close()
		if c.OnState != nil {
			c.OnState(false)
		}
	}()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	// Ask for current station state so retained topics fill immediately.
	for _, t := range []string{"STATION.GET_CALLSIGN", "STATION.GET_GRID", "RIG.GET_FREQ"} {
		_ = c.Send(Message{Type: t, Params: map[string]any{}})
	}

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		m, err := Parse(line)
		if err != nil {
			c.Log.Warn("bad frame from js8call", "err", err, "line", string(line))
			continue
		}
		if c.OnMessage != nil {
			c.OnMessage(m)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return errors.New("connection closed by js8call")
}

// Send writes one frame. It is safe for concurrent use.
func (c *Client) Send(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return ErrNotConnected
	}
	c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = c.conn.Write(append(b, '\n'))
	return err
}
