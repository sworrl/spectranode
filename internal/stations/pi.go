package stations

import (
	"fmt"
	"strconv"
	"strings"
)

// RDS programme identification (PI) codes for US stations, by the call
// sign rule of NRSC-4-B (2011) Annex D, section D.7 ("call letter
// conversion"). The decoding side follows redsea's getCallsignFromPI
// (github.com/windytan/redsea, src/tables.cc), which implements the same
// annex; the 3-letter table below is copied from it.
//
//	0x1000-0x54A7  K + three letters: 4096  + 676*c1 + 26*c2 + c3 (A=0 .. Z=25)
//	0x54A8-0x994F  W + three letters: 21672 + 676*c1 + 26*c2 + c3
//	0x9950-0x9EFF  the 3-letter calls (KYW, WHO, ...), one fixed code each
//	0xAxxx         a 4-letter code that had a zero nibble (see below)
//	0xB/0xD/0xE    nationally linked networks (0xB001 NPR-1, CBC, ...)
//
// RDS reserves a zero in some nibble positions, so a computed code with
// zeros is sent rearranged behind an A:
//
//	P1 0  P3 P4  ->  A  P1 P3 P4
//	P1 P2 0  0   ->  A  F  P1 P2
//	P1 0  0  0   ->  A  F  A  P1
//
// The rule describes what a station is supposed to send. Many keep the
// code of an old call sign, or a network's code, so a PI only nominates
// candidates; ByPI returns them nearest first and the scanner should
// still treat a match as a strong hint, not proof.

// threeLetter is NRSC-4-B Table D.7 as redsea carries it.
var threeLetter = map[uint16]string{
	0x99A5: "KBW", 0x9992: "KOY", 0x9978: "WHO", 0x99A6: "KCY",
	0x9993: "KPQ", 0x999C: "WHP", 0x9990: "KDB", 0x9964: "KQV",
	0x999D: "WIL", 0x99A7: "KDF", 0x9994: "KSD", 0x997A: "WIP",
	0x9950: "KEX", 0x9965: "KSL", 0x99B3: "WIS", 0x9951: "KFH",
	0x9966: "KUJ", 0x997B: "WJR", 0x9952: "KFI", 0x9995: "KUT",
	0x99B4: "WJW", 0x9953: "KGA", 0x9967: "KVI", 0x99B5: "WJZ",
	0x9991: "KGB", 0x9968: "KWG", 0x997C: "WKY", 0x9954: "KGO",
	0x9996: "KXL", 0x997D: "WLS", 0x9955: "KGU", 0x9997: "KXO",
	0x997E: "WLW", 0x9956: "KGW", 0x996B: "KYW", 0x999E: "WMC",
	0x9957: "KGY", 0x9999: "WBT", 0x999F: "WMT", 0x99AA: "KHQ",
	0x996D: "WBZ", 0x9981: "WOC", 0x9958: "KID", 0x996E: "WDZ",
	0x99A0: "WOI", 0x9959: "KIT", 0x996F: "WEW", 0x9983: "WOL",
	0x995A: "KJR", 0x999A: "WGH", 0x9984: "WOR", 0x995B: "KLO",
	0x9971: "WGL", 0x99A1: "WOW", 0x995C: "KLZ", 0x9972: "WGN",
	0x99B9: "WRC", 0x995D: "KMA", 0x9973: "WGR", 0x99A2: "WRR",
	0x995E: "KMJ", 0x999B: "WGY", 0x99A3: "WSB", 0x995F: "KNX",
	0x9975: "WHA", 0x99A4: "WSM", 0x9960: "KOA", 0x9976: "WHB",
	0x9988: "WWJ", 0x99AB: "KOB", 0x9977: "WHK", 0x9989: "WWL",
}

var threeLetterCode = func() map[string]uint16 {
	m := make(map[string]uint16, len(threeLetter))
	for k, v := range threeLetter {
		m[v] = k
	}
	return m
}()

// linked are the nationally linked network codes (after masking the
// second nibble), as redsea lists them.
var linked = map[uint16]string{
	0xB001: "NPR-1", 0xB002: "CBC English - Radio One", 0xB003: "CBC English - Radio Two",
	0xB004: "CBC French - Premiere Chaine", 0xB005: "CBC French - Espace Musique",
	0xB006: "CBC", 0xB007: "CBC", 0xB008: "CBC", 0xB009: "CBC",
	0xB00A: "NPR-2", 0xB00B: "NPR-3", 0xB00C: "NPR-4", 0xB00D: "NPR-5", 0xB00E: "NPR-6",
}

// BaseCall drops the -FM, -LP, -AM, -TV style suffix: the PI rule and
// Wikipedia both work on the bare letters.
func BaseCall(call string) string {
	call = strings.ToUpper(strings.TrimSpace(call))
	if i := strings.IndexByte(call, '-'); i > 0 {
		return call[:i]
	}
	return call
}

// PIFromCall is the code a US station with this call sign should send.
// False for anything the rule does not cover: translators (K201AB carry
// their parent's code), Canadian and Mexican calls, malformed input.
func PIFromCall(call string) (uint16, bool) {
	b := BaseCall(call)
	if c, ok := threeLetterCode[b]; ok {
		return c, true
	}
	if len(b) != 4 || (b[0] != 'K' && b[0] != 'W') {
		return 0, false
	}
	v := 0
	for i := 1; i < 4; i++ {
		if b[i] < 'A' || b[i] > 'Z' {
			return 0, false
		}
		v = v*26 + int(b[i]-'A')
	}
	if b[0] == 'K' {
		v += 0x1000
	} else {
		v += 0x54A8
	}
	return encodeZeros(uint16(v)), true
}

// encodeZeros applies the zero-nibble rearrangement (D.7, above).
func encodeZeros(pi uint16) uint16 {
	p1, p2, p3, p4 := pi>>12, (pi>>8)&0xF, (pi>>4)&0xF, pi&0xF
	switch {
	case p2 == 0 && p3 == 0 && p4 == 0:
		return 0xAFA0 | p1
	case p3 == 0 && p4 == 0:
		return 0xAF00 | p1<<4 | p2
	case p2 == 0:
		return 0xA000 | p1<<8 | p3<<4 | p4
	}
	return pi
}

// decodeZeros undoes encodeZeros.
func decodeZeros(pi uint16) uint16 {
	switch {
	case pi&0xFFF0 == 0xAFA0 && pi&0xF < 0xA:
		return pi << 12
	case pi&0xFF00 == 0xAF00:
		return pi << 8
	case pi&0xF000 == 0xA000:
		return (pi&0x0F00)<<4 | pi&0x00FF
	}
	return pi
}

// CallFromPI is the call sign (or linked network name) a US/Canadian RBDS
// code stands for under the rule. False for codes outside it.
func CallFromPI(pi uint16) (string, bool) {
	p := decodeZeros(pi)
	switch {
	case p >= 0x9950 && p <= 0x9EFF:
		c, ok := threeLetter[p]
		return c, ok
	case p>>12 == 0xB || p>>12 == 0xD || p>>12 == 0xE:
		c, ok := linked[p&0xF0FF]
		return c, ok
	case p >= 0x1000 && p <= 0x994F:
		first := byte('K')
		v := int(p) - 0x1000
		if p > 0x54A7 {
			first, v = 'W', int(p)-0x54A8
		}
		return string([]byte{first, byte('A' + v/676), byte('A' + (v/26)%26), byte('A' + v%26)}), true
	}
	return "", false
}

// FormatPI is the four-digit upper-case hex form ("8C2C") used in JSON.
func FormatPI(pi uint16) string { return fmt.Sprintf("%04X", pi) }

// ParsePI reads "8C2C", "0x8c2c" or "8c2c".
func ParsePI(s string) (uint16, bool) {
	s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "0x"), "0X")
	if len(s) == 0 || len(s) > 4 {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 16)
	return uint16(v), err == nil
}
