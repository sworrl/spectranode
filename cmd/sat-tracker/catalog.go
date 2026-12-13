package main

// Downlink is one frequency worth listening to on a satellite.
type Downlink struct {
	Hz   int64  `json:"hz"`
	Mode string `json:"mode"`
	Note string `json:"note,omitempty"`
}

// Entry is a curated satellite: what it is and where to listen.
type Entry struct {
	NORAD     int        `json:"norad"`
	Name      string     `json:"name"`
	Category  string     `json:"category"` // station | amateur | weather | visual | other
	Downlinks []Downlink `json:"downlinks,omitempty"`
	Note      string     `json:"note,omitempty"`
}

// catalog is tracked by default. Frequencies are the published downlinks;
// a satellite with none listed is tracked for position only. NOAA 15, 18
// and 19 were decommissioned in 2025 and are left out.
var catalog = []Entry{
	{NORAD: 25544, Name: "ISS", Category: "station", Note: "ARISS SSTV events and the cross-band voice repeater", Downlinks: []Downlink{
		{437_550_000, "FM", "SSTV during ARISS events (Robot 36 since late 2025)"},
		{437_800_000, "FM", "Voice repeater downlink (uplink 145.990, 67 Hz)"},
		{145_800_000, "FM", "Crew voice; SSTV before late 2025"},
		{145_825_000, "AFSK", "APRS digipeater, 1200 bd"},
	}},
	{NORAD: 48274, Name: "Tiangong (CSS)", Category: "station", Note: "Bright naked-eye pass"},
	{NORAD: 27607, Name: "SO-50", Category: "amateur", Note: "FM repeater", Downlinks: []Downlink{
		{436_795_000, "FM", "Repeater downlink (uplink 145.850, 67 Hz)"},
	}},
	{NORAD: 43017, Name: "AO-91", Category: "amateur", Note: "FM repeater, daylight only (battery degraded)", Downlinks: []Downlink{
		{145_960_000, "FM", "Repeater downlink (uplink 435.250, 67 Hz)"},
	}},
	{NORAD: 43678, Name: "PO-101", Category: "amateur", Note: "FM repeater when scheduled", Downlinks: []Downlink{
		{145_900_000, "FM", "Repeater downlink (uplink 437.500, 141.3 Hz)"},
	}},
	{NORAD: 44909, Name: "RS-44", Category: "amateur", Note: "Linear transponder, inverting", Downlinks: []Downlink{
		{435_640_000, "SSB", "Transponder 435.610–435.670"},
		{435_605_000, "CW", "Beacon"},
	}},
	{NORAD: 7530, Name: "AO-7", Category: "amateur", Note: "Launched 1974; works in sunlight only", Downlinks: []Downlink{
		{145_950_000, "SSB", "Mode B transponder 145.925–145.975"},
	}},
	{NORAD: 24278, Name: "FO-29", Category: "amateur", Note: "Linear transponder when switched on", Downlinks: []Downlink{
		{435_850_000, "SSB", "Transponder 435.800–435.900"},
		{435_795_000, "CW", "Beacon"},
	}},
	{NORAD: 57166, Name: "Meteor-M2 3", Category: "weather", Note: "LRPT imagery", Downlinks: []Downlink{
		{137_900_000, "LRPT", "Operators move it between 137.100 and 137.900; check current status"},
	}},
	{NORAD: 59051, Name: "Meteor-M2 4", Category: "weather", Note: "LRPT imagery", Downlinks: []Downlink{
		{137_900_000, "LRPT", "Operators move it between 137.100 and 137.900; check current status"},
	}},
	{NORAD: 20580, Name: "Hubble", Category: "visual", Note: "Visible at dusk and dawn"},
}
