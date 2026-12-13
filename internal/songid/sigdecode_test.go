package songid

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
)

// decodeSignature parses a binary signature back into its peaks per band,
// checking the header the way SongRec's decoder does.
func decodeSignature(b []byte) ([4][]shzPeak, error) {
	var bands [4][]shzPeak
	le := binary.LittleEndian
	if len(b) < 56 {
		return bands, errors.New("short")
	}
	if le.Uint32(b) != 0xcafe2580 || le.Uint32(b[12:]) != 0x94119c00 {
		return bands, errors.New("bad magic")
	}
	if int(le.Uint32(b[8:])) != len(b)-48 || int(le.Uint32(b[52:])) != len(b)-48 {
		return bands, errors.New("bad size")
	}
	if le.Uint32(b[4:]) != crc32.ChecksumIEEE(b[8:]) {
		return bands, errors.New("bad crc")
	}
	if le.Uint32(b[48:]) != 0x40000000 {
		return bands, errors.New("bad tag")
	}
	for off := 56; off+8 <= len(b); {
		band := int(le.Uint32(b[off:]) - 0x60030040)
		n := int(le.Uint32(b[off+4:]))
		if band < 0 || band > 3 || off+8+n > len(b) {
			return bands, errors.New("bad band")
		}
		p := b[off+8 : off+8+n]
		var pass uint32
		for i := 0; i < len(p); {
			if p[i] == 0xff {
				pass = le.Uint32(p[i+1:])
				i += 5
				continue
			}
			pass += uint32(p[i])
			bands[band] = append(bands[band], shzPeak{pass: pass, magnitude: le.Uint16(p[i+1:]), bin: le.Uint16(p[i+3:])})
			i += 5
		}
		off += 8 + n + (4-n%4)%4
	}
	return bands, nil
}

func countPeaks(b [4][]shzPeak) int {
	return len(b[0]) + len(b[1]) + len(b[2]) + len(b[3])
}

// peakDiff counts peaks present in one signature and not the other.
func peakDiff(a, b [4][]shzPeak) int {
	d := 0
	for band := range a {
		seen := map[shzPeak]int{}
		for _, p := range a[band] {
			seen[p]++
		}
		for _, p := range b[band] {
			if seen[p] > 0 {
				seen[p]--
			} else {
				d++
			}
		}
		for _, v := range seen {
			d += v
		}
	}
	return d
}
