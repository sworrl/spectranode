package main

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// event is one MQTT message as forwarded to browsers.
type event struct {
	Topic   string          `json:"topic"` // without the prefix, e.g. "iss/position"
	Payload json.RawMessage `json:"payload"`
	Time    time.Time       `json:"time"`
}

// store keeps the latest message per topic, a rolling JS8 log persisted
// to disk, and fans live events out to SSE subscribers.
type store struct {
	prefix string
	log    *slog.Logger

	mu      sync.RWMutex
	latest  map[string]event
	js8     []event // rx/directed + rx/activity, oldest first
	spots   map[string]event
	subs    map[chan event]struct{}
	logFile *os.File
	logPath string

	onImage func(file string)
}

const js8Keep = 2000

func newStore(prefix, logPath string, log *slog.Logger) (*store, error) {
	s := &store{prefix: prefix, log: log, latest: map[string]event{}, spots: map[string]event{},
		subs: map[chan event]struct{}{}, logPath: logPath}
	if f, err := os.Open(logPath); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var e event
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				s.addJS8(e)
			}
		}
		f.Close()
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	s.logFile = f
	return s, nil
}

func (s *store) addJS8(e event) {
	if strings.HasSuffix(e.Topic, "rx/spot") {
		var sp struct {
			Call string `json:"call"`
		}
		if json.Unmarshal(e.Payload, &sp) == nil && sp.Call != "" {
			s.spots[sp.Call] = e
		}
		return
	}
	s.js8 = append(s.js8, e)
	if len(s.js8) > js8Keep*2 {
		s.js8 = append([]event(nil), s.js8[len(s.js8)-js8Keep:]...)
	}
}

func (s *store) ingest(topic string, payload []byte) {
	t := strings.TrimPrefix(topic, s.prefix+"/")
	if strings.HasPrefix(t, "js8/raw/") {
		return // verbatim duplicates of what we already handle
	}
	if !json.Valid(payload) {
		// plain-text payloads such as status "online"
		b, _ := json.Marshal(string(payload))
		payload = b
	}
	e := event{Topic: t, Payload: append(json.RawMessage(nil), payload...), Time: time.Now().UTC()}

	s.mu.Lock()
	s.latest[t] = e
	switch t {
	case "js8/rx/directed", "js8/rx/activity", "js8/rx/spot":
		s.addJS8(e)
		if b, err := json.Marshal(e); err == nil {
			s.logFile.Write(append(b, '\n'))
		}
	}
	for c := range s.subs {
		select {
		case c <- e:
		default: // slow browser: drop rather than block MQTT
		}
	}
	s.mu.Unlock()

	if t == "iss/sstv/image" && s.onImage != nil {
		var m struct {
			File string `json:"file"`
		}
		if json.Unmarshal(payload, &m) == nil && m.File != "" {
			s.onImage(m.File)
		}
	}
}

// snapshot returns latest state, excluding the high-churn JS8 feeds
// (served separately via js8History).
func (s *store) snapshot() map[string]event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]event, len(s.latest))
	for k, v := range s.latest {
		if !strings.HasPrefix(k, "js8/rx/") {
			out[k] = v
		}
	}
	return out
}

func (s *store) js8History(limit int, spotsSince time.Duration) (msgs []event, spots []event) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	start := max(0, len(s.js8)-limit)
	msgs = append(msgs, s.js8[start:]...)
	cut := time.Now().Add(-spotsSince)
	for _, e := range s.spots {
		if e.Time.After(cut) {
			spots = append(spots, e)
		}
	}
	return msgs, spots
}

func (s *store) subscribe() (chan event, func()) {
	c := make(chan event, 256)
	s.mu.Lock()
	s.subs[c] = struct{}{}
	s.mu.Unlock()
	return c, func() {
		s.mu.Lock()
		delete(s.subs, c)
		s.mu.Unlock()
	}
}
