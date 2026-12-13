package freqdb

import (
	"fmt"
	"strings"
	"time"
)

// ChannelPlans returns the fixed US channel plans and well-known calling
// frequencies: usable anywhere, so they carry no location. Sources: FCC
// Parts 80 (marine), 87 (aviation), 90 (land mobile interoperability),
// 95 (FRS/GMRS/MURS/CB) and 97 (amateur band plans and calling channels).
func ChannelPlans() []Signal {
	var out []Signal
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	add := func(cat, mode string, bw int, mhz float64, name, notes string) {
		hz := int64(mhz*1e6 + 0.5)
		id := fmt.Sprintf("%s:%s:%d", SrcPlans, cat, hz)
		out = append(out, Signal{ID: id, FreqHz: hz, BandwidthHz: bw, Mode: mode, Category: cat, Name: name, Notes: notes,
			Source: SrcPlans, SourceID: strings.TrimPrefix(id, SrcPlans+":"), Updated: now})
	}

	// NOAA Weather Radio channels (local transmitters come from the NWS importer).
	for _, wx := range []struct {
		mhz float64
		ch  string
	}{{162.550, "WX1"}, {162.400, "WX2"}, {162.475, "WX3"}, {162.425, "WX4"}, {162.450, "WX5"}, {162.500, "WX6"}, {162.525, "WX7"}} {
		add(CatNWR, "NFM", 12_500, wx.mhz, "NOAA Weather Radio "+wx.ch, "channel plan")
	}

	// Marine VHF (Part 80), 25 kHz NFM.
	for _, m := range []struct {
		mhz  float64
		name string
	}{
		{156.800, "Marine ch 16 distress, safety and calling"}, {156.450, "Marine ch 9 boater calling"},
		{156.300, "Marine ch 6 inter-ship safety"}, {156.650, "Marine ch 13 bridge-to-bridge"},
		{157.100, "Marine ch 22A Coast Guard liaison"}, {156.600, "Marine ch 12 port operations"},
		{156.700, "Marine ch 14 port operations"}, {156.425, "Marine ch 68 non-commercial"},
		{156.475, "Marine ch 69 non-commercial"}, {156.575, "Marine ch 71 non-commercial"},
		{156.625, "Marine ch 72 ship-to-ship"}, {156.925, "Marine ch 78A non-commercial"},
		{157.050, "Marine ch 21A Coast Guard"}, {157.150, "Marine ch 23A Coast Guard"},
	} {
		add(CatMarine, "NFM", 25_000, m.mhz, m.name, "Part 80")
	}
	add(CatMarine, "DIGITAL", 25_000, 156.525, "Marine ch 70 DSC", "Part 80, digital selective calling")
	add(CatAIS, "DIGITAL", 25_000, 161.975, "AIS 1", "ship positions, GMSK 9600")
	add(CatAIS, "DIGITAL", 25_000, 162.025, "AIS 2", "ship positions, GMSK 9600")

	// Aviation (Part 87), AM.
	for _, a := range []struct {
		mhz  float64
		name string
	}{
		{121.500, "Aviation emergency (guard)"}, {243.000, "Military aviation emergency (UHF guard)"},
		{122.750, "Air-to-air, fixed wing"}, {123.025, "Air-to-air, helicopters"}, {123.450, "Air-to-air (informal)"},
		{122.800, "UNICOM"}, {122.700, "UNICOM"}, {122.725, "UNICOM"}, {123.000, "UNICOM"},
		{122.975, "UNICOM (high altitude)"}, {123.050, "UNICOM (heliports)"}, {123.075, "UNICOM (heliports)"},
		{122.900, "MULTICOM"}, {122.200, "Flight service station"}, {123.100, "Search and rescue"},
	} {
		add(CatAviation, "AM", 8_330, a.mhz, a.name, "Part 87")
	}

	// Public safety national interoperability (Part 90), NFM 12.5 kHz.
	for _, p := range []struct {
		mhz  float64
		name string
	}{
		{155.7525, "VCALL10 national VHF calling"}, {151.1375, "VTAC11"}, {154.4525, "VTAC12"},
		{158.7375, "VTAC13"}, {159.4725, "VTAC14"},
		{453.2125, "UCALL40 national UHF calling"}, {453.4625, "UTAC41"}, {453.7125, "UTAC42"}, {453.8625, "UTAC43"},
		{851.0125, "8CALL90 national 800 MHz calling"}, {851.5125, "8TAC91"}, {852.0125, "8TAC92"},
		{852.5125, "8TAC93"}, {853.0125, "8TAC94"},
	} {
		add(CatPublicSafety, "NFM", 12_500, p.mhz, p.name, "national interoperability")
	}

	// Business itinerant (Part 90) "colour dot" channels.
	for _, b := range []struct {
		mhz  float64
		name string
	}{
		{151.625, "Business itinerant (red dot)"}, {151.955, "Business itinerant (purple dot)"},
		{464.500, "Business itinerant (brown dot)"}, {464.550, "Business itinerant (yellow dot)"},
		{467.850, "Business itinerant (silver star)"}, {467.875, "Business itinerant (gold star)"},
		{467.900, "Business itinerant (red star)"}, {467.925, "Business itinerant (blue star)"},
		{469.500, "Business itinerant"}, {469.550, "Business itinerant"},
	} {
		add(CatBusiness, "NFM", 12_500, b.mhz, b.name, "Part 90 itinerant")
	}

	// FRS / GMRS (Part 95).
	for i := 0; i < 7; i++ {
		add(CatFRS, "NFM", 12_500, 462.5625+0.025*float64(i), fmt.Sprintf("FRS/GMRS ch %d", i+1), "shared FRS and GMRS")
	}
	for i := 0; i < 7; i++ {
		add(CatFRS, "NFM", 12_500, 467.5625+0.025*float64(i), fmt.Sprintf("FRS ch %d", i+8), "FRS only, 0.5 W")
	}
	for i := 0; i < 8; i++ {
		add(CatGMRS, "NFM", 20_000, 462.550+0.025*float64(i), fmt.Sprintf("FRS/GMRS ch %d", i+15), "GMRS repeater output; input +5 MHz")
	}

	// MURS (Part 95).
	for i, mhz := range []float64{151.820, 151.880, 151.940, 154.570, 154.600} {
		bw := 11_250
		if i >= 3 {
			bw = 20_000
		}
		add(CatMURS, "NFM", bw, mhz, fmt.Sprintf("MURS ch %d", i+1), "Part 95")
	}

	// CB (Part 95), AM, 40 channels.
	cb := []float64{26.965, 26.975, 26.985, 27.005, 27.015, 27.025, 27.035, 27.055, 27.065, 27.075,
		27.085, 27.105, 27.115, 27.125, 27.135, 27.155, 27.165, 27.175, 27.185, 27.205,
		27.215, 27.225, 27.255, 27.235, 27.245, 27.265, 27.275, 27.285, 27.295, 27.305,
		27.315, 27.325, 27.335, 27.345, 27.355, 27.365, 27.375, 27.385, 27.395, 27.405}
	for i, mhz := range cb {
		name := fmt.Sprintf("CB ch %d", i+1)
		switch i + 1 {
		case 9:
			name += " (emergency)"
		case 19:
			name += " (highway)"
		}
		add(CatCB, "AM", 10_000, mhz, name, "Part 95")
	}

	// Amateur calling frequencies (Part 97 / ARRL band plans).
	for _, h := range []struct {
		mhz      float64
		mode, nm string
	}{
		{29.600, "NFM", "10 m FM simplex calling"}, {50.125, "USB", "6 m SSB calling"}, {52.525, "NFM", "6 m FM simplex calling"},
		{144.200, "USB", "2 m SSB calling"}, {146.520, "NFM", "2 m FM simplex calling"},
		{223.500, "NFM", "1.25 m FM simplex calling"}, {432.100, "USB", "70 cm SSB calling"},
		{446.000, "NFM", "70 cm FM simplex calling"}, {1294.500, "NFM", "23 cm FM simplex calling"},
	} {
		add(CatHamSimplex, h.mode, 12_500, h.mhz, h.nm, "band plan")
	}
	add(CatAPRS, "DIGITAL", 12_500, 144.390, "APRS (North America)", "AFSK 1200")

	// ISS and the weather birds we can hear without a dish.
	add(CatSatellite, "NFM", 12_500, 145.800, "ISS voice / SSTV (2 m)", "NORAD 25544")
	add(CatSatellite, "DIGITAL", 12_500, 145.825, "ISS APRS digipeater", "NORAD 25544, AFSK 1200")
	add(CatSatellite, "NFM", 12_500, 437.550, "ISS SSTV (70 cm, ARISS events)", "NORAD 25544, Robot 36")
	add(CatSatellite, "DIGITAL", 120_000, 137.100, "Meteor-M LRPT", "QPSK 72k; the pair switches between 137.100 and 137.900")
	add(CatSatellite, "DIGITAL", 120_000, 137.900, "Meteor-M LRPT", "QPSK 72k; the pair switches between 137.100 and 137.900")

	// Aircraft position broadcasts.
	add(CatADSB, "DIGITAL", 2_000_000, 1090.000, "ADS-B / Mode S", "PPM 1 Mbit")
	add(CatADSB, "DIGITAL", 2_000_000, 978.000, "UAT ADS-B (US, below FL180)", "1 Mbit CPFSK")
	return out
}
