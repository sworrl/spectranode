// Package js8 speaks JS8Call's TCP API: newline-delimited JSON objects of
// the form {"type": "RX.DIRECTED", "value": "...", "params": {...}} in
// both directions (JS8Call → File → Settings → Reporting → TCP Server API,
// default port 2442; "Accept TCP Requests" must be on to transmit).
package js8

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Message is one API frame.
type Message struct {
	Type   string         `json:"type"`
	Value  string         `json:"value"`
	Params map[string]any `json:"params"`
}

// Parse decodes one line from the API.
func Parse(line []byte) (Message, error) {
	var m Message
	if err := json.Unmarshal(line, &m); err != nil {
		return m, fmt.Errorf("js8 api: %w", err)
	}
	if m.Type == "" {
		return m, fmt.Errorf("js8 api: frame without type")
	}
	return m, nil
}

func (m Message) str(k string) string {
	switch v := m.Params[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return fmt.Sprint(v)
	}
	return ""
}

func (m Message) num(k string) (float64, bool) {
	switch v := m.Params[k].(type) {
	case float64:
		return v, true
	case string:
		var f float64
		_, err := fmt.Sscan(strings.TrimSpace(v), &f)
		return f, err == nil
	}
	return 0, false
}

func (m Message) utc() time.Time {
	if ms, ok := m.num("UTC"); ok && ms > 0 {
		return time.UnixMilli(int64(ms)).UTC()
	}
	return time.Now().UTC()
}

// RF is the signal report common to received frames.
type RF struct {
	SNR      int   `json:"snr"`
	DialHz   int64 `json:"dial_hz"`
	OffsetHz int   `json:"offset_hz"`
	FreqHz   int64 `json:"freq_hz"`
	Speed    int   `json:"speed"`
}

func (m Message) rf() RF {
	snr, _ := m.num("SNR")
	dial, _ := m.num("DIAL")
	off, _ := m.num("OFFSET")
	freq, _ := m.num("FREQ")
	speed, _ := m.num("SPEED")
	return RF{SNR: int(snr), DialHz: int64(dial), OffsetHz: int(off), FreqHz: int64(freq), Speed: int(speed)}
}

// Position is a station location derived from its Maidenhead grid.
type Position struct {
	Grid string  `json:"grid"`
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}

func position(grid string) *Position {
	grid = strings.TrimSpace(grid)
	if lat, lon, err := GridToLatLon(grid); err == nil {
		return &Position{Grid: strings.ToUpper(grid), Lat: lat, Lon: lon}
	}
	return nil
}

// Directed is a decoded RX.DIRECTED frame.
type Directed struct {
	Time     time.Time `json:"time"`
	From     string    `json:"from"`
	To       string    `json:"to"`
	Group    bool      `json:"group"` // To is an @GROUP
	Cmd      string    `json:"cmd,omitempty"`
	Text     string    `json:"text"`
	Extra    string    `json:"extra,omitempty"`
	Position *Position `json:"position,omitempty"` // of From
	RF
}

// Directed returns the frame as a Directed message, if it is one.
func (m Message) Directed() (Directed, bool) {
	if m.Type != "RX.DIRECTED" {
		return Directed{}, false
	}
	to := m.str("TO")
	text := m.str("TEXT")
	if text == "" {
		text = strings.TrimSpace(m.Value)
	}
	return Directed{
		Time:     m.utc(),
		From:     m.str("FROM"),
		To:       to,
		Group:    strings.HasPrefix(to, "@"),
		Cmd:      m.str("CMD"),
		Text:     text,
		Extra:    m.str("EXTRA"),
		Position: position(m.str("GRID")),
		RF:       m.rf(),
	}, true
}

// Spot is a decoded RX.SPOT frame (a heard station).
type Spot struct {
	Time     time.Time `json:"time"`
	Call     string    `json:"call"`
	Position *Position `json:"position,omitempty"`
	RF
}

func (m Message) Spot() (Spot, bool) {
	if m.Type != "RX.SPOT" {
		return Spot{}, false
	}
	return Spot{Time: m.utc(), Call: m.str("CALL"), Position: position(m.str("GRID")), RF: m.rf()}, true
}

// Activity is a decoded RX.ACTIVITY frame (any decoded text on the band).
type Activity struct {
	Time time.Time `json:"time"`
	Text string    `json:"text"`
	RF
}

func (m Message) Activity() (Activity, bool) {
	if m.Type != "RX.ACTIVITY" {
		return Activity{}, false
	}
	return Activity{Time: m.utc(), Text: strings.TrimSpace(m.Value), RF: m.rf()}, true
}

// SendMessage builds a TX.SEND_MESSAGE frame. JS8Call queues the text
// exactly as if typed, so "@GHOSTNET hello" is a directed group message.
func SendMessage(text string) Message {
	return Message{Type: "TX.SEND_MESSAGE", Value: text, Params: map[string]any{"_ID": time.Now().UnixMilli()}}
}
