package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sworrl/spectranode/internal/js8"
)

type fakePub struct{ msgs map[string][]byte }

func (f *fakePub) Topic(p ...string) string { return "sn/js8/" + strings.Join(p, "/") }
func (f *fakePub) Publish(t string, _ bool, b []byte) error {
	f.msgs[t] = b
	return nil
}
func (f *fakePub) PublishJSON(t string, r bool, v any) error {
	b, _ := json.Marshal(v)
	return f.Publish(t, r, b)
}

type fakeJS8 struct{ sent []js8.Message }

func (f *fakeJS8) Send(m js8.Message) error {
	f.sent = append(f.sent, m)
	return nil
}

func newTestBridge(cfg config) (*bridge, *fakePub, *fakeJS8) {
	p, j := &fakePub{msgs: map[string][]byte{}}, &fakeJS8{}
	return &bridge{cfg: cfg, pub: p, js8: j, log: slog.Default(), station: map[string]any{}}, p, j
}

func TestDirectedRouting(t *testing.T) {
	b, p, _ := newTestBridge(config{Nets: []string{"@GHOSTNET"}, Raw: true})
	m, _ := js8.Parse([]byte(`{"type":"RX.DIRECTED","value":"x","params":{"FROM":"N0CALL","TO":"@GHOSTNET","GRID":"EM48","SNR":-5}}`))
	b.onFrame(m)
	for _, topic := range []string{"sn/js8/raw/rx/directed", "sn/js8/rx/directed", "sn/js8/net/GHOSTNET"} {
		if _, ok := p.msgs[topic]; !ok {
			t.Errorf("nothing published on %s (got %v)", topic, keys(p.msgs))
		}
	}

	p.msgs = map[string][]byte{}
	m, _ = js8.Parse([]byte(`{"type":"RX.DIRECTED","value":"x","params":{"FROM":"N0CALL","TO":"@OTHER"}}`))
	b.onFrame(m)
	if _, ok := p.msgs["sn/js8/net/OTHER"]; ok {
		t.Error("unwatched group was published to net/")
	}
}

func TestTXGate(t *testing.T) {
	b, p, j := newTestBridge(config{})
	b.onTX("", []byte(`{"to":"@GHOSTNET","text":"hi"}`))
	if len(j.sent) != 0 {
		t.Fatal("transmitted while JS8_TX_ENABLED=false")
	}
	if !strings.Contains(string(p.msgs["sn/js8/tx/result"]), "disabled") {
		t.Errorf("result = %s", p.msgs["sn/js8/tx/result"])
	}

	b, _, j = newTestBridge(config{TXEnabled: true, TXAllowTo: []string{"@GHOSTNET"}})
	b.onTX("", []byte(`{"to":"@ghostnet","text":"  checking\nin  "}`))
	b.onTX("", []byte(`{"to":"@ALLCALL","text":"nope"}`))
	if len(j.sent) != 1 || j.sent[0].Value != "@GHOSTNET checking in" || j.sent[0].Type != "TX.SEND_MESSAGE" {
		t.Fatalf("sent = %+v", j.sent)
	}
}

func keys(m map[string][]byte) []string {
	var k []string
	for t := range m {
		k = append(k, t)
	}
	return k
}

func TestDialSync(t *testing.T) {
	b, _, j := newTestBridge(config{})
	b.onDial("", []byte(`{"freq_hz":14078000,"running":true}`))
	b.onDial("", []byte(`{"freq_hz":14078000,"running":true}`)) // unchanged: no resend
	if len(j.sent) != 1 || j.sent[0].Type != "RIG.SET_FREQ" || j.sent[0].Params["DIAL"] != int64(14078000) {
		t.Fatalf("sent = %+v", j.sent)
	}
	b.onLink(true) // reconnect re-pushes
	if len(j.sent) != 2 {
		t.Fatalf("dial not re-sent on reconnect: %+v", j.sent)
	}
}

func TestTXFrequencyGate(t *testing.T) {
	tech10m, _ := parseRange("28000000-28300000")
	b, p, j := newTestBridge(config{TXEnabled: true, TXRanges: []freqRange{tech10m}})
	req := []byte(`{"to":"@GHOSTNET","text":"hi"}`)

	b.onTX("", req) // dial unknown
	if len(j.sent) != 0 {
		t.Fatal("transmitted with unknown frequency")
	}
	rig := func(freq int) {
		m, _ := js8.Parse([]byte(fmt.Sprintf(`{"type":"RIG.FREQ","value":"","params":{"DIAL":%d,"FREQ":%d,"OFFSET":1500}}`, freq-1500, freq)))
		b.onFrame(m)
	}
	rig(7_079_500) // 40 m: not a Technician band
	b.onTX("", req)
	if len(j.sent) != 0 || !strings.Contains(string(p.msgs["sn/js8/tx/result"]), "outside") {
		t.Fatalf("transmitted on 40 m: %s", p.msgs["sn/js8/tx/result"])
	}
	rig(28_079_500)
	b.onTX("", req)
	if len(j.sent) != 1 {
		t.Fatalf("did not transmit on 10 m: %s", p.msgs["sn/js8/tx/result"])
	}
}
