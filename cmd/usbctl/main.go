// Command usbctl (installed as spectranode-usbctl) runs on the Proxmox host
// and lets the SpectraNode VM recover RTL-SDR dongles that the VM itself
// can't reach any more: re-attach the passthrough, reset or re-authorize
// the host's USB device, or cycle the host port.
//
// It acts only on the host ports the VM's own config passes through
// (/etc/pve/qemu-server/<vmid>.conf, "usbN: host=1-2"). Passthroughs by
// vendor:product (a Bluetooth stick, say) and every other host device are
// never touched. Each request needs the shared token; every action is rate
// limited and logged to the journal.
//
//	GET  /healthz                      no token
//	GET  /api/ports                    each passed-through port: host device, VM view, kernel log
//	POST /api/ports/{port}/{action}    reset | reauthorize | reattach | port-cycle
//
// Port power: port-cycle uses uhubctl when the port's hub really switches
// VBUS per port (uhubctl lists it), otherwise the port's sysfs "disable"
// file, which drops the link but leaves power on.
package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type config struct {
	Addr       string
	Token      string
	VMID       string
	Allow      []*net.IPNet
	StatePath  string
	MinGap     time.Duration // per port, between actions
	MaxPerHour int           // per port
	MaxGlobal  int           // all ports, per hour
}

func loadConfig() (config, error) {
	c := config{Addr: os.Getenv("USBCTL_ADDR"), Token: os.Getenv("USBCTL_TOKEN"), VMID: envOr("USBCTL_VMID", "150"),
		StatePath: envOr("USBCTL_STATE", "/var/lib/spectranode-usbctl/seen.json"), MinGap: 10 * time.Second, MaxPerHour: 30, MaxGlobal: 90}
	if c.Addr == "" {
		return c, errors.New("USBCTL_ADDR is required (the host's LAN address, e.g. 192.0.2.9:8095)")
	}
	if len(c.Token) < 32 {
		return c, errors.New("USBCTL_TOKEN must be at least 32 characters")
	}
	if !regexp.MustCompile(`^\d+$`).MatchString(c.VMID) {
		return c, fmt.Errorf("USBCTL_VMID %q is not a VM id", c.VMID)
	}
	for _, s := range strings.FieldsFunc(os.Getenv("USBCTL_ALLOW"), func(r rune) bool { return r == ',' || r == ' ' }) {
		if !strings.Contains(s, "/") {
			if strings.Contains(s, ":") {
				s += "/128"
			} else {
				s += "/32"
			}
		}
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			return c, fmt.Errorf("USBCTL_ALLOW: %w", err)
		}
		c.Allow = append(c.Allow, n)
	}
	if v := os.Getenv("USBCTL_MIN_GAP"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return c, fmt.Errorf("USBCTL_MIN_GAP: %w", err)
		}
		c.MinGap = d
	}
	if v := os.Getenv("USBCTL_MAX_PER_HOUR"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, fmt.Errorf("USBCTL_MAX_PER_HOUR %q", v)
		}
		c.MaxPerHour = n
	}
	return c, nil
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// ---------------------------------------------------------------- VM config

var portRe = regexp.MustCompile(`^\d+-\d+(\.\d+)*$`)

// passthrough is one "usbN: host=PORT" line of the VM config.
type passthrough struct {
	ID   string `json:"id"`   // usb0
	Port string `json:"port"` // 1-2
}

// parseConf reads the VM's current config (not snapshots or pending
// changes) and returns the passthroughs that name a host port.
func parseConf(text string) []passthrough {
	var out []passthrough
	re := regexp.MustCompile(`^(usb\d+):\s*(.*)$`)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			break // a snapshot or [PENDING] section: not the running config
		}
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, kv := range strings.Split(m[2], ",") {
			k, v, _ := strings.Cut(strings.TrimSpace(kv), "=")
			if k == "host" && portRe.MatchString(v) {
				out = append(out, passthrough{ID: m[1], Port: v})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

var rtlIDs = map[string]bool{"0bda:2838": true, "0bda:2832": true}

func hasLetter(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

// scanHostRTL returns serial -> host port for every named RTL-SDR dongle
// currently on the host USB bus.
func scanHostRTL(sysfs string) map[string]string {
	out := map[string]string{}
	paths, _ := filepath.Glob(filepath.Join(sysfs, "bus/usb/devices/*"))
	for _, p := range paths {
		port := filepath.Base(p)
		if !portRe.MatchString(port) {
			continue
		}
		vid := readTrim(filepath.Join(p, "idVendor"))
		pid := readTrim(filepath.Join(p, "idProduct"))
		if !rtlIDs[vid+":"+pid] {
			continue
		}
		if readTrim(filepath.Join(p, "bDeviceClass")) == "09" {
			continue
		}
		ser := readTrim(filepath.Join(p, "serial"))
		if hasLetter(ser) {
			out[ser] = port
		}
	}
	return out
}

// claimedHostPorts scans all VM configs in confDir and returns the set of
// host ports currently passed through to any VM.
func claimedHostPorts(confDir string) map[string]bool {
	out := map[string]bool{}
	paths, _ := filepath.Glob(filepath.Join(confDir, "*.conf"))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, pt := range parseConf(string(b)) {
			out[pt.Port] = true
		}
	}
	return out
}

type relocation struct {
	ID      string
	OldPort string
	NewPort string
	Serial  string
}

func planRelocations(pts []passthrough, seenMap map[string]seen, present map[string]hostDev, hostRTL map[string]string, claimed map[string]bool) []relocation {
	var out []relocation
	c := make(map[string]bool, len(claimed))
	for k, v := range claimed {
		c[k] = v
	}
	for _, p := range pts {
		if present[p.Port].Present {
			continue
		}
		sn, ok := seenMap[p.Port]
		if !ok || sn.Serial == "" || !hasLetter(sn.Serial) {
			continue
		}
		newPort := hostRTL[sn.Serial]
		if newPort != "" && newPort != p.Port && !c[newPort] {
			out = append(out, relocation{ID: p.ID, OldPort: p.Port, NewPort: newPort, Serial: sn.Serial})
			c[newPort] = true
		}
	}
	return out
}

func (s *server) reconcilePorts(ctx context.Context) int {
	pts, err := s.passthroughs()
	if err != nil {
		return 0
	}
	present := make(map[string]hostDev, len(pts))
	for _, p := range pts {
		present[p.Port] = readHost(p.Port)
	}
	hostRTL := scanHostRTL("/sys")
	claimed := claimedHostPorts("/etc/pve/qemu-server")
	s.mu.Lock()
	seenCopy := make(map[string]seen, len(s.seen))
	for k, v := range s.seen {
		seenCopy[k] = v
	}
	s.mu.Unlock()
	rels := planRelocations(pts, seenCopy, present, hostRTL, claimed)
	moved := 0
	for _, rel := range rels {
		qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		out, err := exec.CommandContext(qctx, "qm", "set", s.cfg.VMID, "--"+rel.ID, "host="+rel.NewPort).CombinedOutput()
		cancel()
		if err != nil {
			s.log.Warn("failed to update VM passthrough for moved dongle", "id", rel.ID, "serial", rel.Serial, "from", rel.OldPort, "to", rel.NewPort, "err", err, "out", strings.TrimSpace(string(out)))
			continue
		}
		h := readHost(rel.NewPort)
		s.mu.Lock()
		if h.Present && h.Serial != "" {
			s.seen[rel.NewPort] = seen{Serial: h.Serial, Product: h.Product, VIDPID: h.VIDPID, At: time.Now()}
		} else {
			s.seen[rel.NewPort] = seen{Serial: rel.Serial, At: time.Now()}
		}
		delete(s.seen, rel.OldPort)
		s.saveSeenLocked()
		s.mu.Unlock()
		s.log.Warn("dongle moved host ports; updated VM passthrough", "id", rel.ID, "serial", rel.Serial, "from", rel.OldPort, "to", rel.NewPort)
		moved++
		if v := s.waitVM(ctx, rel.ID, true, 4*time.Second); !v.Attached {
			if args, aerr := s.deviceArgs(ctx, rel.ID); aerr == nil {
				_, _ = s.monitor(ctx, "device_del "+rel.ID)
				time.Sleep(1500 * time.Millisecond)
				if _, merr := s.monitor(ctx, "device_add "+args); merr == nil {
					_ = s.waitVM(ctx, rel.ID, true, 10*time.Second)
				}
			}
		}
	}
	return moved
}

func (s *server) passthroughs() ([]passthrough, error) {
	b, err := os.ReadFile("/etc/pve/qemu-server/" + s.cfg.VMID + ".conf")
	if err != nil {
		return nil, err
	}
	return parseConf(string(b)), nil
}

func (s *server) lookup(port string) (passthrough, error) {
	pts, err := s.passthroughs()
	if err != nil {
		return passthrough{}, err
	}
	for _, p := range pts {
		if p.Port == port {
			return p, nil
		}
	}
	return passthrough{}, fmt.Errorf("host port %s is not passed through to VM %s", port, s.cfg.VMID)
}

// ---------------------------------------------------------------- host USB

type hostDev struct {
	Present      bool   `json:"present"`
	VIDPID       string `json:"vid_pid,omitempty"`
	Product      string `json:"product,omitempty"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Serial       string `json:"serial,omitempty"`
	Bus          int    `json:"bus,omitempty"`
	Dev          int    `json:"dev,omitempty"`
	Speed        string `json:"speed,omitempty"`
	Authorized   bool   `json:"authorized,omitempty"`
	Hub          bool   `json:"hub,omitempty"`
	Driver       string `json:"driver,omitempty"`
}

func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func readHost(port string) hostDev {
	d := filepath.Join("/sys/bus/usb/devices", port)
	vid := readTrim(filepath.Join(d, "idVendor"))
	if vid == "" {
		return hostDev{}
	}
	h := hostDev{Present: true, VIDPID: vid + ":" + readTrim(filepath.Join(d, "idProduct")), Product: readTrim(filepath.Join(d, "product")),
		Manufacturer: readTrim(filepath.Join(d, "manufacturer")), Serial: readTrim(filepath.Join(d, "serial")), Speed: readTrim(filepath.Join(d, "speed")),
		Authorized: readTrim(filepath.Join(d, "authorized")) == "1", Hub: readTrim(filepath.Join(d, "bDeviceClass")) == "09"}
	h.Bus, _ = strconv.Atoi(readTrim(filepath.Join(d, "busnum")))
	h.Dev, _ = strconv.Atoi(readTrim(filepath.Join(d, "devnum")))
	if l, err := os.Readlink(filepath.Join(d, "driver")); err == nil {
		h.Driver = filepath.Base(l)
	}
	return h
}

// hubOf splits a port into its hub and port number: "1-2" → ("1", 2,
// root), "1-10.4" → ("1-10", 4).
func hubOf(port string) (hub string, n int, root bool) {
	bus, rest, _ := strings.Cut(port, "-")
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		n, _ = strconv.Atoi(rest[i+1:])
		return bus + "-" + rest[:i], n, false
	}
	n, _ = strconv.Atoi(rest)
	return bus, n, true
}

// portDevName is the kernel's name for the port itself (its sysfs
// directory and log prefix): usb1-port2, 1-10-port4.
func portDevName(port string) string {
	hub, n, root := hubOf(port)
	if root {
		return fmt.Sprintf("usb%s-port%d", hub, n)
	}
	return fmt.Sprintf("%s-port%d", hub, n)
}

func portDir(port string) string {
	hub, _, root := hubOf(port)
	intf := hub + ":1.0"
	if root {
		intf = hub + "-0:1.0"
	}
	return filepath.Join("/sys/bus/usb/devices", intf, portDevName(port))
}

const usbdevfsReset = 'U'<<8 | 20

func usbReset(h hostDev) error {
	path := fmt.Sprintf("/dev/bus/usb/%03d/%03d", h.Bus, h.Dev)
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), usbdevfsReset, 0); e != 0 {
		return fmt.Errorf("USBDEVFS_RESET %s: %w", path, e)
	}
	return nil
}

// ---------------------------------------------------------------- uhubctl

// uhubctlFor reports whether uhubctl can switch power on the port's hub.
// Results are cached per hub for 10 minutes to avoid spawning uhubctl on
// every /api/ports poll.
type uhubEntry struct {
	ok  bool
	msg string
	at  time.Time
}

var (
	uhubMu    sync.Mutex
	uhubCache = map[string]uhubEntry{}
)

func uhubctlFor(ctx context.Context, port string) (bool, string) {
	hub, n, _ := hubOf(port)
	key := fmt.Sprintf("%s:%d", hub, n)
	uhubMu.Lock()
	if e, ok := uhubCache[key]; ok && time.Since(e.at) < 10*time.Minute {
		uhubMu.Unlock()
		return e.ok, e.msg
	}
	uhubMu.Unlock()

	if _, err := exec.LookPath("uhubctl"); err != nil {
		return false, "uhubctl not installed"
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "uhubctl", "-l", hub, "-p", strconv.Itoa(n)).CombinedOutput()
	s := strings.TrimSpace(string(out))
	ok := err == nil && strings.Contains(s, "Current status for hub "+hub)
	msg := firstLine(s)
	if ok {
		msg = "hub " + hub + " switches per-port power"
	}
	uhubMu.Lock()
	uhubCache[key] = uhubEntry{ok: ok, msg: msg, at: time.Now()}
	uhubMu.Unlock()
	return ok, msg
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

// ---------------------------------------------------------------- QEMU

// monitor runs one human-monitor command on the VM.
func (s *server) monitor(ctx context.Context, cmd string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c := exec.CommandContext(cctx, "qm", "monitor", s.cfg.VMID)
	c.Stdin = strings.NewReader(cmd + "\n")
	out, err := c.CombinedOutput()
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "qm>"))
		l = strings.TrimSpace(strings.TrimPrefix(l, "qm>"))
		if l == "" || strings.HasPrefix(l, "Entering QEMU Monitor") || l == cmd {
			continue
		}
		lines = append(lines, l)
	}
	res := strings.Join(lines, "\n")
	if err != nil {
		return res, fmt.Errorf("qm monitor %s %q: %v: %s", s.cfg.VMID, cmd, err, res)
	}
	return res, nil
}

// vmUSB is the VM's view of one passthrough ("info usb").
type vmUSB struct {
	Attached bool   `json:"attached"`
	Port     string `json:"guest_port,omitempty"` // port on the VM's xHCI
	Speed    string `json:"speed,omitempty"`
	Product  string `json:"product,omitempty"`
	Line     string `json:"line,omitempty"`
}

var infoUSBRe = regexp.MustCompile(`Device (\S+), Port (\S+), Speed (\S+ \S+), Product (.*), ID: (\S+)`)

func parseInfoUSB(out string) map[string]vmUSB {
	m := map[string]vmUSB{}
	for _, l := range strings.Split(out, "\n") {
		if g := infoUSBRe.FindStringSubmatch(l); g != nil {
			// When QEMU's usb-host passthrough is not bound to a real host USB
			// device, "info usb" lists a placeholder:
			//   Device 2.0, Port 2, Speed 1.5 Mb/s, Product USB Host Device, ID: usb1
			attached := g[4] != "USB Host Device"
			m[g[5]] = vmUSB{Attached: attached, Port: g[2], Speed: g[3], Product: g[4], Line: strings.TrimSpace(l)}
		}
	}
	return m
}

func (s *server) infoUSB(ctx context.Context) (map[string]vmUSB, error) {
	out, err := s.monitor(ctx, "info usb")
	if err != nil {
		return nil, err
	}
	return parseInfoUSB(out), nil
}

// deviceArgs is the exact -device string Proxmox starts the VM with for a
// passthrough, so a re-attach puts it back as it was (same guest port).
func (s *server) deviceArgs(ctx context.Context, id string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "qm", "showcmd", s.cfg.VMID).Output()
	if err != nil {
		return "", fmt.Errorf("qm showcmd: %w", err)
	}
	return findDeviceArgs(string(out), id)
}

func findDeviceArgs(cmdline, id string) (string, error) {
	re := regexp.MustCompile(`'(usb-host,[^']*\bid=` + regexp.QuoteMeta(id) + `)'`)
	if m := re.FindStringSubmatch(cmdline); m != nil {
		return m[1], nil
	}
	re = regexp.MustCompile(`(usb-host,\S*\bid=` + regexp.QuoteMeta(id) + `)\b`)
	if m := re.FindStringSubmatch(cmdline); m != nil {
		return m[1], nil
	}
	return "", fmt.Errorf("no usb-host device %s in the VM's command line", id)
}

// ---------------------------------------------------------------- kernel log

type logLine struct {
	Time string `json:"time"`
	Text string `json:"text"`
}

// kernelLog returns recent kernel lines about each port, and the last
// serial number the kernel saw on each.
func kernelLog(ctx context.Context, ports []string, since string) (map[string][]logLine, map[string]seen) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(cctx, "journalctl", "-k", "-o", "short-iso", "--no-pager", "--since", since).Output()
	lines := map[string][]logLine{}
	serials := map[string]seen{}
	product := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		l := sc.Text()
		ts, rest, ok := strings.Cut(l, " ")
		if !ok {
			continue
		}
		_, msg, ok := strings.Cut(rest, "kernel: ")
		if !ok {
			continue
		}
		for _, p := range ports {
			if !strings.Contains(msg, "usb "+p+":") && !strings.Contains(msg, " "+portDevName(p)+":") {
				continue
			}
			lines[p] = append(lines[p], logLine{Time: ts, Text: msg})
			if v, ok := strings.CutPrefix(msg, "usb "+p+": Product: "); ok {
				product[p] = v
			}
			if v, ok := strings.CutPrefix(msg, "usb "+p+": SerialNumber: "); ok {
				t, _ := time.Parse("2006-01-02T15:04:05-0700", ts)
				serials[p] = seen{Serial: v, Product: product[p], At: t}
			}
		}
	}
	for p, ls := range lines {
		if len(ls) > 30 {
			lines[p] = ls[len(ls)-30:]
		}
	}
	return lines, serials
}

// ---------------------------------------------------------------- server

type seen struct {
	Serial  string    `json:"serial"`
	Product string    `json:"product,omitempty"`
	VIDPID  string    `json:"vid_pid,omitempty"`
	At      time.Time `json:"at"`
}

type server struct {
	cfg config
	log *slog.Logger

	// One action at a time across every port, which also serializes
	// actions per hub: a reset or port change on one port of a hub can
	// make the hub re-enumerate its other ports.
	act sync.Mutex

	mu      sync.Mutex
	history map[string][]time.Time // per port: action times, last hour
	global  []time.Time
	seen    map[string]seen // per port: the last named device seen on it
	failed  int             // auth failures, for the log
}

func (s *server) loadSeen() {
	s.seen = map[string]seen{}
	if b, err := os.ReadFile(s.cfg.StatePath); err == nil {
		json.Unmarshal(b, &s.seen)
	}
}

func (s *server) saveSeenLocked() {
	b, _ := json.MarshalIndent(s.seen, "", " ")
	os.MkdirAll(filepath.Dir(s.cfg.StatePath), 0o700)
	tmp := s.cfg.StatePath + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, s.cfg.StatePath)
	}
}

// note remembers what is on a port, so a dongle that drops off can still
// be found by its serial.
func (s *server) note(port string, h hostDev) {
	if !h.Present || h.Serial == "" || h.Hub {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.seen[port]
	if old.Serial == h.Serial && time.Since(old.At) < 10*time.Minute {
		return
	}
	s.seen[port] = seen{Serial: h.Serial, Product: h.Product, VIDPID: h.VIDPID, At: time.Now()}
	s.saveSeenLocked()
}

// allow applies the rate limits; it records the action when allowed.
func (s *server) allow(port string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	keep := func(ts []time.Time) []time.Time {
		var out []time.Time
		for _, t := range ts {
			if now.Sub(t) < time.Hour {
				out = append(out, t)
			}
		}
		return out
	}
	h := keep(s.history[port])
	s.global = keep(s.global)
	if n := len(h); n > 0 && now.Sub(h[n-1]) < s.cfg.MinGap {
		return fmt.Errorf("rate limited: last action on %s was %s ago; wait %s", port, now.Sub(h[n-1]).Round(time.Second), (s.cfg.MinGap - now.Sub(h[n-1])).Round(time.Second))
	}
	if len(h) >= s.cfg.MaxPerHour {
		return fmt.Errorf("rate limited: %d actions on %s in the last hour", len(h), port)
	}
	if len(s.global) >= s.cfg.MaxGlobal {
		return fmt.Errorf("rate limited: %d actions in the last hour", len(s.global))
	}
	s.history[port] = append(h, now)
	s.global = append(s.global, now)
	return nil
}

type portView struct {
	passthrough
	Host     hostDev   `json:"host"`
	VM       vmUSB     `json:"vm"`
	LastSeen *seen     `json:"last_seen,omitempty"` // last named device on this port
	PortDev  string    `json:"port_dev"`            // usb1-port2, 1-10-port4
	PortOff  bool      `json:"port_disabled"`
	PowerSw  bool      `json:"power_switching"` // uhubctl can cut VBUS here
	PowerMsg string    `json:"power_note"`
	Stale    bool      `json:"vm_stale"` // QEMU still lists a device the host no longer has
	Hub      string    `json:"hub"`      // the hub the port is on ("1" = root)
	Siblings []string  `json:"siblings"` // other passed-through ports on the same hub: they may blip during an action here
	Log      []logLine `json:"log"`
}

// siblings are the other passed-through ports on the same physical hub
// (not the root hub, whose ports are independent).
func siblings(pts []passthrough, port string) []string {
	hub, _, root := hubOf(port)
	out := []string{}
	if root {
		return out
	}
	for _, p := range pts {
		if h, _, _ := hubOf(p.Port); h == hub && p.Port != port {
			out = append(out, p.Port)
		}
	}
	return out
}

func (s *server) list(ctx context.Context) ([]portView, error) {
	pts, err := s.passthroughs()
	if err != nil {
		return nil, err
	}
	needReconcile := false
	for _, p := range pts {
		if !readHost(p.Port).Present {
			needReconcile = true
			break
		}
	}
	if needReconcile && s.act.TryLock() {
		moved := s.reconcilePorts(ctx)
		s.act.Unlock()
		if moved > 0 {
			if npts, err := s.passthroughs(); err == nil {
				pts = npts
			}
		}
	}
	vm, verr := s.infoUSB(ctx)
	var ports []string
	for _, p := range pts {
		ports = append(ports, p.Port)
	}
	logs, _ := kernelLog(ctx, ports, "-24h")
	out := []portView{}
	for _, p := range pts {
		h := readHost(p.Port)
		s.note(p.Port, h)
		hub, _, _ := hubOf(p.Port)
		v := portView{passthrough: p, Host: h, VM: vm[p.ID], PortDev: portDevName(p.Port), Log: logs[p.Port], Hub: hub, Siblings: siblings(pts, p.Port)}
		if verr != nil {
			v.VM.Line = "VM monitor: " + verr.Error()
		}
		v.Stale = v.VM.Attached && !h.Present
		v.PortOff = readTrim(filepath.Join(portDir(p.Port), "disable")) == "1"
		v.PowerSw, v.PowerMsg = uhubctlFor(ctx, p.Port)
		s.mu.Lock()
		if ls, ok := s.seen[p.Port]; ok {
			v.LastSeen = &ls
		}
		s.mu.Unlock()
		if v.Log == nil {
			v.Log = []logLine{}
		}
		out = append(out, v)
	}
	return out, nil
}

type actionResult struct {
	Port   string    `json:"port"`
	ID     string    `json:"id"`
	Action string    `json:"action"`
	OK     bool      `json:"ok"`
	Detail string    `json:"detail"`
	Steps  []string  `json:"steps"`
	Before hostDev   `json:"before"`
	After  hostDev   `json:"after"`
	VM     vmUSB     `json:"vm"`
	TookMs int64     `json:"took_ms"`
	Warn   string    `json:"warning,omitempty"`
	Log    []logLine `json:"log"` // kernel lines during the action
}

// waitHost polls until the port has a device (or the time is up).
func waitHost(ctx context.Context, port string, d time.Duration) hostDev {
	end := time.Now().Add(d)
	for {
		h := readHost(port)
		if h.Present || time.Now().After(end) || ctx.Err() != nil {
			return h
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (s *server) waitVM(ctx context.Context, id string, want bool, d time.Duration) vmUSB {
	end := time.Now().Add(d)
	for {
		m, err := s.infoUSB(ctx)
		v := m[id]
		if (err == nil && v.Attached == want) || time.Now().After(end) || ctx.Err() != nil {
			return v
		}
		time.Sleep(time.Second)
	}
}

func (s *server) do(ctx context.Context, p passthrough, action string) actionResult {
	start := time.Now()
	r := actionResult{Port: p.Port, ID: p.ID, Action: action, Before: readHost(p.Port)}
	step := func(f string, a ...any) { r.Steps = append(r.Steps, fmt.Sprintf(f, a...)) }
	fail := func(err error) actionResult {
		r.Detail = err.Error()
		return r
	}
	finish := func() actionResult {
		r.After = readHost(p.Port)
		s.note(p.Port, r.After)
		if m, err := s.infoUSB(ctx); err == nil {
			r.VM = m[p.ID]
		}
		r.TookMs = time.Since(start).Milliseconds()
		logs, _ := kernelLog(ctx, []string{p.Port}, start.Add(-time.Second).Format("2006-01-02 15:04:05"))
		r.Log = logs[p.Port]
		return r
	}
	if pts, err := s.passthroughs(); err == nil {
		if sib := siblings(pts, p.Port); len(sib) > 0 {
			r.Warn = "shares hub " + strings.Join(sib, ", ") + "; those may drop for a moment"
		}
	}
	if r.Before.Hub {
		return fail(fmt.Errorf("%s is a hub (%s), not a dongle; refusing", p.Port, r.Before.VIDPID))
	}
	reattachVM := func() (vmUSB, error) {
		args, err := s.deviceArgs(ctx, p.ID)
		if err != nil {
			return vmUSB{}, err
		}
		if _, err := s.monitor(ctx, "device_del "+p.ID); err != nil {
			return vmUSB{}, err
		}
		step("device_del %s", p.ID)
		time.Sleep(1500 * time.Millisecond)
		out, err := s.monitor(ctx, "device_add "+args)
		if err != nil || strings.Contains(strings.ToLower(out), "error") {
			time.Sleep(3 * time.Second)
			out, err = s.monitor(ctx, "device_add "+args)
		}
		if err != nil || strings.Contains(strings.ToLower(out), "error") {
			return vmUSB{}, fmt.Errorf("device_add %s failed (%v %s); the passthrough comes back when the VM restarts", args, err, out)
		}
		step("device_add %s", args)
		return s.waitVM(ctx, p.ID, true, 10*time.Second), nil
	}
	ensureVM := func(h hostDev) vmUSB {
		if !h.Present {
			return vmUSB{}
		}
		v := s.waitVM(ctx, p.ID, true, 4*time.Second)
		if !v.Attached || (r.Before.Present && h.Dev != r.Before.Dev) {
			if rv, err := reattachVM(); err == nil {
				v = rv
			}
		}
		return v
	}
	switch action {
	case "reset":
		if !r.Before.Present {
			return fail(fmt.Errorf("nothing on host port %s to reset", p.Port))
		}
		if err := usbReset(r.Before); err != nil {
			return fail(err)
		}
		step("USBDEVFS_RESET on %03d/%03d", r.Before.Bus, r.Before.Dev)
		time.Sleep(3 * time.Second)
		h := waitHost(ctx, p.Port, 6*time.Second)
		v := ensureVM(h)
		r.OK = h.Present && v.Attached
		r.Detail = map[bool]string{true: "reset; the device is back on the host bus and attached to the VM", false: "reset sent but the device did not come back cleanly"}[r.OK]
	case "reauthorize":
		if !r.Before.Present {
			return fail(fmt.Errorf("nothing on host port %s to re-authorize", p.Port))
		}
		f := filepath.Join("/sys/bus/usb/devices", p.Port, "authorized")
		if err := os.WriteFile(f, []byte("0"), 0); err != nil {
			return fail(err)
		}
		step("authorized=0")
		time.Sleep(2 * time.Second)
		if err := os.WriteFile(f, []byte("1"), 0); err != nil {
			return fail(fmt.Errorf("authorized=1 failed, the device stays off until replugged: %w", err))
		}
		step("authorized=1")
		h := waitHost(ctx, p.Port, 8*time.Second)
		time.Sleep(2 * time.Second)
		v := ensureVM(h)
		r.OK = h.Present && readHost(p.Port).Authorized && v.Attached
		r.Detail = map[bool]string{true: "re-authorized; the device is back on the host bus and attached to the VM", false: "re-authorized but the device is not back on the host bus"}[r.OK]
	case "reattach":
		v, err := reattachVM()
		if err != nil {
			return fail(err)
		}
		r.OK = v.Attached && readHost(p.Port).Present
		switch {
		case r.OK:
			r.Detail = "re-attached; the VM sees " + v.Product + " on guest port " + v.Port
		case !readHost(p.Port).Present:
			r.Detail = "re-attached, but there is no device on host port " + p.Port + "; it attaches by itself when one appears"
		default:
			r.Detail = "re-attached, but the VM does not list the device yet"
		}
	case "port-cycle":
		cycleSysfs := func(offDur time.Duration, msg string) error {
			f := filepath.Join(portDir(p.Port), "disable")
			if err := os.WriteFile(f, []byte("1"), 0); err != nil {
				return fmt.Errorf("disable %s: %w", portDevName(p.Port), err)
			}
			step("%s disable=1 (%s, %s)", portDevName(p.Port), offDur, msg)
			time.Sleep(offDur)
			if err := os.WriteFile(f, []byte("0"), 0); err != nil {
				return fmt.Errorf("re-enable %s failed, the port stays off: %w", portDevName(p.Port), err)
			}
			step("%s disable=0", portDevName(p.Port))
			return nil
		}
		var h hostDev
		if ok, msg := uhubctlFor(ctx, p.Port); ok {
			hub, n, _ := hubOf(p.Port)
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			out, err := exec.CommandContext(cctx, "uhubctl", "-l", hub, "-p", strconv.Itoa(n), "-a", "cycle", "-d", "3").CombinedOutput()
			cancel()
			if err != nil {
				return fail(fmt.Errorf("uhubctl: %v: %s", err, firstLine(string(out))))
			}
			step("uhubctl -l %s -p %d -a cycle -d 3 (%s)", hub, n, msg)
			h = waitHost(ctx, p.Port, 15*time.Second)
		} else {
			if err := cycleSysfs(3*time.Second, "power stays on: "+msg); err != nil {
				return fail(err)
			}
			h = waitHost(ctx, p.Port, 12*time.Second)
		}
		v := ensureVM(h)
		r.OK = h.Present && v.Attached
		r.Detail = map[bool]string{true: "port cycled; the device is on the host bus and attached to the VM", false: "port cycled but nothing enumerated on it"}[h.Present]
		if h.Present && !v.Attached {
			r.Detail = "port cycled; the device is on the host bus, the VM does not list it yet"
		}
	default:
		return fail(fmt.Errorf("unknown action %q", action))
	}
	return finish()
}

func clientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

func (s *server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if len(s.cfg.Allow) > 0 {
			ok := false
			for _, n := range s.cfg.Allow {
				ok = ok || (ip != nil && n.Contains(ip))
			}
			if !ok {
				s.log.Warn("refused: address not allowed", "remote", r.RemoteAddr, "path", r.URL.Path)
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.Token)) != 1 {
			s.mu.Lock()
			s.failed++
			n := s.failed
			s.mu.Unlock()
			s.log.Warn("refused: bad token", "remote", r.RemoteAddr, "path", r.URL.Path, "failures", n)
			time.Sleep(time.Second)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func errJSON(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

var actions = map[string]bool{"reset": true, "reauthorize": true, "reattach": true, "port-cycle": true}

func (s *server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /api/ports", s.auth(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.list(r.Context())
		if err != nil {
			errJSON(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"vmid": s.cfg.VMID, "ports": v, "time": time.Now()})
	}))
	mux.HandleFunc("POST /api/ports/{port}/{action}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		port, action := r.PathValue("port"), r.PathValue("action")
		lg := s.log.With("remote", r.RemoteAddr, "port", port, "action", action, "by", r.Header.Get("X-Requested-By"))
		if !portRe.MatchString(port) || !actions[action] {
			lg.Warn("refused: bad request")
			errJSON(w, http.StatusBadRequest, errors.New("want POST /api/ports/{host port}/{reset|reauthorize|reattach|port-cycle}"))
			return
		}
		p, err := s.lookup(port)
		if err != nil {
			lg.Warn("refused", "err", err)
			errJSON(w, http.StatusForbidden, err)
			return
		}
		if !s.act.TryLock() {
			lg.Warn("refused: another action is running")
			errJSON(w, http.StatusConflict, errors.New("another action is running; try again in a minute"))
			return
		}
		defer s.act.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second) // finish even if the caller hangs up
		defer cancel()
		if !readHost(p.Port).Present && s.reconcilePorts(ctx) > 0 {
			if npts, nerr := s.passthroughs(); nerr == nil {
				for _, np := range npts {
					if np.ID == p.ID && readHost(np.Port).Present {
						res := actionResult{Port: np.Port, ID: p.ID, Action: action, OK: true,
							Detail: "dongle moved to host port " + np.Port + "; updated VM passthrough",
							After:  readHost(np.Port)}
						if m, merr := s.infoUSB(ctx); merr == nil {
							res.VM = m[p.ID]
						}
						lg.Info("action done", "id", p.ID, "ok", res.OK, "detail", res.Detail, "vm", res.VM.Line)
						writeJSON(w, http.StatusOK, res)
						return
					}
				}
			}
		}
		if err := s.allow(port); err != nil {
			lg.Warn("refused", "err", err)
			errJSON(w, http.StatusTooManyRequests, err)
			return
		}
		lg.Info("action start", "id", p.ID, "before", readHost(port))
		res := s.do(ctx, p, action)
		lg.Info("action done", "id", p.ID, "ok", res.OK, "detail", res.Detail, "steps", strings.Join(res.Steps, "; "), "took_ms", res.TookMs, "vm", res.VM.Line)
		writeJSON(w, http.StatusOK, res)
	}))
	return mux
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := loadConfig()
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	s := &server{cfg: cfg, log: log, history: map[string][]time.Time{}}
	s.loadSeen()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Seed what was last on each port from the kernel log (a dongle that
	// dropped off before this started is still known by its serial).
	if pts, err := s.passthroughs(); err == nil {
		var ports []string
		for _, p := range pts {
			ports = append(ports, p.Port)
		}
		_, serials := kernelLog(ctx, ports, "-7d")
		s.mu.Lock()
		for p, sn := range serials {
			if cur, ok := s.seen[p]; !ok || sn.At.After(cur.At) {
				s.seen[p] = sn
			}
		}
		s.saveSeenLocked()
		s.mu.Unlock()
		log.Info("passthroughs", "vmid", cfg.VMID, "ports", strings.Join(ports, " "))
		if s.act.TryLock() {
			moved := s.reconcilePorts(ctx)
			s.act.Unlock()
			if moved > 0 {
				if npts, err := s.passthroughs(); err == nil {
					var nports []string
					for _, p := range npts {
						nports = append(nports, p.Port)
					}
					log.Info("passthroughs updated", "vmid", cfg.VMID, "ports", strings.Join(nports, " "))
				}
			}
		}
	} else {
		log.Warn("VM config", "err", err)
	}
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if s.act.TryLock() {
					s.reconcilePorts(ctx)
					s.act.Unlock()
				}
			}
		}
	}()
	mux := s.routes()
	recoverH := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Error("http handler panic", "method", r.Method, "path", r.URL.Path, "panic", rec, "stack", string(debug.Stack()))
				errJSON(w, http.StatusInternalServerError, errors.New("internal server error"))
			}
		}()
		mux.ServeHTTP(w, r)
	})
	srv := &http.Server{Addr: cfg.Addr, Handler: recoverH, ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Info("listening", "addr", cfg.Addr, "allow", os.Getenv("USBCTL_ALLOW"))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("http", "err", err)
		os.Exit(1)
	}
}
