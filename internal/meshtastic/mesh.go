// Package meshtastic decodes Meshtastic LoRa packets heard over the air:
// the 16-byte radio header, the channel hash, AES-CTR decryption with the
// channel key (the public default key unless the user adds their own), and
// the protobuf payloads worth showing (text, position, node info,
// telemetry, routing). No Meshtastic library or protobuf compiler is used;
// the few messages needed are read field by field.
package meshtastic

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

// DefaultKey is the expansion of the default channel PSK ("AQ==", key 1)
// that every stock node uses for its primary channel.
var DefaultKey = []byte{0xd4, 0xf1, 0xbb, 0x3a, 0x20, 0x29, 0x07, 0x59, 0xf0, 0xbc, 0xff, 0xab, 0xcf, 0x4e, 0x69, 0x01}

// Presets are the modem presets; a stock primary channel is named after its
// preset, which sets both its frequency slot and its channel hash.
var Presets = []string{"LongFast", "LongSlow", "LongModerate", "VeryLongSlow", "MediumSlow", "MediumFast", "ShortSlow", "ShortFast", "ShortTurbo"}

// Channel is a name + key pair we can decrypt.
type Channel struct {
	Name string
	Key  []byte
}

// Hash is Meshtastic's one-byte channel hash: XOR of the name's bytes
// XOR the XOR of the key's bytes.
func (c Channel) Hash() byte {
	var h byte
	for i := 0; i < len(c.Name); i++ {
		h ^= c.Name[i]
	}
	for _, b := range c.Key {
		h ^= b
	}
	return h
}

// DefaultChannels are the stock primary channels of every preset.
func DefaultChannels() []Channel {
	out := make([]Channel, len(Presets))
	for i, p := range Presets {
		out[i] = Channel{Name: p, Key: DefaultKey}
	}
	return out
}

// ParseChannels reads "name=base64key,..." (a key of "AQ==" or 1 byte n
// means the default key with its last byte replaced, as the firmware does).
func ParseChannels(s string) ([]Channel, error) {
	var out []Channel
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, k, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("channel %q: want name=base64key", part)
		}
		key, err := base64.StdEncoding.DecodeString(k)
		if err != nil {
			return nil, fmt.Errorf("channel %q: %w", name, err)
		}
		switch len(key) {
		case 1:
			if key[0] == 0 {
				key = nil // no encryption
				break
			}
			d := append([]byte(nil), DefaultKey...)
			d[15] += key[0] - 1
			key = d
		case 0, 16, 32:
		default:
			return nil, fmt.Errorf("channel %q: key must be 1, 16 or 32 bytes", name)
		}
		out = append(out, Channel{Name: name, Key: key})
	}
	return out, nil
}

// Header is the clear-text radio header.
type Header struct {
	To       uint32 `json:"to"`
	From     uint32 `json:"from"`
	ID       uint32 `json:"id"`
	HopLimit uint8  `json:"hop_limit"`
	HopStart uint8  `json:"hop_start"`
	WantAck  bool   `json:"want_ack"`
	ViaMQTT  bool   `json:"via_mqtt"`
	Channel  uint8  `json:"channel_hash"`
	NextHop  uint8  `json:"next_hop"`
	Relay    uint8  `json:"relay_node"`
}

// ParseHeader reads the first 16 bytes of a packet.
func ParseHeader(b []byte) (Header, error) {
	if len(b) < 16 {
		return Header{}, errors.New("meshtastic: packet shorter than its header")
	}
	f := b[12]
	return Header{To: binary.LittleEndian.Uint32(b[0:]), From: binary.LittleEndian.Uint32(b[4:]), ID: binary.LittleEndian.Uint32(b[8:]),
		HopLimit: f & 7, WantAck: f&8 != 0, ViaMQTT: f&16 != 0, HopStart: f >> 5, Channel: b[13], NextHop: b[14], Relay: b[15]}, nil
}

// NodeID formats a node number the way Meshtastic shows it.
func NodeID(n uint32) string { return fmt.Sprintf("!%08x", n) }

// Crypt applies Meshtastic's AES-CTR (it is its own inverse). The counter
// block is the packet id (64-bit LE), the sender (32-bit LE), then zeros.
func Crypt(key []byte, from, id uint32, data []byte) ([]byte, error) {
	if len(key) == 0 {
		return append([]byte(nil), data...), nil
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, 16)
	binary.LittleEndian.PutUint64(iv[0:], uint64(id))
	binary.LittleEndian.PutUint32(iv[8:], from)
	out := make([]byte, len(data))
	cipher.NewCTR(blk, iv).XORKeyStream(out, data)
	return out, nil
}

// ---------------------------------------------------------------- protobuf

type field struct {
	num  int
	wire int
	v    uint64 // varint / fixed
	b    []byte // length-delimited
}

func readFields(b []byte) ([]field, error) {
	var out []field
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return out, errors.New("protobuf: bad tag")
		}
		b = b[n:]
		f := field{num: int(tag >> 3), wire: int(tag & 7)}
		switch f.wire {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return out, errors.New("protobuf: bad varint")
			}
			f.v, b = v, b[n:]
		case 1:
			if len(b) < 8 {
				return out, errors.New("protobuf: short fixed64")
			}
			f.v, b = binary.LittleEndian.Uint64(b), b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				return out, errors.New("protobuf: bad length")
			}
			f.b, b = b[n:n+int(l)], b[n+int(l):]
		case 5:
			if len(b) < 4 {
				return out, errors.New("protobuf: short fixed32")
			}
			f.v, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		default:
			return out, fmt.Errorf("protobuf: wire type %d", f.wire)
		}
		out = append(out, f)
	}
	return out, nil
}

func f32(v uint64) float64 { return math.Round(float64(math.Float32frombits(uint32(v)))*100) / 100 }

// Port numbers (portnums.proto).
var portNames = map[uint64]string{1: "text", 2: "remote_hardware", 3: "position", 4: "nodeinfo", 5: "routing", 6: "admin",
	7: "text_compressed", 8: "waypoint", 9: "audio", 10: "detection_sensor", 32: "reply", 33: "ip_tunnel", 34: "paxcounter",
	64: "serial", 65: "store_forward", 66: "range_test", 67: "telemetry", 68: "zps", 69: "simulator", 70: "traceroute",
	71: "neighborinfo", 72: "atak_plugin", 73: "map_report", 74: "power_stress", 256: "private", 257: "atak_forwarder"}

// Hardware models (a selection; the rest show as their number).
var hwNames = map[uint64]string{0: "UNSET", 1: "TLORA_V2", 2: "TLORA_V1", 3: "TLORA_V2_1_1P6", 4: "TBEAM", 5: "HELTEC_V2_0",
	6: "TBEAM_V0P7", 7: "T_ECHO", 8: "TLORA_V1_1P3", 9: "RAK4631", 10: "HELTEC_V2_1", 11: "HELTEC_V1", 12: "LILYGO_TBEAM_S3_CORE",
	13: "RAK11200", 14: "NANO_G1", 15: "TLORA_V2_1_1P8", 16: "TLORA_T3_S3", 17: "NANO_G1_EXPLORER", 18: "NANO_G2_ULTRA",
	25: "STATION_G1", 26: "RAK11310", 29: "CANARYONE", 31: "STATION_G2", 39: "DIY_V1", 43: "HELTEC_V3", 44: "HELTEC_WSL_V3",
	47: "RPI_PICO", 48: "HELTEC_WIRELESS_TRACKER", 49: "HELTEC_WIRELESS_PAPER", 50: "T_DECK", 51: "T_WATCH_S3", 52: "PICOMPUTER_S3",
	53: "HELTEC_HT62", 58: "HELTEC_CAPSULE_SENSOR_V3", 59: "HELTEC_VISION_MASTER_T190", 64: "TRACKER_T1000_E", 65: "RAK3172",
	66: "WIO_E5", 69: "SEEED_XIAO_S3", 71: "HELTEC_MESH_NODE_T114", 255: "PRIVATE_HW"}

// Decoded is a packet's payload, as far as we can read it.
type Decoded struct {
	Port      string         `json:"port"`
	PortNum   uint64         `json:"portnum"`
	Text      string         `json:"text,omitempty"`
	Position  *Position      `json:"position,omitempty"`
	User      *User          `json:"user,omitempty"`
	Telemetry map[string]any `json:"telemetry,omitempty"`
	Raw       int            `json:"payload_len"`
	ReplyID   uint32         `json:"reply_id,omitempty"`
	WantResp  bool           `json:"want_response,omitempty"`
}

// Position is a node's reported position.
type Position struct {
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	AltM    int32   `json:"alt_m,omitempty"`
	Time    uint32  `json:"time,omitempty"`
	Sats    uint64  `json:"sats,omitempty"`
	SpeedMS uint64  `json:"ground_speed,omitempty"`
}

// User is a node's identity (nodeinfo).
type User struct {
	ID        string `json:"id"`
	LongName  string `json:"long_name"`
	ShortName string `json:"short_name"`
	HW        string `json:"hw_model,omitempty"`
	Licensed  bool   `json:"is_licensed,omitempty"`
	Role      uint64 `json:"role,omitempty"`
}

// DecodeData reads a decrypted Data message.
func DecodeData(b []byte) (*Decoded, error) {
	fs, err := readFields(b)
	if err != nil {
		return nil, err
	}
	d := &Decoded{}
	var payload []byte
	seenPort := false
	for _, f := range fs {
		switch f.num {
		case 1:
			d.PortNum, seenPort = f.v, true
		case 2:
			payload = f.b
		case 3:
			d.WantResp = f.v != 0
		case 7:
			d.ReplyID = uint32(f.v)
		}
	}
	if !seenPort {
		return nil, errors.New("not a Data message (wrong key?)")
	}
	d.Raw = len(payload)
	d.Port = portNames[d.PortNum]
	if d.Port == "" {
		d.Port = fmt.Sprintf("port%d", d.PortNum)
	}
	switch d.PortNum {
	case 1:
		d.Text = string(payload)
	case 3:
		d.Position = decodePosition(payload)
	case 4:
		d.User = decodeUser(payload)
	case 67:
		d.Telemetry = decodeTelemetry(payload)
	}
	return d, nil
}

func decodePosition(b []byte) *Position {
	fs, err := readFields(b)
	if err != nil {
		return nil
	}
	p := &Position{}
	for _, f := range fs {
		switch f.num {
		case 1:
			p.Lat = float64(int32(uint32(f.v))) / 1e7
		case 2:
			p.Lon = float64(int32(uint32(f.v))) / 1e7
		case 3:
			p.AltM = int32(f.v)
		case 4:
			p.Time = uint32(f.v)
		case 19:
			p.Sats = f.v
		case 15:
			p.SpeedMS = f.v
		}
	}
	if p.Lat == 0 && p.Lon == 0 {
		return nil
	}
	return p
}

func decodeUser(b []byte) *User {
	fs, err := readFields(b)
	if err != nil {
		return nil
	}
	u := &User{}
	for _, f := range fs {
		switch f.num {
		case 1:
			u.ID = string(f.b)
		case 2:
			u.LongName = string(f.b)
		case 3:
			u.ShortName = string(f.b)
		case 5:
			u.HW = hwNames[f.v]
			if u.HW == "" {
				u.HW = fmt.Sprintf("hw%d", f.v)
			}
		case 6:
			u.Licensed = f.v != 0
		case 7:
			u.Role = f.v
		}
	}
	return u
}

func decodeTelemetry(b []byte) map[string]any {
	fs, err := readFields(b)
	if err != nil {
		return nil
	}
	out := map[string]any{}
	for _, f := range fs {
		switch f.num {
		case 1:
			out["time"] = f.v
		case 2: // device metrics
			sub, _ := readFields(f.b)
			for _, s := range sub {
				switch s.num {
				case 1:
					out["battery_pct"] = s.v
				case 2:
					out["voltage"] = f32(s.v)
				case 3:
					out["channel_util_pct"] = f32(s.v)
				case 4:
					out["air_util_tx_pct"] = f32(s.v)
				case 5:
					out["uptime_s"] = s.v
				}
			}
		case 3: // environment metrics
			sub, _ := readFields(f.b)
			for _, s := range sub {
				switch s.num {
				case 1:
					out["temperature_c"] = f32(s.v)
				case 2:
					out["humidity_pct"] = f32(s.v)
				case 3:
					out["pressure_hpa"] = f32(s.v)
				case 4:
					out["gas_resistance"] = f32(s.v)
				}
			}
		}
	}
	return out
}

// Packet is everything we learn from one received packet.
type Packet struct {
	Header
	FromID    string   `json:"from_id"`
	ToID      string   `json:"to_id"`
	Broadcast bool     `json:"broadcast"`
	Hops      int      `json:"hops_away"`
	ChanName  string   `json:"channel,omitempty"`
	Encrypted bool     `json:"encrypted"` // payload could not be read (unknown key)
	Data      *Decoded `json:"data,omitempty"`
}

// Decode reads a raw packet, trying every channel whose hash matches.
func Decode(raw []byte, chans []Channel) (Packet, error) {
	h, err := ParseHeader(raw)
	if err != nil {
		return Packet{}, err
	}
	p := Packet{Header: h, FromID: NodeID(h.From), ToID: NodeID(h.To), Broadcast: h.To == 0xffffffff, Encrypted: true}
	if h.HopStart >= h.HopLimit {
		p.Hops = int(h.HopStart - h.HopLimit)
	}
	body := raw[16:]
	for _, c := range chans {
		if c.Hash() != h.Channel {
			continue
		}
		plain, err := Crypt(c.Key, h.From, h.ID, body)
		if err != nil {
			continue
		}
		if d, err := DecodeData(plain); err == nil {
			p.ChanName, p.Encrypted, p.Data = c.Name, false, d
			return p, nil
		}
	}
	return p, nil
}
