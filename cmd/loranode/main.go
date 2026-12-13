// Command loranode links a Heltec V3 running the SpectraNode LoRa firmware
// (firmware/heltec-v3) into SpectraNode: it reads the board's JSON lines
// over USB serial, decodes Meshtastic packets (internal/meshtastic), keeps a
// list of the mesh nodes heard, publishes everything on MQTT and serves it
// over HTTP. It also sends the board's commands (mode, sweep range...).
//
//	loranode                 run (LORA_PORT, MQTT_URL, HTTP_ADDR, NODE_NAME, MESH_CHANNELS)
//	loranode ports           list serial ports
package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.bug.st/serial"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/meshtastic"
)

// Packet is one received LoRa packet as published.
type Packet struct {
	Time   time.Time          `json:"time"`
	Preset string             `json:"preset"`
	FreqHz int64              `json:"freq_hz"`
	SF     int                `json:"sf"`
	BW     float64            `json:"bw_khz"`
	RSSI   float64            `json:"rssi"`
	SNR    float64            `json:"snr"`
	Len    int                `json:"len"`
	Hex    string             `json:"hex"`
	Mesh   *meshtastic.Packet `json:"mesh,omitempty"`
	Node   string             `json:"node"` // which LoRa node heard it
}

// MeshNode is what we know about one Meshtastic node.
type MeshNode struct {
	ID        string               `json:"id"`
	User      *meshtastic.User     `json:"user,omitempty"`
	Position  *meshtastic.Position `json:"position,omitempty"`
	PosTime   time.Time            `json:"position_time,omitempty"`
	Telemetry map[string]any       `json:"telemetry,omitempty"`
	FirstSeen time.Time            `json:"first_seen"`
	LastSeen  time.Time            `json:"last_seen"`
	Packets   int                  `json:"packets"`
	LastRSSI  float64              `json:"last_rssi"`
	LastSNR   float64              `json:"last_snr"`
	Hops      int                  `json:"hops_away"`
	Presets   map[string]int       `json:"presets"`
	Texts     int                  `json:"texts"`
}

type service struct {
	log   *slog.Logger
	bus   *bus.Bus
	node  string
	port  string
	dir   string
	chans []meshtastic.Channel

	mu        sync.Mutex
	w         io.Writer
	connected bool
	status    json.RawMessage
	sweep     json.RawMessage
	sweepAt   time.Time
	meter     json.RawMessage
	probe     json.RawMessage
	mode      string
	packets   []Packet
	nodes     map[string]*MeshNode
	crcErrs   int
	cads      map[string]int
	relays    map[string]int
	ota       json.RawMessage
	wifiNets  []string                   // SSIDs saved on the board (passwords never leave it)
	peers     map[string]json.RawMessage // SpectraNode nodes seen over Bluetooth, by node id
	peerSeen  map[string]time.Time
	peerPkts  []json.RawMessage // LoRa packets other nodes announced that ours missed
	fwDir     string
	lastLine  time.Time
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if len(os.Args) > 1 && os.Args[1] == "ports" {
		ps, err := serial.GetPortsList()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for _, p := range ps {
			fmt.Println(p)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := &service{log: log, node: env.String("NODE_NAME", "heltec"), port: env.String("LORA_PORT", ""),
		dir: env.String("DATA_DIR", "./loranode-data"), nodes: map[string]*MeshNode{}, cads: map[string]int{}, relays: map[string]int{}, peers: map[string]json.RawMessage{}, peerSeen: map[string]time.Time{},
		fwDir: env.String("FIRMWARE_DIR", "./firmware")}
	s.chans = meshtastic.DefaultChannels()
	if extra, err := meshtastic.ParseChannels(env.String("MESH_CHANNELS", "")); err != nil {
		log.Error("MESH_CHANNELS", "err", err)
		os.Exit(2)
	} else {
		s.chans = append(extra, s.chans...)
	}
	os.MkdirAll(s.dir, 0o755)
	s.load()
	// MQTT may take a while (or need macOS's local-network permission):
	// serial and HTTP don't wait for it.
	go func() {
		b, err := bus.Connect(bus.ConfigFromEnv("lora"), log)
		if err != nil {
			log.Warn("no MQTT; HTTP only", "err", err)
			return
		}
		b.Subscribe(b.Topic(s.node, "cmd"), func(_ string, p []byte) { s.command(string(p)) })
		s.mu.Lock()
		s.bus = b
		s.mu.Unlock()
		s.publishStatus()
	}()
	go s.serialLoop(ctx)
	go s.saveLoop(ctx)
	addr := env.String("HTTP_ADDR", ":8085")
	srv := &http.Server{Addr: addr, Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	log.Info("loranode", "http", addr, "node", s.node)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Error("http", "err", err)
	}
	s.save()
}

// findPort picks the board: LORA_PORT, else the first USB serial port.
func (s *service) findPort() string {
	if s.port != "" {
		return s.port
	}
	ps, _ := serial.GetPortsList()
	sort.Strings(ps)
	for _, p := range ps {
		if strings.Contains(p, "usbserial") || strings.Contains(p, "ttyUSB") || strings.Contains(p, "SLAB") || strings.Contains(p, "ttyACM") {
			return p
		}
	}
	return ""
}

func (s *service) serialLoop(ctx context.Context) {
	for ctx.Err() == nil {
		p := s.findPort()
		if p == "" {
			s.log.Warn("no LoRa board on USB; retrying")
			sleepCtx(ctx, 5*time.Second)
			continue
		}
		port, err := serial.Open(p, &serial.Mode{BaudRate: 115200})
		if err != nil {
			s.log.Warn("open", "port", p, "err", err)
			sleepCtx(ctx, 5*time.Second)
			continue
		}
		port.SetDTR(false) // DTR/RTS reset the ESP32 on some adapters
		port.SetRTS(false)
		s.mu.Lock()
		s.w, s.connected = port, true
		s.mu.Unlock()
		s.log.Info("board connected", "port", p)
		s.publishStatus()
		pctx, cancel := context.WithCancel(ctx)
		go func() { // keep the board's HOST indicator lit and its status fresh
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			n := 0
			for {
				select {
				case <-pctx.Done():
					return
				case <-t.C:
					s.send("ping")
					if n%6 == 0 {
						s.send("status")
					}
					n++
				}
			}
		}()
		s.send("status")
		sc := bufio.NewScanner(port)
		sc.Buffer(make([]byte, 1<<16), 1<<20)
		for sc.Scan() {
			s.line(sc.Bytes())
		}
		cancel()
		port.Close()
		s.mu.Lock()
		s.w, s.connected = nil, false
		s.mu.Unlock()
		s.publishStatus()
		if ctx.Err() == nil {
			s.log.Warn("board disconnected", "err", sc.Err())
			sleepCtx(ctx, 2*time.Second)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (s *service) send(cmd string) error {
	s.mu.Lock()
	w := s.w
	s.mu.Unlock()
	if w == nil {
		return fmt.Errorf("board not connected")
	}
	_, err := w.Write([]byte(cmd + "\n"))
	return err
}

// command passes a command to the board (from HTTP or MQTT).
func (s *service) command(c string) error {
	c = strings.TrimSpace(c)
	if c == "" || len(c) > 100 || strings.ContainsAny(c, "\r\n") {
		return fmt.Errorf("bad command")
	}
	return s.send(c)
}

func (s *service) mqtt() *bus.Bus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bus
}

func (s *service) publish(topic string, retained bool, v any) {
	if b := s.mqtt(); b != nil {
		b.PublishJSON(b.Topic(s.node, topic), retained, v)
	}
}

func (s *service) publishStatus() {
	s.mu.Lock()
	st := map[string]any{"node": s.node, "connected": s.connected, "mode": s.mode, "board": s.status, "updated": time.Now().UTC()}
	s.mu.Unlock()
	s.publish("status", true, st)
}

// line handles one JSON line from the board.
func (s *service) line(b []byte) {
	var m struct {
		T      string  `json:"t"`
		Mode   string  `json:"mode"`
		Preset string  `json:"preset"`
		Freq   float64 `json:"freq"`
		SF     int     `json:"sf"`
		BW     float64 `json:"bw"`
		RSSI   float64 `json:"rssi"`
		SNR    float64 `json:"snr"`
		Len    int     `json:"len"`
		Hex    string  `json:"hex"`
	}
	var kind struct {
		T string `json:"t"`
	}
	if json.Unmarshal(b, &kind) != nil {
		return
	}
	// Only packet-like lines carry scalar rssi; a sweep's rssi is an array.
	if kind.T == "lora" || kind.T == "lora_crc" || kind.T == "cad" || kind.T == "mode" || kind.T == "status" || kind.T == "hello" {
		json.Unmarshal(b, &m)
	}
	m.T = kind.T
	raw := json.RawMessage(append([]byte(nil), b...))
	now := time.Now()
	s.mu.Lock()
	s.lastLine = now
	s.mu.Unlock()
	switch m.T {
	case "hello", "status":
		s.mu.Lock()
		s.status = raw
		if m.Mode != "" {
			s.mode = m.Mode
		}
		s.mu.Unlock()
		s.publishStatus()
	case "mode":
		s.mu.Lock()
		s.mode = m.Mode
		s.mu.Unlock()
		s.publishStatus()
	case "sweep":
		s.mu.Lock()
		s.sweep, s.sweepAt = raw, now
		s.mu.Unlock()
		s.publish("sweep", false, raw)
	case "meter":
		s.mu.Lock()
		s.meter = raw
		s.mu.Unlock()
		s.publish("meter", false, raw)
	case "probe":
		s.mu.Lock()
		s.probe = raw
		s.mu.Unlock()
		s.publish("probe", true, raw)
	case "cad":
		s.mu.Lock()
		s.cads[m.Preset]++
		s.mu.Unlock()
	case "relay", "relay_cancel":
		s.mu.Lock()
		s.relays[m.T]++
		s.mu.Unlock()
		s.publish("relay", false, raw)
		s.log.Info(m.T, "line", string(b))
	case "peer":
		var p struct {
			Node string `json:"node"`
		}
		if json.Unmarshal(b, &p) == nil && p.Node != "" {
			s.mu.Lock()
			s.peers[p.Node], s.peerSeen[p.Node] = raw, now
			s.mu.Unlock()
		}
		s.publish("peer", false, raw)
	case "peer_packet":
		s.mu.Lock()
		s.peerPkts = append(s.peerPkts, raw)
		if len(s.peerPkts) > 500 {
			s.peerPkts = s.peerPkts[len(s.peerPkts)-500:]
		}
		s.mu.Unlock()
		s.publish("peer_packet", false, raw)
	case "wifi":
		var w struct {
			Networks []string `json:"networks"`
		}
		if json.Unmarshal(b, &w) == nil && w.Networks != nil {
			s.mu.Lock()
			s.wifiNets = w.Networks
			s.mu.Unlock()
		}
	case "ota":
		s.mu.Lock()
		s.ota = raw
		s.mu.Unlock()
		s.publish("ota", false, raw)
		s.log.Info("ota", "line", string(b))
	case "lora_crc":
		s.mu.Lock()
		s.crcErrs++
		s.mu.Unlock()
	case "lora":
		s.packet(m.Preset, m.Freq, m.SF, m.BW, m.RSSI, m.SNR, m.Len, m.Hex, now)
	}
}

func (s *service) packet(preset string, freq float64, sf int, bw, rssi, snr float64, n int, hx string, now time.Time) {
	p := Packet{Time: now.UTC(), Preset: preset, FreqHz: int64(freq*1e6 + 0.5), SF: sf, BW: bw, RSSI: rssi, SNR: snr, Len: n, Hex: hx, Node: s.node}
	if raw, err := hex.DecodeString(hx); err == nil && len(raw) >= 16 {
		if mp, err := meshtastic.Decode(raw, s.chans); err == nil {
			p.Mesh = &mp
		}
	}
	s.mu.Lock()
	s.packets = append(s.packets, p)
	if len(s.packets) > 2000 {
		s.packets = s.packets[len(s.packets)-2000:]
	}
	if p.Mesh != nil {
		nd := s.nodes[p.Mesh.FromID]
		if nd == nil {
			nd = &MeshNode{ID: p.Mesh.FromID, FirstSeen: now.UTC(), Presets: map[string]int{}}
			s.nodes[p.Mesh.FromID] = nd
		}
		nd.LastSeen, nd.Packets, nd.LastRSSI, nd.LastSNR, nd.Hops = now.UTC(), nd.Packets+1, rssi, snr, p.Mesh.Hops
		nd.Presets[preset]++
		if d := p.Mesh.Data; d != nil {
			switch {
			case d.User != nil:
				nd.User = d.User
			case d.Position != nil:
				nd.Position, nd.PosTime = d.Position, now.UTC()
			case d.Telemetry != nil:
				if nd.Telemetry == nil {
					nd.Telemetry = map[string]any{}
				}
				for k, v := range d.Telemetry {
					nd.Telemetry[k] = v
				}
			case d.Text != "":
				nd.Texts++
			}
		}
	}
	s.mu.Unlock()
	s.publish("packet", false, p)
	if p.Mesh != nil && p.Mesh.Data != nil && p.Mesh.Data.Text != "" {
		// For the codex: what was said, by whom, on which preset.
		s.mu.Lock()
		name := p.Mesh.FromID
		if nd := s.nodes[p.Mesh.FromID]; nd != nil && nd.User != nil && nd.User.LongName != "" {
			name = nd.User.LongName + " (" + p.Mesh.FromID + ")"
		}
		s.mu.Unlock()
		if b := s.mqtt(); b != nil {
			b.PublishJSON(b.Topic("text"), false, map[string]any{"id": fmt.Sprintf("mesh-%08x-%08x", p.Mesh.From, p.Mesh.ID),
				"time": p.Time, "freq_hz": p.FreqHz, "preset": preset, "channel": p.Mesh.ChanName, "from": p.Mesh.FromID, "from_name": name,
				"to": p.Mesh.ToID, "broadcast": p.Mesh.Broadcast, "text": p.Mesh.Data.Text, "rssi": rssi, "snr": snr, "node": s.node})
		}
	}
	what := "encrypted"
	if p.Mesh != nil && p.Mesh.Data != nil {
		what = p.Mesh.Data.Port
	}
	from := ""
	if p.Mesh != nil {
		from = p.Mesh.FromID
	}
	s.log.Info("packet", "preset", preset, "from", from, "what", what, "rssi", rssi, "snr", snr, "len", n)
}

// ---------------------------------------------------------------- persistence

func (s *service) path() string { return filepath.Join(s.dir, "mesh-nodes.json") }

func (s *service) load() {
	if b, err := os.ReadFile(s.path()); err == nil {
		json.Unmarshal(b, &s.nodes)
	}
}

func (s *service) save() {
	s.mu.Lock()
	b, err := json.MarshalIndent(s.nodes, "", " ")
	s.mu.Unlock()
	if err == nil {
		os.WriteFile(s.path()+".tmp", b, 0o644)
		os.Rename(s.path()+".tmp", s.path())
	}
}

func (s *service) saveLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.save()
			s.mu.Lock()
			nodes := make([]*MeshNode, 0, len(s.nodes))
			for _, n := range s.nodes {
				nodes = append(nodes, n)
			}
			s.mu.Unlock()
			s.publish("nodes", true, nodes)
		}
	}
}

// ---------------------------------------------------------------- HTTP

// lanAddr is how the board should reach this bridge: PUBLIC_ADDR, else the
// address this request came in on (with the port).
func lanAddr(r *http.Request) string {
	if a := env.String("PUBLIC_ADDR", ""); a != "" {
		return a
	}
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if h, p, err := net.SplitHostPort(la.String()); err == nil && h != "127.0.0.1" && h != "::1" {
			return net.JoinHostPort(h, p)
		}
	}
	// a request from this machine: use its first LAN IPv4
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() && ipn.IP.To4() != nil && ipn.IP.IsPrivate() {
				return net.JoinHostPort(ipn.IP.String(), "8085")
			}
		}
	}
	return r.Host
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func (s *service) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /api/lora/status", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		writeJSON(w, map[string]any{"node": s.node, "connected": s.connected, "mode": s.mode, "board": s.status, "relays": s.relays, "ota": s.ota,
			"packets": len(s.packets), "crc_errors": s.crcErrs, "cad_hits": s.cads, "mesh_nodes": len(s.nodes), "last_line": s.lastLine})
	})
	mux.HandleFunc("GET /api/lora/packets", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if n <= 0 || n > 2000 {
			n = 200
		}
		s.mu.Lock()
		out := make([]Packet, 0, n)
		for i := len(s.packets) - 1; i >= 0 && len(out) < n; i-- {
			out = append(out, s.packets[i])
		}
		s.mu.Unlock()
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/lora/nodes", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		out := make([]*MeshNode, 0, len(s.nodes))
		for _, n := range s.nodes {
			cp := *n
			out = append(out, &cp)
		}
		s.mu.Unlock()
		sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/lora/sweep", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		writeJSON(w, map[string]any{"sweep": s.sweep, "time": s.sweepAt, "meter": s.meter, "probe": s.probe})
	})
	// Fast OTA: the bridge serves the firmware it holds and tells the board
	// to fetch it over Wi-Fi (the board keeps the old image if it fails).
	mux.HandleFunc("GET /firmware/{file}", func(w http.ResponseWriter, r *http.Request) {
		f := filepath.Base(r.PathValue("file"))
		if !strings.HasSuffix(f, ".bin") {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(s.fwDir, f))
	})
	mux.HandleFunc("POST /api/lora/ota", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL  string `json:"url"`
			File string `json:"file"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
		if req.URL == "" {
			if req.File == "" {
				req.File = "heltec-v3.bin"
			}
			if _, err := os.Stat(filepath.Join(s.fwDir, filepath.Base(req.File))); err != nil {
				http.Error(w, "no "+req.File+" in "+s.fwDir, http.StatusNotFound)
				return
			}
			req.URL = "http://" + lanAddr(r) + "/firmware/" + filepath.Base(req.File)
		}
		if err := s.command("ota " + req.URL); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]string{"ota": req.URL})
	})
	mux.HandleFunc("GET /api/lora/peers", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		type peer struct {
			Info     json.RawMessage `json:"info"`
			LastSeen time.Time       `json:"last_seen"`
		}
		ps := map[string]peer{}
		for k, v := range s.peers {
			ps[k] = peer{v, s.peerSeen[k]}
		}
		pk := s.peerPkts
		if len(pk) > 100 {
			pk = pk[len(pk)-100:]
		}
		writeJSON(w, map[string]any{"peers": ps, "packets": pk})
	})
	// Wi-Fi networks the board may join (for OTA): up to five, the
	// strongest in range is used. Passwords go to the board only.
	mux.HandleFunc("GET /api/lora/wifi", func(w http.ResponseWriter, _ *http.Request) {
		s.send("wifi list")
		time.Sleep(400 * time.Millisecond)
		s.mu.Lock()
		nets := append([]string{}, s.wifiNets...)
		s.mu.Unlock()
		writeJSON(w, map[string]any{"networks": nets, "max": 5})
	})
	mux.HandleFunc("POST /api/lora/wifi", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ SSID, Password string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.SSID == "" ||
			strings.ContainsAny(req.SSID+req.Password, "|\r\n") {
			http.Error(w, "need ssid and password (no | or newlines)", http.StatusBadRequest)
			return
		}
		if err := s.send("wifi add " + req.SSID + "|" + req.Password); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]string{"saved": req.SSID})
	})
	mux.HandleFunc("DELETE /api/lora/wifi/{ssid}", func(w http.ResponseWriter, r *http.Request) {
		ssid := r.PathValue("ssid")
		if ssid == "" || strings.ContainsAny(ssid, "|\r\n") {
			http.Error(w, "bad ssid", http.StatusBadRequest)
			return
		}
		if err := s.send("wifi del " + ssid); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]string{"removed": ssid})
	})
	mux.HandleFunc("POST /api/lora/cmd", func(w http.ResponseWriter, r *http.Request) {
		var c struct {
			Cmd string `json:"cmd"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&c); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.command(c.Cmd); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]string{"sent": c.Cmd})
	})
	return mux
}
