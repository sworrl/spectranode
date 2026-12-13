package main

// Persistent rtl_tcp session manager per dongle.
//
// Opening and closing an RTL2832U USB handle across QEMU xHCI/usbfs
// passthrough hundreds of times a day eventually wedges the dongle's USB
// controller (error -110 / -62) until 5V VBUS is physically cut. Keeping one
// long-lived rtl_tcp process per leased dongle and reusing it across weather,
// alert watch, sensors (rtl_433 -d rtl_tcp:... and rtlamr), voice, and duty
// jobs cuts USB open/close churn to near zero.

import (
	"context"
	"sync"
	"time"

	"github.com/sworrl/spectranode/internal/rtltcp"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

const (
	// tcpClientGap gives rtl_tcp time to cancel rtlsdr_read_async and join
	// its worker threads after a TCP client disconnects before the next
	// client connects.
	tcpClientGap = 350 * time.Millisecond
	// usbReopenGap gives librtlsdr/usbfs time to release the USB interface
	// after stopping rtl_tcp before opening the dongle again.
	usbReopenGap = 500 * time.Millisecond
)

type managedTCP struct {
	srv      *rtltcp.Server
	port     int
	lease    *sdrpool.Lease
	lastUsed time.Time
}

type tcpManager struct {
	mu          sync.Mutex
	servers     map[string]*managedTCP
	lastStopped map[string]time.Time
}

func newTCPManager() *tcpManager {
	return &tcpManager{
		servers:     map[string]*managedTCP{},
		lastStopped: map[string]time.Time{},
	}
}

// Ensure returns a running rtl_tcp server for lease.Dev, reusing an existing
// healthy server for the same lease or starting a new one.
func (m *tcpManager) Ensure(ctx context.Context, lease *sdrpool.Lease, port, rate int) (*rtltcp.Server, error) {
	dev := lease.Dev.ID
	m.mu.Lock()
	if mt := m.servers[dev]; mt != nil {
		if mt.lease == lease && mt.srv.Alive() {
			gap := time.Until(mt.lastUsed.Add(tcpClientGap))
			srv := mt.srv
			m.mu.Unlock()
			if gap > 0 {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(gap):
				}
			}
			if srv.Alive() {
				return srv, nil
			}
			// Died during the gap; fall through to restart.
			m.Invalidate(dev)
			m.mu.Lock()
		} else {
			// Stale lease or dead server: clean it up before starting fresh.
			old := mt.srv
			delete(m.servers, dev)
			m.lastStopped[dev] = time.Now()
			m.mu.Unlock()
			old.Stop()
			m.mu.Lock()
		}
	}
	wait := time.Until(m.lastStopped[dev].Add(usbReopenGap))
	m.mu.Unlock()

	if wait > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}

	// Start with Background context so the server outlives individual jobs;
	// Stop() / Invalidate() and the lease revocation watcher tear it down.
	srv, err := rtltcp.Start(context.Background(), lease.Dev.Arg(), port, rate)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if cur := m.servers[dev]; cur != nil && cur.srv != srv {
		old := cur.srv
		m.servers[dev] = &managedTCP{srv: srv, port: port, lease: lease}
		m.mu.Unlock()
		old.Stop()
	} else {
		m.servers[dev] = &managedTCP{srv: srv, port: port, lease: lease}
		m.mu.Unlock()
	}

	// Guarantee rtl_tcp stops if the lease is revoked while idle.
	go func() {
		select {
		case <-lease.Revoked():
			m.stopIf(dev, srv)
		case <-srv.Done():
		}
	}()

	return srv, nil
}

// MarkIdle records that a TCP client finished using dev's rtl_tcp server.
func (m *tcpManager) MarkIdle(dev string) {
	m.mu.Lock()
	if mt := m.servers[dev]; mt != nil {
		mt.lastUsed = time.Now()
	}
	m.mu.Unlock()
}

// Stop terminates and removes any persistent rtl_tcp server for dev.
func (m *tcpManager) Stop(dev string) {
	m.mu.Lock()
	mt := m.servers[dev]
	if mt != nil {
		delete(m.servers, dev)
		m.lastStopped[dev] = time.Now()
	}
	m.mu.Unlock()
	if mt != nil {
		mt.srv.Stop()
	}
}

// Invalidate tears down dev's rtl_tcp server after an I/O or protocol error so
// the next attempt starts cleanly.
func (m *tcpManager) Invalidate(dev string) {
	m.Stop(dev)
}

func (m *tcpManager) stopIf(dev string, srv *rtltcp.Server) {
	m.mu.Lock()
	mt := m.servers[dev]
	if mt != nil && mt.srv == srv {
		delete(m.servers, dev)
		m.lastStopped[dev] = time.Now()
	} else {
		mt = nil
	}
	m.mu.Unlock()
	if mt != nil {
		mt.srv.Stop()
	}
}

// StopAll shuts down every managed rtl_tcp server (called on service exit).
func (m *tcpManager) StopAll() {
	m.mu.Lock()
	all := make([]*rtltcp.Server, 0, len(m.servers))
	for dev, mt := range m.servers {
		all = append(all, mt.srv)
		delete(m.servers, dev)
		m.lastStopped[dev] = time.Now()
	}
	m.mu.Unlock()
	for _, srv := range all {
		srv.Stop()
	}
}
