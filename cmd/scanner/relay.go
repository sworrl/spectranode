package main

// Decoder output relays. ultrafeeder is configured with a Beast and a UAT
// input for every dongle index, but a decoder runs only while its dongle
// has that idle task, so a plain listener would leave ultrafeeder failing to
// connect (and logging it) whenever the task is off. The scanner keeps the
// public ports (30105+n, 30978+n) open all the time and relays from the
// decoder's private port (+1000, loopback) whenever one is running. A
// client stays connected across decoder restarts and task changes.

import (
	"context"
	"io"
	"net"
	"strconv"
	"time"
)

const (
	relayDevices = 4    // dongle indexes with standing ports
	privateShift = 1000 // decoder port = public port + privateShift
)

func (s *service) runRelays(ctx context.Context) {
	for i := 0; i < relayDevices; i++ {
		for _, base := range []int{beastPortBase, uatPortBase} {
			go s.relay(ctx, base+i)
		}
	}
}

func (s *service) relay(ctx context.Context, port int) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", ":"+strconv.Itoa(port))
	if err != nil {
		s.log.Warn("relay listen", "port", port, "err", err)
		return
	}
	go func() { <-ctx.Done(); ln.Close() }()
	backend := "127.0.0.1:" + strconv.Itoa(port+privateShift)
	isBeast := port >= beastPortBase && port < beastPortBase+relayDevices
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go relayClient(ctx, c, backend, isBeast)
	}
}

// beastHeartbeat is readsb's 11-byte Beast TCP keepalive frame (0x1a '1' + 9
// zero bytes), which resets ultrafeeder's 70s idle timer without recording a
// message while a dongle is assigned to a non-ADS-B task.
var beastHeartbeat = []byte{0x1a, '1', 0, 0, 0, 0, 0, 0, 0, 0, 0}

// relayClient copies the decoder's output to c until c goes away,
// reconnecting to the decoder whenever it is (re)started.
func relayClient(ctx context.Context, c net.Conn, backend string, isBeast bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer c.Close()
	go func() {
		// Inputs are read-only; a read returning means the client left.
		io.Copy(io.Discard, c)
		cancel()
	}()
	var lastHB time.Time
	for ctx.Err() == nil {
		b, err := (&net.Dialer{}).DialContext(ctx, "tcp", backend)
		if err != nil {
			if isBeast && time.Since(lastHB) >= 30*time.Second {
				c.SetWriteDeadline(time.Now().Add(2 * time.Second))
				if _, werr := c.Write(beastHeartbeat); werr != nil {
					return
				}
				c.SetWriteDeadline(time.Time{})
				lastHB = time.Now()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		stop := context.AfterFunc(ctx, func() { b.Close() })
		io.Copy(c, b)
		stop()
		b.Close()
		lastHB = time.Now()
	}
}
