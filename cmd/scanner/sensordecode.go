package main

// Human-readable decodes of what rtl_433 and rtlamr report. Nothing here is
// stored: Decoded and Summary are rebuilt from Readings, Info, Series and the
// history on every read, so a fixed rule applies to devices heard long ago.
//
// Field meanings come from published docs and decoder comments (facts only,
// no code copied):
//   - rtlamr wiki, Protocol: https://github.com/bemasher/rtlamr/wiki/Protocol
//     (SCM, SCM+, IDM, NetIDM, R900 field layouts; IDM Transmit Time Offset is
//     "1/16ths of a second since the first transmission for this interval";
//     47 differential intervals of 9 bits; Consumption Interval Count marks a
//     new interval)
//   - rtlamr meters.md / meters.csv: https://github.com/bemasher/rtlamr/blob/master/meters.md
//     (ERT type to commodity)
//   - rtlamr issue 29: https://github.com/bemasher/rtlamr/issues/29 (R900
//     NoUse / BackFlow / Leak / LeakNow values)
//   - rtlamr-collect README and main.go comments: https://github.com/mdonoughe/rtlamr-collect
//     (IDM intervals are 5 minutes, counted back from the interval
//     boundary; power outage bit 46-i flags interval i; ERT type 7 is plain
//     IDM and type 8 is NetIDM, both decoders fire on either). Checked on
//     the station: a meter at interval 206 reading 4,217,321 read 4,217,490
//     at interval 212, and its six newest intervals summed to the same 169.
//   - rtl_433 src/devices: https://github.com/merbanan/rtl_433/tree/master/src/devices
//     ert_scm.c, scmplus.c (consumption is "1 kWh units" on some meters and
//     "10 Wh units" on others, quoting gridinsight), ert_idm.c (IDM and NetIDM
//     share a packet and can't be told apart), neptune_r900.c ("might be 1/10
//     gallon units"), tpms_ford.c (moving / at rest / learn modes),
//     schraeder.c (SMD3MA4 flag values), honeywell.c, interlogix.c, dsc.c
//   - Itron TDC-0605-002 "Tampers and Water ERT Endpoints":
//     https://na.itron.com/o/commerce-media/accounts/-1/attachments/3815513
//     (the SCM tamper indicator is a counter; in wake-up mode an event bumps
//     it once and latches until the next read, in bubble-up every event
//     counts; any change from the last reading means a tamper, or on encoder
//     ERTs possibly a register communication error)
//   - rtl_433 docs/DATA_FORMAT.md: https://github.com/merbanan/rtl_433/blob/master/docs/DATA_FORMAT.md
//     (battery_ok is 0..1, rain is "since last reset", <type>_<unit> names)

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// DecodedField is one reading in words. Value and Unit are for display,
// Alt is the same value in the other unit system, Raw is what the decoder
// sent.
type DecodedField struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
	Unit  string `json:"unit,omitempty"`
	Alt   string `json:"alt,omitempty"`
	Note  string `json:"note,omitempty"`
	Group string `json:"group"`         // reading status device protocol
	Top   bool   `json:"top,omitempty"` // goes on the card
	Raw   any    `json:"raw,omitempty"`
}

// fieldSpec turns one rtl_433 field into display units (US first).
type fieldSpec struct {
	label, unit string
	conv        func(float64) float64 // raw to unit; nil = as is
	digits      int
	alt         func(float64) string // raw to the other unit system
	words       func(float64) string // for flags and states instead of a number
	group, note string
	top         bool
}

func cToF(c float64) float64 { return c*9/5 + 32 }
func fToC(f float64) float64 { return (f - 32) * 5 / 9 }
func altf(f string, conv func(float64) float64) func(float64) string {
	return func(v float64) string { return fmt.Sprintf(f, conv(v)) }
}
func ident(v float64) float64 { return v }
func yesNo(v float64) string {
	if v != 0 {
		return "yes"
	}
	return "no"
}
func battery(v float64) string {
	// DATA_FORMAT.md: 0 (empty) to 1 (full); binary sensors send 1 OK, 0 LOW
	switch {
	case v >= 1:
		return "good"
	case v <= 0:
		return "LOW"
	}
	return fmt.Sprintf("%.0f %%", v*100)
}

var (
	tempSpec = func(l string, isF bool) fieldSpec {
		if isF {
			return fieldSpec{label: l, unit: "°F", conv: ident, digits: 1, alt: altf("%.1f °C", fToC), top: true}
		}
		return fieldSpec{label: l, unit: "°F", conv: cToF, digits: 1, alt: altf("%.1f °C", ident), top: true}
	}
	psiSpec = func(toPSI float64) fieldSpec {
		return fieldSpec{label: "Tire pressure", unit: "psi", conv: func(v float64) float64 { return v * toPSI }, digits: 1,
			alt: func(v float64) string { return fmt.Sprintf("%.0f kPa", v*toPSI*6.894757) }, top: true}
	}
	windSpec = func(l string, toMPH float64) fieldSpec {
		return fieldSpec{label: l, unit: "mph", conv: func(v float64) float64 { return v * toMPH }, digits: 1,
			alt: func(v float64) string { return fmt.Sprintf("%.1f km/h", v*toMPH*1.609344) }, top: l == "Wind"}
	}
	inSpec = func(l, unit string, toIn float64, note string, top bool) fieldSpec {
		return fieldSpec{label: l, unit: unit, conv: func(v float64) float64 { return v * toIn }, digits: 2,
			alt: func(v float64) string {
				return fmt.Sprintf("%.1f %s", v*toIn*25.4, strings.Replace(unit, "in", "mm", 1))
			}, note: note, top: top}
	}
)

// rtlFields: rtl_433's common field names (DATA_FORMAT.md plus the names
// the security and TPMS decoders use).
var rtlFields = map[string]fieldSpec{
	"temperature_C": tempSpec("Temperature", false), "temperature_F": tempSpec("Temperature", true),
	"temperature_1_C": tempSpec("Temperature 1", false), "temperature_2_C": tempSpec("Temperature 2", false),
	"dew_point_C": {label: "Dew point", unit: "°F", conv: cToF, digits: 1, alt: altf("%.1f °C", ident)},
	"setpoint_C":  {label: "Set point", unit: "°F", conv: cToF, digits: 1, alt: altf("%.1f °C", ident)},
	"setpoint_F":  {label: "Set point", unit: "°F", conv: ident, digits: 1, alt: altf("%.1f °C", fToC)},
	"humidity":    {label: "Humidity", unit: "%", digits: 0, top: true}, "humidity_1": {label: "Humidity 1", unit: "%", digits: 0},
	"moisture":     {label: "Soil moisture", unit: "%", digits: 0, top: true},
	"pressure_hPa": {label: "Barometer", unit: "inHg", conv: func(v float64) float64 { return v * 0.02953 }, digits: 2, alt: altf("%.1f hPa", ident)},
	"pressure_kPa": psiSpec(0.1450377), "pressure_PSI": psiSpec(1), "pressure_psi": psiSpec(1), "pressure_bar": psiSpec(14.50377),
	"wind_avg_km_h": windSpec("Wind", 0.621371), "wind_avg_m_s": windSpec("Wind", 2.236936), "wind_avg_mi_h": windSpec("Wind", 1),
	"wind_speed_km_h": windSpec("Wind", 0.621371), "wind_speed_m_s": windSpec("Wind", 2.236936),
	"wind_max_km_h": windSpec("Gust", 0.621371), "wind_max_m_s": windSpec("Gust", 2.236936), "wind_max_mi_h": windSpec("Gust", 1),
	"wind_dir_deg":   {label: "Wind from", words: func(v float64) string { return fmt.Sprintf("%.0f° %s", v, compass16(v)) }, top: true},
	"rain_mm":        inSpec("Rain total", "in", 1/25.4, "Since the sensor was last reset, not today's rain.", false),
	"rain_in":        inSpec("Rain total", "in", 1, "Since the sensor was last reset, not today's rain.", false),
	"rain_rate_mm_h": inSpec("Rain rate", "in/h", 1/25.4, "", true), "rain_rate_in_h": inSpec("Rain rate", "in/h", 1, "", true),
	"uv": {label: "UV index", digits: 1}, "uvi": {label: "UV index", digits: 1},
	"light_lux": {label: "Light", unit: "lux", digits: 0}, "lux": {label: "Light", unit: "lux", digits: 0},
	"strike_count":  {label: "Lightning strikes", digits: 0, note: "Running count since the sensor was reset."},
	"storm_dist":    {label: "Storm distance", unit: "mi", conv: func(v float64) float64 { return v * 0.621371 }, digits: 0, alt: altf("%.0f km", ident)},
	"storm_dist_km": {label: "Storm distance", unit: "mi", conv: func(v float64) float64 { return v * 0.621371 }, digits: 0, alt: altf("%.0f km", ident)},
	"battery_ok":    {label: "Battery", words: battery, group: "status"},
	"battery_V":     {label: "Battery", unit: "V", digits: 2, group: "status"},
	"battery_mV":    {label: "Battery", unit: "V", conv: func(v float64) float64 { return v / 1000 }, digits: 2, group: "status"},
	"power_W":       {label: "Power", unit: "W", digits: 0, top: true}, "energy_kWh": {label: "Energy", unit: "kWh", digits: 2},
	"current_A": {label: "Current", unit: "A", digits: 2, top: true}, "voltage_V": {label: "Voltage", unit: "V", digits: 1},
	// alarm sensors (honeywell.c, dsc.c)
	"contact_open": {label: "Contact", words: func(v float64) string { return map[bool]string{true: "open", false: "closed"}[v != 0] }, top: true},
	"reed_open":    {label: "Reed switch", words: func(v float64) string { return map[bool]string{true: "open", false: "closed"}[v != 0] }, group: "status"},
	"closed":       {label: "Contact", words: func(v float64) string { return map[bool]string{true: "closed", false: "open"}[v != 0] }, top: true},
	"alarm":        {label: "Alarm", words: func(v float64) string { return map[bool]string{true: "ALARM", false: "quiet"}[v != 0] }, group: "status", top: true},
	"tamper":       {label: "Tamper", words: func(v float64) string { return map[bool]string{true: "TAMPERED", false: "no"}[v != 0] }, group: "status"},
	"heartbeat":    {label: "Check-in", words: yesNo, group: "status", note: "Set on the routine supervision message, not an event."},
	"xactivity":    {label: "Activity", words: yesNo, group: "status"}, "xtamper1": {label: "Tamper 1", words: yesNo, group: "status"},
	"xtamper2": {label: "Tamper 2", words: yesNo, group: "status"}, "exception": {label: "Exception", words: yesNo, group: "status"},
	"event": {label: "Event bits", words: func(v float64) string { return fmt.Sprintf("0x%02X", int(v)) }, group: "protocol"},
}

// ---------- meters ----------

// ertCommodity: the ERT type (low nibble of the endpoint type byte) to the
// commodity. rtlamr meters.md: electric 4,5,7,8,12; gas 0,1,2,9,12; water
// 3,11,13. rtl_433 ert_idm.c / scmplus.c: the same, except 12 is gas only.
// They only disagree on 12; rtlamr's meters.csv lists four gas meters and
// one electric with type 12, so 12 reads as gas here, with a note.
func ertCommodity(t int) string {
	switch t & 0x0f {
	case 4, 5, 7, 8:
		return "electric"
	case 0, 1, 2, 9, 12:
		return "gas"
	case 3, 11, 13:
		return "water"
	}
	return ""
}

// meterProto names the message type from the model (rtlamr's ERT-<Type> or
// rtl_433's own model names).
func meterProto(model string) string {
	m := strings.ToUpper(strings.TrimPrefix(model, "ERT-"))
	switch {
	case m == "SCM+" || m == "SCMPLUS":
		return "SCM+"
	case m == "SCM":
		return "SCM"
	case m == "NETIDM":
		return "NetIDM"
	case m == "IDM":
		return "IDM"
	case strings.Contains(m, "R900BCD"):
		return "R900BCD"
	case strings.Contains(m, "R900"):
		return "R900"
	}
	return ""
}

// counterMod: where the consumption counter wraps. SCM and R900 carry 24
// bits, SCM+ and IDM 32 (rtlamr wiki, Protocol).
func counterMod(proto string) float64 {
	if proto == "SCM" || proto == "R900" || proto == "R900BCD" {
		return 1 << 24
	}
	return 1 << 32
}

// unitNote: the radio never says what one count is.
func unitNote(commodity string) string {
	switch commodity {
	case "electric":
		return "Units as the meter counts them. Some electric ERTs count kWh and others 10 Wh steps (rtl_433 scmplus.c); the radio doesn't say which."
	case "gas":
		return "Units as the meter counts them, most likely cubic feet (some utilities read it as CCF, 100 ft³). The radio doesn't say which."
	case "water":
		return "Units as the meter counts them, most likely gallons (some Neptune meters count 1/10 gallon or cubic feet). The radio doesn't say which."
	}
	return "Units as the meter counts them; the radio doesn't say what one count is."
}

func unitGuess(commodity string) string {
	return map[string]string{"electric": "kWh or 10 Wh", "gas": "ft³", "water": "gal"}[commodity]
}

var meterKind = map[string]string{"electric": "Electric meter", "gas": "Gas meter", "water": "Water meter"}

// wrapDelta is the counter change from a to b, across a wrap if it looks
// like one; ok is false for a reset or a bad read.
func wrapDelta(a, b, mod float64) (float64, bool) {
	d := b - a
	if d >= 0 {
		return d, true
	}
	if a > mod*0.9 && b < mod*0.1 {
		return d + mod, true
	}
	return 0, false
}

// consumptionKey is the running total's field name for each decoder.
func consumptionKey(r map[string]float64) string {
	for _, k := range []string{"Consumption", "consumption_data", "LastConsumptionCount", "LastConsumption", "consumption"} {
		if _, ok := r[k]; ok {
			return k
		}
	}
	return ""
}

// unsigned32 undoes rtl_433 printing a uint32 counter as a signed int.
func unsigned32(v float64) float64 {
	if v < 0 && v >= -(1<<31) {
		return v + (1 << 32)
	}
	return v
}

// bytesOf reads a byte field either way it arrives: rtl_433 prints
// "0x0003..." hex, rtlamr prints Go []byte as base64.
func bytesOf(s string) ([]byte, bool) {
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		b, err := hex.DecodeString(s[2:])
		return b, err == nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	return b, err == nil
}

func hexBytes(b []byte) string {
	p := make([]string, len(b))
	for i, x := range b {
		p[i] = fmt.Sprintf("%02X", x)
	}
	return strings.Join(p, " ")
}

const idmInterval = 5 * time.Minute

// idmBoundary: when the current interval began, TransmitTimeOffset/16 s
// before the message (rtlamr wiki). LastConsumptionCount is latched there:
// live meters repeat the same count for a whole interval. So differential
// interval 0 is the one that ended at the boundary and interval i covers
// [boundary-(i+1)*5 min, boundary-i*5 min). rtlamr-collect stamps interval
// i at boundary-i*5 min, the same intervals labeled by their end.
func idmBoundary(t time.Time, offset float64) time.Time {
	return t.Add(-time.Duration(offset * float64(time.Second) / 16))
}

// readingTime: when a reading was taken. IDM counts are latched at the
// interval boundary; SCM and SCM+ are live.
func readingTime(p SensorPoint) time.Time {
	if off, ok := p.V["TransmitTimeOffset"]; ok {
		return idmBoundary(p.T, off)
	}
	return p.T
}

// outageBits reads PowerOutageFlags: 48 bits, bit 46-i set when the power
// was out during interval i (rtlamr-collect).
func outageBits(b []byte, n int) []bool {
	if len(b) != 6 {
		return nil
	}
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	out := make([]bool, n)
	for i := 0; i < n && i <= 46; i++ {
		out[i] = v>>(46-i)&1 == 1
	}
	return out
}

// ---------- decoder ----------

type dec struct {
	s     *Sensor
	hist  []SensorPoint
	out   []DecodedField
	used  map[string]bool
	kind  string // card title: "Electric meter", "Tire sensor"
	meter bool
	tags  []string // summary status words
}

func (d *dec) add(f DecodedField) {
	if f.Group == "" {
		f.Group = "reading"
	}
	d.used[f.Key] = true
	d.out = append(d.out, f)
}

// num finds a number in Readings, or a decimal / 0x hex string in Info.
func (d *dec) num(k string) (float64, bool) {
	if v, ok := d.s.Readings[k]; ok {
		return v, true
	}
	if s, ok := d.s.Info[k]; ok {
		if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
			if u, err := strconv.ParseUint(s[2:], 16, 64); err == nil {
				return float64(u), true
			}
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

func (d *dec) has(k string) bool {
	_, a := d.s.Readings[k]
	_, b := d.s.Info[k]
	return a || b
}

func (d *dec) raw(k string) any {
	if v, ok := d.s.Readings[k]; ok {
		return v
	}
	if v, ok := d.s.Info[k]; ok {
		return v
	}
	return nil
}

// histChange describes how a numeric field moved across the history.
func (d *dec) histChange(k string) string {
	var first, last *SensorPoint
	n := 0
	var changedAt time.Time
	var prev float64
	for i := range d.hist {
		v, ok := d.hist[i].V[k]
		if !ok {
			continue
		}
		if first == nil {
			first = &d.hist[i]
		} else if v != prev {
			changedAt = d.hist[i].T
		}
		prev, last = v, &d.hist[i]
		n++
	}
	if n < 2 {
		return ""
	}
	if changedAt.IsZero() {
		return fmt.Sprintf("Steady across %d readings since %s.", n, first.T.Local().Format("Jan 2 15:04"))
	}
	return fmt.Sprintf("Changed from %s to %s, last at %s.", fnum(first.V[k], 0), fnum(last.V[k], 0), changedAt.Local().Format("Jan 2 15:04"))
}

func (d *dec) protocol(k, label, note string, hexDigits int) {
	if !d.has(k) {
		return
	}
	val := fmt.Sprint(d.raw(k))
	if v, ok := d.s.Readings[k]; ok {
		val = fnum(v, 0)
		if hexDigits < 0 { // ids: no separators
			val = strconv.FormatFloat(v, 'f', 0, 64)
		}
		if hexDigits > 0 {
			val = fmt.Sprintf("0x%0*X", hexDigits, uint64(v))
		}
	}
	d.add(DecodedField{Key: k, Label: label, Value: val, Note: note, Group: "protocol", Raw: d.raw(k)})
}

// meterType finds the ERT type field and the commodity it means.
func (d *dec) meterType() (typ float64, typKey, commodity string) {
	for _, k := range []string{"Type", "ERTType", "EndpointType", "ert_type"} {
		if v, ok := d.num(k); ok {
			typ, typKey = v, k
			break
		}
	}
	if p := meterProto(d.s.Model); p == "R900" || p == "R900BCD" {
		commodity = "water" // Neptune R900 is a water meter radio (rtl_433 neptune_r900.c "flow meter")
	} else if typKey != "" {
		commodity = ertCommodity(int(typ))
	}
	if mt := d.s.Info["MeterType"]; commodity == "" && mt != "" && mt != "unknown" {
		commodity = strings.ToLower(mt)
	}
	return
}

func meterCommodity(s *Sensor) string {
	_, _, c := (&dec{s: s}).meterType()
	return c
}

func (d *dec) decodeMeter() {
	d.meter = true
	p := meterProto(d.s.Model)
	typ, typKey, commodity := d.meterType()
	hasTyp := typKey != ""
	if mt, ok := d.s.Info["MeterType"]; ok {
		d.add(DecodedField{Key: "MeterType", Label: "rtl_433 meter type", Value: mt, Group: "protocol", Raw: mt})
	}
	d.kind = meterKind[commodity]
	if d.kind == "" {
		d.kind = "Utility meter"
	}
	ertType := int(typ) & 0x0f
	if hasTyp {
		note := "Low 4 bits of the endpoint type byte tell the commodity (rtlamr wiki, Protocol; rtlamr meters.md)."
		if int(typ) != ertType {
			note = fmt.Sprintf("Sent as 0x%02X; the low 4 bits are the ERT type (rtlamr wiki, Protocol).", int(typ))
		}
		if ertType == 12 {
			note += " Type 12 is listed for both gas and electric meters (rtlamr meters.csv has 4 gas, 1 electric), so gas is a best guess."
		}
		name := commodity
		if name == "" {
			name = "not in the published tables"
		}
		d.add(DecodedField{Key: typKey, Label: "ERT type", Value: fmt.Sprintf("%d (%s)", ertType, name), Note: note, Group: "device", Raw: typ})
	}
	// IDM and NetIDM share a packet; both decoders fire on every one of
	// them. Type 7 is plain IDM, type 8 NetIDM (rtlamr-collect STRICTIDM).
	wrongLayout := hasTyp && (p == "NetIDM" && ertType == 7 || p == "IDM" && ertType == 8)
	if wrongLayout {
		other := map[string]string{"NetIDM": "IDM", "IDM": "NetIDM"}[p]
		d.add(DecodedField{Key: "_layout", Label: "Decode", Value: "probably the wrong layout", Group: "status",
			Note: fmt.Sprintf("ERT type %d meters send %s. rtl_433 and rtlamr decode every such frame both ways, so these %s numbers likely don't mean anything for this meter. Use its %s entry.", ertType, other, p, other)})
		d.tags = append(d.tags, "wrong layout, see "+other)
	}

	mod := counterMod(p)
	ck := consumptionKey(d.s.Readings)
	if ck != "" {
		v := d.s.Readings[ck]
		if p == "NetIDM" || p == "IDM" {
			v = unsigned32(v)
		}
		label := "Meter reading"
		if p == "NetIDM" {
			label = "Consumed (total)"
		}
		d.add(DecodedField{Key: ck, Label: label, Value: fnum(v, 0), Unit: "", Note: unitNote(commodity), Top: !wrongLayout, Raw: d.s.Readings[ck]})
		if !wrongLayout {
			d.tags = append(d.tags, "reads "+fnum(v, 0))
		}
	}
	for _, g := range []string{"LastGenerationCount", "LastGeneration"} {
		if v, ok := d.s.Readings[g]; ok {
			d.add(DecodedField{Key: g, Label: "Generated (total)", Value: fnum(v, 0), Note: "Total sent back to the grid, on net meters (rtlamr wiki, NetIDM).", Raw: v})
		}
	}
	if v, ok := d.s.Readings["LastConsumptionNet"]; ok {
		d.add(DecodedField{Key: "LastConsumptionNet", Label: "Net (consumed minus generated)", Value: fnum(v, 0), Raw: v})
	}

	// usage: the meter's own 5-minute intervals when it sends them, else
	// the change between readings
	iv := d.s.Series["DifferentialConsumptionIntervals"]
	rateDone := false
	if len(iv) >= 12 && !wrongLayout && p == "IDM" {
		hour := 0.0
		for _, x := range iv[:12] {
			hour += x
		}
		all, peak := 0.0, 0.0
		for _, x := range iv {
			all += x
			peak = math.Max(peak, x)
		}
		span := time.Duration(len(iv)) * idmInterval
		d.add(DecodedField{Key: "_rate", Label: "Usage, last hour", Value: fnum(hour, 0), Unit: "per hour", Top: true,
			Note: "Sum of the meter's last twelve 5-minute intervals (IDM differential intervals).", Raw: hour})
		d.add(DecodedField{Key: "DifferentialConsumptionIntervals", Label: "Usage, last " + fmtSpan(span), Value: fnum(all, 0),
			Note: fmt.Sprintf("%d intervals of 5 minutes, busiest %s in 5 minutes.", len(iv), fnum(peak, 0)), Raw: iv})
		d.tags = append(d.tags, fnum(hour, 0)+" in the last hour")
		d.kWhCheck(hour, commodity)
		rateDone = true
	}
	if !rateDone && ck != "" && !wrongLayout {
		if r, span, ok := histRate(d.hist, ck, mod); ok {
			d.add(DecodedField{Key: "_rate", Label: "Usage rate", Value: fnum(r, rateDigits(r)), Unit: "per hour", Top: true,
				Note: fmt.Sprintf("From the change in the reading over the last %s.", fmtSpan(span)), Raw: r})
			if r == 0 {
				d.tags = append(d.tags, "no use in the last "+fmtSpan(span))
			} else {
				d.tags = append(d.tags, "about "+fnum(r, rateDigits(r))+" an hour")
			}
			d.kWhCheck(r, commodity)
		}
	}

	// tamper
	tamperSeen, tamperMoved := false, false
	scmTamper := func(k, label, what string) {
		v, ok := d.num(k)
		if !ok {
			return
		}
		note := what + " A change between readings means a new event; the number itself doesn't (Itron TDC-0605-002)."
		if c := d.histChange(k); c != "" {
			note += " " + c
			tamperSeen = true
			if strings.HasPrefix(c, "Changed") {
				tamperMoved = true
				d.tags = append(d.tags, strings.ToLower(label)+" count changed")
			}
		}
		d.add(DecodedField{Key: k, Label: label, Value: fnum(v, 0), Note: note, Group: "status", Raw: d.raw(k)})
	}
	const phy = "2-bit counter of tamper events such as tilt or a cut cable."
	const enc = "2-bit counter. On encoder ERTs it can also step on a register communication error, not only a tamper."
	scmTamper("TamperPhy", "Physical tamper", phy)
	scmTamper("physical_tamper", "Physical tamper", phy)
	scmTamper("TamperEnc", "Encoder tamper", enc)
	scmTamper("encoder_tamper", "Encoder tamper", enc)
	if p == "SCM+" && d.has("Tamper") {
		v, _ := d.num("Tamper")
		note := "16 tamper bits. Neither rtlamr nor rtl_433 publishes what each bit means; a change between readings is what to watch."
		if c := d.histChange("Tamper"); c != "" {
			note += " " + c
			tamperSeen = true
			if strings.HasPrefix(c, "Changed") {
				tamperMoved = true
				d.tags = append(d.tags, "tamper flags changed")
			}
		}
		d.add(DecodedField{Key: "Tamper", Label: "Tamper flags", Value: fmt.Sprintf("0x%04X", uint64(v)), Note: note, Group: "status", Raw: d.raw("Tamper")})
	}
	if tamperSeen && !tamperMoved {
		d.tags = append(d.tags, "no new tamper")
	}
	if s, ok := d.s.Info["TamperCounters"]; ok {
		val := s
		if b, ok := bytesOf(s); ok {
			val = hexBytes(b)
		}
		d.add(DecodedField{Key: "TamperCounters", Label: "Tamper counters", Value: val, Group: "status", Raw: s,
			Note: "Six counter bytes (rtlamr wiki, IDM: Tamper Count). Which byte counts which event isn't published."})
	}
	if s, ok := d.s.Info["PowerOutageFlags"]; ok {
		f := DecodedField{Key: "PowerOutageFlags", Label: "Power outages", Group: "status", Raw: s, Value: s}
		if b, ok := bytesOf(s); ok {
			n := len(iv)
			if n == 0 {
				n = 47
			}
			bits := outageBits(b, n)
			out := 0
			last := -1
			for i, x := range bits {
				if x {
					out++
					if last < 0 {
						last = i
					}
				}
			}
			span := fmtSpan(time.Duration(n) * idmInterval)
			switch {
			case bits == nil:
				f.Value = hexBytes(b)
			case out == 0:
				f.Value = "none in the last " + span
				if !wrongLayout {
					d.tags = append(d.tags, "no outage in "+span)
				}
			default:
				f.Value = fmt.Sprintf("flagged in %d of the last %d intervals", out, n)
				f.Note = fmt.Sprintf("Most recent about %s ago.", fmtSpan(time.Duration(last)*idmInterval))
				if !wrongLayout {
					d.tags = append(d.tags, fmt.Sprintf("outage flag in %d of the last %d intervals", out, n))
				}
			}
			f.Note = strings.TrimSpace(f.Note + " One flag per 5-minute interval, read the way rtlamr-collect reads them; the rtlamr wiki doesn't describe the bits. Raw " + hexBytes(b) + ".")
		}
		d.add(f)
	}
	if v, ok := d.num("AsynchronousCounters"); ok {
		d.add(DecodedField{Key: "AsynchronousCounters", Label: "Async counter", Value: fnum(v, 0), Group: "status", Raw: d.raw("AsynchronousCounters"),
			Note: "Listed as Async Count in the rtlamr wiki with no description."})
	}
	if v, ok := d.num("ConsumptionIntervalCount"); ok {
		d.add(DecodedField{Key: "ConsumptionIntervalCount", Label: "Interval number", Value: fnum(v, 0), Group: "status", Raw: v,
			Note: "Goes up by one every 5 minutes and wraps after 255, so a new interval can be told from a repeat (rtlamr wiki)."})
	}
	if v, ok := d.num("TransmitTimeOffset"); ok {
		d.add(DecodedField{Key: "TransmitTimeOffset", Label: "Time into this interval", Value: fnum(v/16, 1), Unit: "s", Group: "status", Raw: v,
			Note: "Sent in 1/16 s since the first transmission for this interval (rtlamr wiki)."})
	}
	if v, ok := d.num("ModuleProgrammingState"); ok {
		d.add(DecodedField{Key: "ModuleProgrammingState", Label: "Programming state", Value: fmt.Sprintf("0x%02X", int(v)), Group: "device", Raw: v,
			Note: "How the utility set the module up. The values aren't published."})
	}
	if v, ok := d.num("ApplicationVersion"); ok {
		d.add(DecodedField{Key: "ApplicationVersion", Label: "Application version", Value: fnum(v, 0), Group: "device", Raw: v})
	}

	// Neptune R900 (rtlamr issue 29)
	bucket := func(v float64) string {
		b := []string{"none", "1 to 2 days", "3 to 7 days", "8 to 14 days", "15 to 21 days", "22 to 34 days", "35 days or more"}
		if i := int(v); i >= 0 && i < len(b) {
			return b[i]
		}
		return fmt.Sprintf("bucket %d (not in the published table)", int(v))
	}
	level := func(v float64, lo, hi string) string {
		switch int(v) {
		case 0:
			return "none"
		case 1:
			return lo
		case 2:
			return hi
		}
		return fmt.Sprintf("value %d (not in the published table)", int(v))
	}
	for _, k := range []string{"NoUse", "nouse"} {
		if v, ok := d.num(k); ok {
			d.add(DecodedField{Key: k, Label: "Days with no use", Value: bucket(v), Note: "Out of the past 35 days (rtlamr issue 29).", Group: "status", Raw: v})
		}
	}
	for _, k := range []string{"Leak", "leak"} {
		if v, ok := d.num(k); ok {
			d.add(DecodedField{Key: k, Label: "Days with a leak", Value: bucket(v), Note: "Out of the past 35 days (rtlamr issue 29).", Group: "status", Raw: v})
			if v > 0 {
				d.tags = append(d.tags, "leak "+bucket(v))
			}
		}
	}
	for _, k := range []string{"LeakNow", "leaknow"} {
		if v, ok := d.num(k); ok {
			w := level(v, "intermittent", "continuous")
			d.add(DecodedField{Key: k, Label: "Leak, past 24 h", Value: w, Group: "status", Top: v > 0, Raw: v})
			if v > 0 {
				d.tags = append(d.tags, w+" leak now")
			} else {
				d.tags = append(d.tags, "no leak now")
			}
		}
	}
	for _, k := range []string{"BackFlow", "backflow"} {
		if v, ok := d.num(k); ok {
			w := level(v, "low", "high")
			d.add(DecodedField{Key: k, Label: "Backflow, past 35 days", Value: w, Group: "status", Raw: v,
				Note: "Water running backward through the meter. It seems to need several events before the flag sets (rtlamr issue 29)."})
			if v > 0 {
				d.tags = append(d.tags, w+" backflow")
			}
		}
	}
	for _, k := range []string{"Unkn1", "Unkn2", "Unkn3", "Unkn4", "unkn1", "unkn2", "extra", "metertype", "Unknown_field_1", "Unknown_field_2"} {
		if d.has(k) {
			d.protocol(k, humanize(k), "Not described in the rtlamr or rtl_433 docs.", 0)
		}
	}

	// protocol plumbing
	d.protocol("FrameSync", "Frame sync", "Fixed marker that starts the packet.", 4)
	d.protocol("ProtocolID", "Protocol ID", "0x1E is SCM+ (rtlamr wiki).", 2)
	d.protocol("PacketTypeID", "Packet type", "0x1C is IDM (rtlamr wiki).", 2)
	d.protocol("PacketLength", "Packet length", "Bytes.", 0)
	d.protocol("HammingCode", "Hamming code", "Error check on the first byte.", 2)
	d.protocol("Preamble", "Preamble and sync", "0x5555 then the 0x16A3 sync word (rtlamr wiki).", 8)
	d.protocol("SerialNumberCRC", "Meter ID checksum", "CRC-16 of the meter ID.", 4)
	d.protocol("MeterIdCRC", "Meter ID checksum", "CRC-16 of the meter ID.", 4)
	d.protocol("PacketCRC", "Packet checksum", "", 4)
	d.protocol("EndpointID", "Endpoint ID", "Same as the meter ID.", -1)
	d.protocol("ERTSerialNumber", "Endpoint ID", "Same as the meter ID.", -1)
	if !rateDone && len(iv) > 0 {
		d.add(DecodedField{Key: "DifferentialConsumptionIntervals", Label: "Interval values", Value: fmt.Sprint(len(iv)) + " numbers", Group: "protocol", Raw: iv})
	}
}

// kWhCheck: if the rate can't be kWh for a house, say so (rtl_433 scmplus.c
// names kWh and 10 Wh as the two step sizes in use).
func (d *dec) kWhCheck(perHour float64, commodity string) {
	if commodity != "electric" || perHour <= 30 {
		return
	}
	for i := range d.out {
		if d.out[i].Key == "_rate" {
			d.out[i].Note += fmt.Sprintf(" As kWh that would be %s kW around the clock, far more than a house draws, so this meter likely counts 10 Wh steps (about %s kW).",
				fnum(perHour, 0), fnum(perHour/100, 1))
		}
	}
}

// histRate: counter change per hour, from the newest reading back to one
// at least 25 min older (and at most 6 h, so a rate isn't an old average).
func histRate(h []SensorPoint, k string, mod float64) (float64, time.Duration, bool) {
	n := len(h) - 1
	for n >= 0 {
		if _, ok := h[n].V[k]; ok {
			break
		}
		n--
	}
	if n < 1 {
		return 0, 0, false
	}
	p1 := h[n]
	t1 := readingTime(p1)
	for i := n - 1; i >= 0; i-- {
		v0, ok := h[i].V[k]
		if !ok {
			continue
		}
		dt := t1.Sub(readingTime(h[i]))
		if dt < 25*time.Minute {
			continue
		}
		if dt > 6*time.Hour {
			break
		}
		dv, ok := wrapDelta(v0, p1.V[k], mod)
		if !ok {
			return 0, 0, false
		}
		return dv / dt.Hours(), dt, true
	}
	return 0, 0, false
}

func rateDigits(v float64) int {
	if v == 0 || v >= 10 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return 2
}

func (d *dec) tpms() {
	d.kind = "Tire sensor"
	m := strings.ToLower(d.s.Model)
	if m == "ford" {
		// tpms_ford.c: moving while driven; at rest it sends once after
		// stopping and then every 6 h; learn when a TPMS tool wakes it.
		mv, _ := d.num("moving")
		ln, _ := d.num("learn")
		mode := "parked"
		note := "Sends once after the vehicle stops, then every 6 hours."
		switch {
		case ln != 0:
			mode, note = "learn", "Woken by a TPMS tool; sends 12 times in a row."
		case mv != 0:
			mode, note = "driving", "Sends while the vehicle is moving."
		}
		if d.has("moving") || d.has("learn") {
			d.add(DecodedField{Key: "moving", Label: "Mode", Value: mode, Note: strings.TrimSuffix(note, ".") + " (rtl_433 tpms_ford.c).", Group: "status", Top: true, Raw: d.raw("moving")})
			d.used["learn"] = true
			d.tags = append(d.tags, mode)
		}
		d.protocol("code", "Raw pressure / temperature / flag bytes", "", 0)
		if s, ok := d.s.Info["unknown"]; ok {
			note := "Flag bits rtl_433 hasn't worked out yet (0x80 and 0x10 of the flags byte)."
			d.add(DecodedField{Key: "unknown", Label: "Unexplained flag bits", Value: "0x" + strings.ToUpper(s), Note: note, Group: "protocol", Raw: s})
		}
		if s, ok := d.s.Info["unknown_3"]; ok {
			d.add(DecodedField{Key: "unknown_3", Label: "Low flag bits", Value: s, Group: "protocol", Raw: s,
				Note: "Bits 0x03 of the flags byte; rtl_433 notes 0x02 tends to show while moving, otherwise not understood."})
		}
	}
	if strings.HasPrefix(m, "schrader-smd3ma4") || strings.HasPrefix(m, "schrader-nis315g3") {
		// schraeder.c: 0 learn, 3 sudden pressure change, 5 wake-up, 7 driving
		if v, ok := d.num("flags"); ok {
			w := map[int]string{0: "learn", 3: "sudden pressure change", 5: "wake-up", 7: "driving"}[int(v)]
			if w == "" {
				w = fmt.Sprintf("flags %d (not in rtl_433's table)", int(v))
			}
			d.add(DecodedField{Key: "flags", Label: "Mode", Value: w, Group: "status", Top: true, Raw: v, Note: "From the sensor's 3 flag bits (rtl_433 schraeder.c)."})
			d.tags = append(d.tags, w)
			for _, k := range []string{"learn", "alarm", "wakeup"} {
				d.used[k] = true
			}
		}
	}
	for _, k := range []string{"flags", "status", "state"} {
		if d.has(k) && !d.used[k] {
			val := fmt.Sprint(d.raw(k))
			if v, ok := d.s.Readings[k]; ok {
				val = fmt.Sprintf("0x%02X", int(v))
			}
			d.add(DecodedField{Key: k, Label: humanize(k) + " bits", Value: val, Group: "protocol", Raw: d.raw(k),
				Note: "rtl_433 passes these through without saying what each bit means for this make."})
		}
	}
	if v, ok := d.num("learn"); ok && !d.used["learn"] {
		d.add(DecodedField{Key: "learn", Label: "Learn mode", Value: yesNo(v), Group: "status", Raw: v, Note: "Set when a TPMS tool wakes the sensor."})
	}
	if v, ok := d.num("alarm"); ok && !d.used["alarm"] {
		d.add(DecodedField{Key: "alarm", Label: "Pressure alarm", Value: yesNo(v), Group: "status", Raw: v})
	}
	d.used["type"] = true
}

func (d *dec) security() {
	sub := strings.ToLower(d.s.Info["subtype"])
	d.kind = map[bool]string{true: "Motion sensor", false: "Alarm sensor"}[strings.Contains(sub, "motion") || strings.Contains(sub, "pir")]
	if strings.Contains(sub, "contact") || d.has("contact_open") || d.has("closed") {
		d.kind = "Door / window sensor"
	}
	if strings.Contains(sub, "smoke") {
		d.kind = "Smoke detector"
	}
	if st, ok := d.s.Info["state"]; ok {
		d.add(DecodedField{Key: "state", Label: "State", Value: strings.ToLower(st), Top: true, Raw: st})
		d.used["contact_open"] = true
	}
	if sub != "" {
		d.add(DecodedField{Key: "subtype", Label: "Device type", Value: d.s.Info["subtype"], Group: "device", Raw: d.s.Info["subtype"]})
	}
	for i := 1; i <= 5; i++ {
		k := fmt.Sprintf("switch%d", i)
		if s, ok := d.s.Info[k]; ok {
			d.add(DecodedField{Key: k, Label: fmt.Sprintf("Input %d", i), Value: strings.ToLower(s), Top: i == 1, Raw: s,
				Note: "Latched state of this input (rtl_433 interlogix.c)."})
		}
	}
	if v, ok := d.num("event"); ok && strings.HasPrefix(d.s.Model, "Honeywell") {
		// honeywell.c: 0x80 open/close, 0x04 heartbeat
		var w []string
		if int(v)&0x80 != 0 {
			w = append(w, "open/close")
		}
		if int(v)&0x04 != 0 {
			w = append(w, "heartbeat")
		}
		d.add(DecodedField{Key: "event", Label: "Event bits", Value: fmt.Sprintf("0x%02X %s", int(v), strings.Join(w, ", ")), Group: "protocol", Raw: v,
			Note: "0x80 is open/close, 0x04 is heartbeat (rtl_433 honeywell.c)."})
	}
	d.protocol("raw_message", "Raw message", "", 0)
	d.protocol("status_hex", "Status bits", "", 0)
	d.protocol("esn", "ESN", "Same as the ID.", 0)
}

// decodeSensor builds Decoded and Summary for one sensor. hist is its
// history (may be nil).
func decodeSensor(s *Sensor, hist []SensorPoint) ([]DecodedField, string) {
	d := &dec{s: s, hist: hist, used: map[string]bool{}}
	switch s.Category {
	case "meter":
		d.decodeMeter()
	case "tpms":
		d.tpms()
	case "security":
		d.security()
	case "weather":
		d.kind = "Weather sensor"
	case "remote":
		d.kind = "Remote"
	case "energy":
		d.kind = "Energy monitor"
	}
	if s.Category != "meter" && meterProto(s.Model) != "" {
		d.decodeMeter() // filed under other before the category rule knew it
	}
	// the common rtl_433 fields, in a stable order
	keys := make([]string, 0, len(s.Readings))
	for k := range s.Readings {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ri, rj := keyRank(keys[i]), keyRank(keys[j])
		return ri < rj || ri == rj && keys[i] < keys[j]
	})
	for _, k := range keys {
		if d.used[k] {
			continue
		}
		v := s.Readings[k]
		sp, ok := rtlFields[k]
		if !ok {
			sp, ok = suffixSpec(k)
		}
		if !ok {
			d.add(DecodedField{Key: k, Label: humanize(k), Value: fnum(v, autoDigits(v)), Group: guessGroup(k), Raw: v})
			continue
		}
		f := DecodedField{Key: k, Label: sp.label, Unit: sp.unit, Note: sp.note, Group: sp.group, Top: sp.top, Raw: v}
		if sp.words != nil {
			f.Value = sp.words(v)
		} else {
			cv := v
			if sp.conv != nil {
				cv = sp.conv(v)
			}
			f.Value = fnum(cv, sp.digits)
			if sp.alt != nil {
				f.Alt = sp.alt(v)
			}
		}
		if k == "battery_ok" && v <= 0 {
			d.tags = append(d.tags, "battery LOW")
		}
		if (k == "tamper" || k == "alarm") && v != 0 {
			d.tags = append(d.tags, strings.ToUpper(sp.label))
		}
		d.add(f)
	}
	ikeys := make([]string, 0, len(s.Info))
	for k := range s.Info {
		ikeys = append(ikeys, k)
	}
	sort.Strings(ikeys)
	for _, k := range ikeys {
		if d.used[k] || k == "utility" {
			continue
		}
		v := s.Info[k]
		d.add(DecodedField{Key: k, Label: humanize(k), Value: v, Group: guessGroup(k), Raw: v})
	}
	if s.Channel != "" {
		d.out = append(d.out, DecodedField{Key: "_channel", Label: "Channel", Value: s.Channel, Group: "device", Note: "Set by a switch or chosen at power-up; tells sensors of the same model apart."})
	}
	// readings first, in the order they were added
	order := map[string]int{"reading": 0, "status": 1, "device": 2, "protocol": 3}
	sort.SliceStable(d.out, func(i, j int) bool { return order[d.out[i].Group] < order[d.out[j].Group] })
	return d.out, d.summary()
}

func (d *dec) summary() string {
	kind := d.kind
	if kind == "" {
		kind = humanize(d.s.Model)
	}
	parts := []string{kind}
	if d.meter {
		parts = append(parts, d.tags...)
		return strings.Join(parts, " · ")
	}
	n := 0
	for _, f := range d.out {
		if f.Top && f.Group == "reading" && n < 3 {
			parts = append(parts, withUnit(f.Value, f.Unit))
			n++
		}
	}
	if n == 0 {
		for _, f := range d.out {
			if f.Group == "reading" && n < 2 {
				parts = append(parts, f.Label+" "+withUnit(f.Value, f.Unit))
				n++
			}
		}
	}
	parts = append(parts, d.tags...)
	return strings.Join(parts, " · ")
}

// withUnit: "51.4 °F", "63%".
func withUnit(v, u string) string {
	if u == "" {
		return v
	}
	if u == "%" || u == "°" {
		return v + u
	}
	return v + " " + u
}

// keyRank orders the readings the way people read a station: temperature
// (or tire pressure) first, then humidity, wind, rain.
func keyRank(k string) int {
	for i, p := range [][]string{{"temperature", "pressure_PSI", "pressure_psi", "pressure_kPa", "pressure_bar"}, {"humidity", "moisture"}, {"wind_avg", "wind_speed"}, {"wind_dir"}, {"rain"}} {
		for _, x := range p {
			if strings.HasPrefix(k, x) {
				return i
			}
		}
	}
	return 9
}

// suffixSpec handles rtl_433 <type>_<unit> names not in rtlFields.
func suffixSpec(k string) (fieldSpec, bool) {
	l := humanize(k[:strings.LastIndex(k, "_")+1])
	switch {
	case strings.HasPrefix(k, "temperature") && strings.HasSuffix(k, "_C"):
		sp := tempSpec(l, false)
		sp.top = false
		return sp, true
	case strings.HasPrefix(k, "temperature") && strings.HasSuffix(k, "_F"):
		sp := tempSpec(l, true)
		sp.top = false
		return sp, true
	case strings.HasPrefix(k, "humidity"):
		return fieldSpec{label: humanize(k), unit: "%", digits: 0}, true
	case strings.HasSuffix(k, "_V"):
		return fieldSpec{label: l, unit: "V", digits: 2}, true
	case strings.HasSuffix(k, "_W"):
		return fieldSpec{label: l, unit: "W", digits: 0}, true
	case strings.HasSuffix(k, "_kWh"):
		return fieldSpec{label: l, unit: "kWh", digits: 2}, true
	case strings.HasSuffix(k, "_dB"):
		return fieldSpec{label: l, unit: "dB", digits: 1}, true
	case strings.HasSuffix(k, "_deg"):
		return fieldSpec{label: l, unit: "°", digits: 0}, true
	}
	return fieldSpec{}, false
}

// guessGroup puts decoder plumbing out of the way.
func guessGroup(k string) string {
	l := strings.ToLower(k)
	for _, w := range []string{"crc", "checksum", "sync", "preamble", "hamming", "length", "mic", "raw", "unknown", "unkn", "sequence", "repeat", "message_type", "msg_type"} {
		if strings.Contains(l, w) {
			return "protocol"
		}
	}
	if strings.Contains(l, "battery") || strings.Contains(l, "tamper") || strings.Contains(l, "alarm") {
		return "status"
	}
	return "reading"
}

// humanize: "LastConsumptionCount" -> "Last consumption count",
// "ERTType" -> "ERT type", "wind_avg_km_h" -> "Wind avg km h".
func humanize(k string) string {
	k = strings.Trim(strings.ReplaceAll(k, "_", " "), " ")
	var b strings.Builder
	r := []rune(k)
	for i, c := range r {
		if i > 0 && unicode.IsUpper(c) && r[i-1] != ' ' {
			prevLower := unicode.IsLower(r[i-1]) || unicode.IsDigit(r[i-1])
			nextLower := i+1 < len(r) && unicode.IsLower(r[i+1])
			if prevLower || (nextLower && unicode.IsUpper(r[i-1])) {
				b.WriteRune(' ')
			}
		}
		b.WriteRune(c)
	}
	words := strings.Fields(b.String())
	for i, w := range words {
		// keep acronyms (ERT, ID, CRC); lower the rest after the first word
		if len(w) > 1 && strings.ToUpper(w) == w {
			continue
		}
		if i == 0 {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		} else {
			words[i] = strings.ToLower(w)
		}
	}
	return strings.Join(words, " ")
}

func autoDigits(v float64) int {
	if v == math.Trunc(v) {
		return 0
	}
	return 2
}

// fnum formats with US thousands separators.
func fnum(v float64, digits int) string {
	s := strconv.FormatFloat(v, 'f', digits, 64)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	intPart, frac := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, frac = s[:i], s[i:]
	}
	var b strings.Builder
	for i, c := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	out := b.String() + frac
	if neg && strings.Trim(out, "0.,") != "" {
		out = "-" + out
	}
	return out
}

// fmtSpan: 3h55m -> "3 h 55 min", 45m -> "45 min".
func fmtSpan(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	switch {
	case m >= 48*60:
		return fmt.Sprintf("%d days", m/1440)
	case m >= 60 && m%60 == 0:
		return fmt.Sprintf("%d h", m/60)
	case m >= 60:
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	}
	return fmt.Sprintf("%d min", m)
}

func compass16(az float64) string {
	return []string{"N", "NNE", "NE", "ENE", "E", "ESE", "SE", "SSE", "S", "SSW", "SW", "WSW", "W", "WNW", "NW", "NNW"}[int(math.Round(math.Mod(az+360, 360)/22.5))%16]
}

// ---------- charts ----------

// SensorChart is one chart for the detail panel, already in display units.
type SensorChart struct {
	Key    string        `json:"key"`
	Title  string        `json:"title"`
	Unit   string        `json:"unit,omitempty"`
	Note   string        `json:"note,omitempty"`
	Series []ChartSeries `json:"series"`
}

type ChartSeries struct {
	Name string       `json:"name"`
	Pts  [][2]float64 `json:"pts"` // [unix ms, value]
}

func unixMS(t time.Time) float64 { return float64(t.UnixMilli()) }

// meterIntervals merges every IDM message's 5-minute intervals into one
// series keyed by interval start (later messages win). Anchored on the
// first message's boundary; meter clocks drift seconds a day, not minutes.
func meterIntervals(hists [][]SensorPoint) map[time.Time]float64 {
	out := map[time.Time]float64{}
	var anchor time.Time
	for _, h := range hists {
		for _, p := range h {
			iv := p.A["DifferentialConsumptionIntervals"]
			if len(iv) == 0 {
				continue
			}
			b := idmBoundary(p.T, p.V["TransmitTimeOffset"])
			if anchor.IsZero() {
				anchor = b
			}
			// snap to one grid so repeats of an interval land on the same key
			n := math.Round(float64(b.Sub(anchor)) / float64(idmInterval))
			b = anchor.Add(time.Duration(n) * idmInterval)
			for i, x := range iv {
				out[b.Add(-time.Duration(i+1)*idmInterval)] = x
			}
		}
	}
	return out
}

// sensorCharts builds the detail charts for s from its history and, for
// meters, the history of the same meter heard as other message types.
func sensorCharts(s Sensor, hist []SensorPoint, siblings map[string][]SensorPoint, sibModels map[string]string) []SensorChart {
	out := []SensorChart{}
	if s.Category == "meter" || meterProto(s.Model) != "" {
		out = append(out, meterCharts(s, hist, siblings, sibModels)...)
		return out
	}
	keys := []string{}
	for k := range s.Readings {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { // the card's readings first
		ti, tj := rtlFields[keys[i]].top, rtlFields[keys[j]].top
		return ti && !tj || ti == tj && keys[i] < keys[j]
	})
	for _, k := range keys {
		sp, ok := rtlFields[k]
		if !ok {
			sp, ok = suffixSpec(k)
		}
		if ok && sp.words != nil && k != "wind_dir_deg" {
			continue // flags chart badly; the table shows them
		}
		label, unit := humanize(k), ""
		if ok {
			label, unit = sp.label, sp.unit
		}
		if k == "wind_dir_deg" {
			unit = "°"
		}
		var pts [][2]float64
		seen := map[float64]bool{}
		for _, p := range hist {
			v, has := p.V[k]
			if !has {
				continue
			}
			if ok && sp.conv != nil {
				v = sp.conv(v)
			}
			seen[v] = true
			pts = append(pts, [2]float64{unixMS(p.T), v})
		}
		if len(seen) < 2 || guessGroup(k) == "protocol" {
			continue
		}
		out = append(out, SensorChart{Key: k, Title: label, Unit: unit, Series: []ChartSeries{{Name: label, Pts: pts}}})
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func meterCharts(s Sensor, hist []SensorPoint, siblings map[string][]SensorPoint, sibModels map[string]string) []SensorChart {
	var out []SensorChart
	commodity := meterCommodity(&s)
	unit := unitGuess(commodity)
	if unit != "" {
		unit = "meter units, likely " + unit
	} else {
		unit = "meter units"
	}
	// readings from this key and the same meter's other message types
	type rd struct {
		t time.Time
		v float64
	}
	mod := counterMod(meterProto(s.Model))
	var rs []rd
	hists := [][]SensorPoint{hist}
	add := func(h []SensorPoint, model string) {
		p := meterProto(model)
		if p == "NetIDM" || counterMod(p) != mod {
			return // NetIDM reads the IDM frame with another layout
		}
		for _, pt := range h {
			if k := consumptionKey(pt.V); k != "" {
				rs = append(rs, rd{readingTime(pt), unsigned32(pt.V[k])})
			}
		}
	}
	add(hist, s.Model)
	for k, h := range siblings {
		add(h, sibModels[k])
		if meterProto(sibModels[k]) == "IDM" {
			hists = append(hists, h)
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].t.Before(rs[j].t) })

	// 1. hourly usage from the meter's own 5-minute intervals
	if p := meterProto(s.Model); p != "NetIDM" {
		iv := meterIntervals(hists)
		hours := map[time.Time][2]float64{} // sum, count
		for t, v := range iv {
			hr := t.Truncate(time.Hour)
			x := hours[hr]
			hours[hr] = [2]float64{x[0] + v, x[1] + 1}
		}
		var pts [][2]float64
		for t, x := range hours {
			if x[1] >= 12 { // whole hours only
				pts = append(pts, [2]float64{unixMS(t), x[0]})
			}
		}
		sort.Slice(pts, func(i, j int) bool { return pts[i][0] < pts[j][0] })
		if len(pts) > 1 {
			out = append(out, SensorChart{Key: "usage_hour", Title: "Usage per hour", Unit: unit,
				Note: "Summed from the meter's own 5-minute intervals (IDM). Only whole hours are shown.", Series: []ChartSeries{{Name: "per hour", Pts: pts}}})
		}
	}
	// 2. rate between readings
	var rate [][2]float64
	for i := 1; i < len(rs); i++ {
		dt := rs[i].t.Sub(rs[i-1].t)
		if dt < 10*time.Minute {
			continue
		}
		dv, ok := wrapDelta(rs[i-1].v, rs[i].v, mod)
		if !ok {
			continue
		}
		mid := rs[i-1].t.Add(dt / 2)
		rate = append(rate, [2]float64{unixMS(mid), dv / dt.Hours()})
	}
	// shown until the interval chart has a few hours of its own
	if len(rate) > 1 && (len(out) == 0 || len(out[0].Series[0].Pts) < 6) {
		out = append(out, SensorChart{Key: "usage_rate", Title: "Usage rate", Unit: unit + " per hour",
			Note: "Change in the reading between sightings, divided by the time between them.", Series: []ChartSeries{{Name: "per hour", Pts: rate}}})
	}
	// 3. usage per day, from the reading at each local midnight
	at := func(t time.Time) (float64, bool) {
		for i := 1; i < len(rs); i++ {
			if !rs[i].t.Before(t) && !rs[i-1].t.After(t) {
				span := rs[i].t.Sub(rs[i-1].t)
				if span > 6*time.Hour {
					return 0, false
				}
				dv, ok := wrapDelta(rs[i-1].v, rs[i].v, mod)
				if !ok {
					return 0, false
				}
				f := 0.0
				if span > 0 {
					f = float64(t.Sub(rs[i-1].t)) / float64(span)
				}
				return rs[i-1].v + dv*f, true
			}
		}
		return 0, false
	}
	if len(rs) > 1 {
		var days [][2]float64
		start := rs[0].t.Local()
		d0 := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.Local)
		for d := d0; d.Before(rs[len(rs)-1].t); d = d.AddDate(0, 0, 1) {
			a, ok1 := at(d)
			b, ok2 := at(d.AddDate(0, 0, 1))
			if ok1 && ok2 {
				if dv, ok := wrapDelta(a, b, mod); ok {
					days = append(days, [2]float64{unixMS(d), math.Round(dv)})
				}
			}
		}
		if len(days) > 0 {
			out = append(out, SensorChart{Key: "usage_day", Title: "Usage per day", Unit: unit,
				Note: "Reading at midnight to the next midnight, interpolated between sightings. Days with a gap over 6 h around midnight are left out.", Series: []ChartSeries{{Name: "per day", Pts: days}}})
		}
	}
	// 4. the running total
	if len(rs) > 1 {
		pts := make([][2]float64, len(rs))
		for i, r := range rs {
			pts[i] = [2]float64{unixMS(r.t), r.v}
		}
		out = append(out, SensorChart{Key: "reading", Title: "Meter reading", Unit: unit, Series: []ChartSeries{{Name: "reading", Pts: pts}}})
	}
	return out
}
