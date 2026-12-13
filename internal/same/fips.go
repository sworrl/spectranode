package same

import (
	_ "embed"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Location is one PSSCCC code.
type Location struct {
	Code        string `json:"code"`        // PSSCCC as sent
	FIPS        string `json:"fips"`        // SSCCC
	Part        string `json:"part"`        // "" (all of it), "northwest" ... "southeast"
	State       string `json:"state"`       // postal code, "" for marine areas
	StateName   string `json:"state_name"`  // or the marine area
	County      string `json:"county"`      // "" when the whole state is meant
	Name        string `json:"name"`        // readable: "Monongalia County, WV"
	Marine      bool   `json:"marine,omitempty"`
	WholeState  bool   `json:"whole_state,omitempty"`
	WholeNation bool   `json:"whole_nation,omitempty"`
}

var parts = [...]string{"", "northwest", "north", "northeast", "west", "central", "east", "southwest", "south", "southeast"}

// ParseLocation reads PSSCCC.
func ParseLocation(code string) (Location, error) {
	if len(code) != 6 || !isDigits(code) {
		return Location{}, fmt.Errorf("location %q is not six digits", code)
	}
	l := Location{Code: code, FIPS: code[1:], Part: parts[code[0]-'0']}
	if code == "000000" {
		l.WholeNation, l.Name = true, "All of the United States"
		return l, nil
	}
	ss := code[1:3]
	if m, ok := marineAreas[ss]; ok {
		l.Marine, l.StateName = true, m
		l.Name = m + " (marine zone " + code[3:] + ")"
		return l, nil
	}
	st, ok := states[ss]
	if !ok {
		return l, fmt.Errorf("location %q: no state %s", code, ss)
	}
	l.State, l.StateName = st[0], st[1]
	if code[3:] == "000" {
		l.WholeState, l.Name = true, "All of "+st[1]
	} else if c, ok := County(l.FIPS); ok {
		l.County, l.Name = c.Name, c.Name+", "+c.State
	} else {
		l.Name = "County " + code[3:] + ", " + st[0]
	}
	if l.Part != "" {
		l.Name = strings.ToUpper(l.Part[:1]) + l.Part[1:] + " part of " + strings.TrimPrefix(l.Name, "All of ")
	}
	return l, nil
}

// Matches says whether this location covers the county fips (SSCCC).
func (l Location) Matches(fips string) bool {
	switch {
	case l.WholeNation:
		return true
	case l.WholeState:
		return len(fips) == 5 && fips[:2] == l.FIPS[:2]
	}
	return l.FIPS == fips
}

// CountyInfo is one county from the Census Gazetteer.
type CountyInfo struct {
	FIPS  string  `json:"fips"`
	State string  `json:"state"`
	Name  string  `json:"name"`
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
}

// counties.tsv: GEOID, USPS, NAME, INTPTLAT, INTPTLONG from the Census
// 2024 Gazetteer county file (public domain), plus Connecticut's eight
// legacy counties, which SAME codes still use.
//
//go:embed counties.tsv
var countiesTSV string

var (
	cOnce    sync.Once
	cByFIPS  map[string]CountyInfo
	cOrdered []CountyInfo
)

func loadCounties() {
	cByFIPS = map[string]CountyInfo{}
	for _, line := range strings.Split(countiesTSV, "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 5 {
			continue
		}
		lat, _ := strconv.ParseFloat(f[3], 64)
		lon, _ := strconv.ParseFloat(f[4], 64)
		c := CountyInfo{FIPS: f[0], State: f[1], Name: f[2], Lat: lat, Lon: lon}
		cByFIPS[c.FIPS] = c
		cOrdered = append(cOrdered, c)
	}
}

// County looks up a county by its five-digit FIPS code.
func County(fips string) (CountyInfo, bool) {
	cOnce.Do(loadCounties)
	c, ok := cByFIPS[fips]
	return c, ok
}

// Nearby lists the county whose centre is nearest (lat, lon) first, then
// every other county whose centre is within km, nearest first. The
// Gazetteer gives centres, not outlines, so "the county we're in" is the
// one with the nearest centre: right almost everywhere, worth a look near
// a county line.
func Nearby(lat, lon, km float64) []CountyInfo {
	cOnce.Do(loadCounties)
	type cd struct {
		c CountyInfo
		d float64
	}
	var all []cd
	for _, c := range cOrdered {
		if c.Lat == 0 && c.Lon == 0 {
			continue
		}
		all = append(all, cd{c, distKm(lat, lon, c.Lat, c.Lon)})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].d < all[j].d })
	var out []CountyInfo
	for i, x := range all {
		if i == 0 || x.d <= km {
			out = append(out, x.c)
		}
	}
	return out
}

func distKm(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371.0
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Sqrt(a))
}

// states: FIPS state code → postal code, name.
var states = map[string][2]string{
	"01": {"AL", "Alabama"}, "02": {"AK", "Alaska"}, "04": {"AZ", "Arizona"}, "05": {"AR", "Arkansas"},
	"06": {"CA", "California"}, "08": {"CO", "Colorado"}, "09": {"CT", "Connecticut"}, "10": {"DE", "Delaware"},
	"11": {"DC", "District of Columbia"}, "12": {"FL", "Florida"}, "13": {"GA", "Georgia"}, "15": {"HI", "Hawaii"},
	"16": {"ID", "Idaho"}, "17": {"IL", "Illinois"}, "18": {"IN", "Indiana"}, "19": {"IA", "Iowa"},
	"20": {"KS", "Kansas"}, "21": {"KY", "Kentucky"}, "22": {"LA", "Louisiana"}, "23": {"ME", "Maine"},
	"24": {"MD", "Maryland"}, "25": {"MA", "Massachusetts"}, "26": {"MI", "Michigan"}, "27": {"MN", "Minnesota"},
	"28": {"MS", "Mississippi"}, "29": {"MO", "Missouri"}, "30": {"MT", "Montana"}, "31": {"NE", "Nebraska"},
	"32": {"NV", "Nevada"}, "33": {"NH", "New Hampshire"}, "34": {"NJ", "New Jersey"}, "35": {"NM", "New Mexico"},
	"36": {"NY", "New York"}, "37": {"NC", "North Carolina"}, "38": {"ND", "North Dakota"}, "39": {"OH", "Ohio"},
	"40": {"OK", "Oklahoma"}, "41": {"OR", "Oregon"}, "42": {"PA", "Pennsylvania"}, "44": {"RI", "Rhode Island"},
	"45": {"SC", "South Carolina"}, "46": {"SD", "South Dakota"}, "47": {"TN", "Tennessee"}, "48": {"TX", "Texas"},
	"49": {"UT", "Utah"}, "50": {"VT", "Vermont"}, "51": {"VA", "Virginia"}, "53": {"WA", "Washington"},
	"54": {"WV", "West Virginia"}, "55": {"WI", "Wisconsin"}, "56": {"WY", "Wyoming"},
	"60": {"AS", "American Samoa"}, "66": {"GU", "Guam"}, "69": {"MP", "Northern Mariana Islands"},
	"72": {"PR", "Puerto Rico"}, "78": {"VI", "U.S. Virgin Islands"},
}

// marineAreas: the SS values NWS uses for marine forecast areas.
var marineAreas = map[string]string{
	"57": "Eastern North Pacific (coastal)", "58": "North Pacific (Alaska coastal)", "59": "Central Pacific (Hawaii coastal)",
	"61": "South Central Pacific", "65": "Western Pacific (Mariana coastal)", "73": "Western North Atlantic (coastal)",
	"75": "Western North Atlantic (Florida, Caribbean)", "77": "Gulf of America (coastal)",
	"91": "Lake Superior", "92": "Lake Michigan", "93": "Lake Huron", "94": "Lake St. Clair", "96": "Lake Erie",
	"97": "Lake Ontario", "98": "St. Lawrence River",
}
