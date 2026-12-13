// Package sdrpool shares a set of RTL-SDR dongles between consumers with
// priority leases: a pass recording outranks a scanner that has locked onto
// a signal, which outranks the live spectrum, which outranks quick-hop
// scanning. A higher-priority request revokes a lower lease; the holder
// sees Revoked() close and must Release promptly.
//
// Consumers outside this process (the satellite pass recorder) are
// represented by reservations: a Guard polls them and reserves their
// dongle around every pass, recording and survey.
package sdrpool

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Priorities.
const (
	PrioHop      = 10
	PrioSpectrum = 30
	PrioLock     = 50
	PrioExternal = 100
)

// Device is one dongle.
type Device struct {
	ID     string `json:"id"` // serial when it has letters, else the index
	Index  int    `json:"index"`
	Serial string `json:"serial"`
	Name   string `json:"name"`
}

// Arg is what rtl tools take for -d: the serial when it is unambiguous
// (contains a letter), otherwise the index.
func (d Device) Arg() string {
	if hasLetter(d.Serial) {
		return d.Serial
	}
	return strconv.Itoa(d.Index)
}

// Rtl433Arg is the -d value for rtl_433, which takes ":serial" (a bare
// name selects a SoapySDR device).
func (d Device) Rtl433Arg() string {
	if hasLetter(d.Serial) {
		return ":" + d.Serial
	}
	return strconv.Itoa(d.Index)
}

func hasLetter(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

var devLine = regexp.MustCompile(`^\s*(\d+):\s+(.*?),\s*(.*?),\s*SN:\s*(\S*)`)

// ParseRTLTest reads the device list printed by `rtl_test -t`.
func ParseRTLTest(out string) []Device {
	var ds []Device
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := devLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		i, _ := strconv.Atoi(m[1])
		d := Device{Index: i, Serial: m[4], Name: strings.TrimSpace(m[2] + " " + m[3])}
		d.ID = d.Serial
		if !hasLetter(d.Serial) {
			d.ID = strconv.Itoa(i)
		}
		ds = append(ds, d)
	}
	return ds
}

// Enumerate runs `rtl_test -t`, which lists dongles and exits. It opens
// device 0 briefly, so never call it while a dongle may be in use.
func Enumerate(ctx context.Context) ([]Device, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(cctx, "rtl_test", "-t").CombinedOutput()
	ds := ParseRTLTest(string(out))
	if len(ds) == 0 {
		return nil, fmt.Errorf("no RTL-SDR found: %s", strings.TrimSpace(firstLine(string(out))))
	}
	return ds, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// ErrBusy means every eligible dongle is held at the same or higher priority.
var ErrBusy = errors.New("no dongle free")

// Lease is the right to open one dongle.
type Lease struct {
	Dev     Device
	Owner   string
	prio    int
	since   time.Time
	revoked chan struct{}
	once    sync.Once
	pool    *Pool
}

// Revoked closes when a higher-priority consumer needs the dongle.
func (l *Lease) Revoked() <-chan struct{} { return l.revoked }

// Release gives the dongle back. Safe to call more than once.
func (l *Lease) Release() { l.pool.release(l) }

// SetPriority changes the lease's priority (e.g. hop → lock).
func (l *Lease) SetPriority(p int) {
	l.pool.mu.Lock()
	l.prio = p
	l.pool.mu.Unlock()
	l.pool.changed()
}

func (l *Lease) revoke() { l.once.Do(func() { close(l.revoked) }) }

type reservation struct {
	until  time.Time
	reason string
}

// DevState is a snapshot for APIs and MQTT.
type DevState struct {
	Device
	Owner         string    `json:"owner,omitempty"`
	Priority      int       `json:"priority,omitempty"`
	Since         time.Time `json:"since,omitempty"`
	ReservedUntil time.Time `json:"reserved_until,omitempty"`
	ReservedFor   string    `json:"reserved_for,omitempty"`
	Revoked       bool      `json:"revoked,omitempty"`
}

// Pool owns the dongles.
type Pool struct {
	mu       sync.Mutex
	devs     []Device
	leases   map[string]*Lease
	reserved map[string]reservation
	OnChange func([]DevState)
}

// New makes a pool over devs.
func New(devs []Device) *Pool {
	return &Pool{devs: devs, leases: map[string]*Lease{}, reserved: map[string]reservation{}}
}

// Devices lists the dongles.
func (p *Pool) Devices() []Device {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Device(nil), p.devs...)
}

// Find matches an id, serial or index.
func (p *Pool) Find(id string) (Device, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range p.devs {
		if d.ID == id || d.Serial == id || strconv.Itoa(d.Index) == id {
			return d, true
		}
	}
	return Device{}, false
}

// reservedDev matches a reservation made under any of a dongle's names.
func (p *Pool) reservedDev(d Device, now time.Time) (reservation, bool) {
	for _, k := range []string{d.ID, d.Serial, strconv.Itoa(d.Index)} {
		if r, ok := p.reserved[k]; ok && k != "" && now.Before(r.until) {
			return r, true
		}
	}
	return reservation{}, false
}

// SetDevices replaces the dongle list (after enumeration), keeping leases
// and reservations.
func (p *Pool) SetDevices(ds []Device) {
	p.mu.Lock()
	p.devs = append([]Device(nil), ds...)
	p.mu.Unlock()
	p.changed()
}

// Acquire leases a dongle without blocking. want limits the choice to one
// device ("" = any). When only lower-priority leases stand in the way, the
// weakest is revoked and ErrBusy returned: retry shortly.
func (p *Pool) Acquire(owner string, prio int, want string) (*Lease, error) {
	p.mu.Lock()
	now := time.Now()
	var victim *Lease
	for _, d := range p.devs {
		if want != "" && d.ID != want && d.Serial != want && strconv.Itoa(d.Index) != want {
			continue
		}
		if _, r := p.reservedDev(d, now); r && prio < PrioExternal {
			continue
		}
		cur := p.leases[d.ID]
		if cur == nil {
			l := &Lease{Dev: d, Owner: owner, prio: prio, since: now, revoked: make(chan struct{}), pool: p}
			p.leases[d.ID] = l
			p.mu.Unlock()
			p.changed()
			return l, nil
		}
		if cur.prio < prio && (victim == nil || cur.prio < victim.prio) {
			victim = cur
		}
	}
	p.mu.Unlock()
	if victim != nil {
		victim.revoke()
		p.changed()
	}
	return nil, ErrBusy
}

// AcquireWait retries Acquire until it succeeds or ctx ends.
func (p *Pool) AcquireWait(ctx context.Context, owner string, prio int, want string) (*Lease, error) {
	for {
		l, err := p.Acquire(owner, prio, want)
		if err == nil {
			return l, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (p *Pool) release(l *Lease) {
	p.mu.Lock()
	if p.leases[l.Dev.ID] == l {
		delete(p.leases, l.Dev.ID)
	}
	p.mu.Unlock()
	l.revoke()
	p.changed()
}

// Reserve keeps a dongle for an outside consumer until the given time,
// revoking any lease on it.
func (p *Pool) Reserve(id string, until time.Time, reason string) {
	p.mu.Lock()
	prev, had := p.reserved[id]
	p.reserved[id] = reservation{until: until, reason: reason}
	var victims []*Lease
	for _, d := range p.devs {
		if _, r := p.reservedDev(d, time.Now()); r && p.leases[d.ID] != nil {
			victims = append(victims, p.leases[d.ID])
		}
	}
	p.mu.Unlock()
	for _, l := range victims {
		l.revoke()
	}
	if !had || prev.reason != reason || !prev.until.Equal(until) {
		p.changed()
	}
}

// Unreserve lifts a reservation.
func (p *Pool) Unreserve(id string) {
	p.mu.Lock()
	_, had := p.reserved[id]
	delete(p.reserved, id)
	p.mu.Unlock()
	if had {
		p.changed()
	}
}

// Reserved reports whether a dongle (any of its names) is held for an
// outside consumer.
func (p *Pool) Reserved(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for _, d := range p.devs {
		if d.ID == id || d.Serial == id || strconv.Itoa(d.Index) == id {
			_, r := p.reservedDev(d, now)
			return r
		}
	}
	r, ok := p.reserved[id]
	return ok && now.Before(r.until)
}

// Snapshot describes every dongle.
func (p *Pool) Snapshot() []DevState {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := make([]DevState, 0, len(p.devs))
	for _, d := range p.devs {
		s := DevState{Device: d}
		if l := p.leases[d.ID]; l != nil {
			s.Owner, s.Priority, s.Since = l.Owner, l.prio, l.since
			select {
			case <-l.revoked:
				s.Revoked = true
			default:
			}
		}
		if r, ok := p.reservedDev(d, now); ok {
			s.ReservedUntil, s.ReservedFor = r.until, r.reason
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

func (p *Pool) changed() {
	if p.OnChange != nil {
		p.OnChange(p.Snapshot())
	}
}
