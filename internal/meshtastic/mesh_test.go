package meshtastic

import (
	"encoding/binary"
	"testing"
)

// The stock LongFast primary channel hashes to 8: that is the channel byte
// every default Meshtastic node puts in its packets.
func TestLongFastHash(t *testing.T) {
	if h := (Channel{Name: "LongFast", Key: DefaultKey}).Hash(); h != 8 {
		t.Fatalf("LongFast hash %d, want 8", h)
	}
}

func varint(b []byte, v uint64) []byte { return binary.AppendUvarint(b, v) }

// A text packet built the way a node builds one decrypts and decodes.
func TestDecodeText(t *testing.T) {
	data := varint(nil, 1<<3|0)
	data = varint(data, 1) // portnum TEXT_MESSAGE_APP
	msg := []byte("hello from the RV")
	data = varint(data, 2<<3|2)
	data = varint(data, uint64(len(msg)))
	data = append(data, msg...)
	from, id := uint32(0xa1b2c3d4), uint32(0x01020304)
	enc, _ := Crypt(DefaultKey, from, id, data)
	raw := make([]byte, 16)
	binary.LittleEndian.PutUint32(raw[0:], 0xffffffff)
	binary.LittleEndian.PutUint32(raw[4:], from)
	binary.LittleEndian.PutUint32(raw[8:], id)
	raw[12] = 3<<5 | 2 // hop_start 3, hop_limit 2
	raw[13] = 8        // LongFast
	raw = append(raw, enc...)
	p, err := Decode(raw, DefaultChannels())
	if err != nil {
		t.Fatal(err)
	}
	if p.Encrypted || p.Data == nil || p.Data.Text != "hello from the RV" || p.ChanName != "LongFast" || p.Hops != 1 || !p.Broadcast || p.FromID != "!a1b2c3d4" {
		t.Fatalf("decoded %+v / %+v", p, p.Data)
	}
}

func TestParseChannels(t *testing.T) {
	cs, err := ParseChannels("Private=AQ==,Clear=AA==")
	if err != nil || len(cs) != 2 || string(cs[0].Key) != string(DefaultKey) || cs[1].Key != nil {
		t.Fatalf("%v %+v", err, cs)
	}
}
