package freqdb

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sworrl/spectranode/internal/fccradio"
	"github.com/sworrl/spectranode/internal/repeaters"
)

// Importer source names (Signal.Source).
const (
	SrcFCC          = "fcc"
	SrcNWR          = "nws_nwr"
	SrcSatNOGS      = "satnogs"
	SrcRepeaterBk   = "repeaterbook"
	SrcPlans        = "channel_plans"
	SrcRadioRefStub = "radioreference"
)

// Importer fetches raw files into a cache dir and converts them to Signals.
// Raw files are kept, so a rebuild with Offline set works without a network.
type Importer struct {
	CacheDir  string
	UserAgent string
	Offline   bool          // use cached raw files only
	MaxAge    time.Duration // refetch raw files older than this
	Client    *http.Client
	Log       func(string, ...any)

	RepeaterBookToken   string   // RepeaterBook app token (their terms require one)
	RepeaterBookUA      string   // the User-Agent registered with the token, with a contact email
	RepeaterBookStates  []string // e.g. "West Virginia", "PA"
	RepeaterBookCountry string   // only "United States" is wired
}

func (im Importer) logf(f string, a ...any) {
	if im.Log != nil {
		im.Log(f, a...)
	}
}

func (im Importer) client() *http.Client {
	if im.Client != nil {
		return im.Client
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (im Importer) fresh(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() == 0 {
		return false
	}
	return im.Offline || im.MaxAge <= 0 || time.Since(fi.ModTime()) < im.MaxAge
}

// get downloads url to dst unless a fresh copy exists.
func (im Importer) get(ctx context.Context, rawURL, dst string, hdr map[string]string) error {
	if im.fresh(dst) {
		return nil
	}
	if im.Offline {
		return fmt.Errorf("%s: not cached and offline", filepath.Base(dst))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", im.UserAgent)
	req.Header.Set("Accept", "*/*")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := im.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s: %s %s", rawURL, resp.Status, strings.TrimSpace(string(b)))
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// ---------------------------------------------------------------- FCC broadcast

// FCC imports AM, FM, FM translators and LPFM from the FCC list=4 query
// output, dated from the CDBS facility table. US federal public domain.
func (im Importer) FCC(ctx context.Context) ([]Signal, SourceInfo, error) {
	dir := filepath.Join(im.CacheDir, "fcc")
	need := false
	for _, lf := range fccradio.ListFiles {
		if !im.fresh(filepath.Join(dir, lf.File)) {
			need = true
		}
	}
	if !im.fresh(filepath.Join(dir, "facility.dat")) {
		need = true
	}
	if need {
		if im.Offline {
			return nil, SourceInfo{}, fmt.Errorf("fcc: raw files missing and offline")
		}
		f := fccradio.Fetcher{Client: im.client(), UserAgent: im.UserAgent, Log: im.Log}
		if err := f.FetchFCC(ctx, dir); err != nil {
			// The station lists matter; the facility table only adds dates.
			if _, serr := os.Stat(filepath.Join(dir, "fm.txt")); serr != nil {
				return nil, SourceInfo{}, err
			}
			im.logf("fcc: %v (continuing without it)", err)
		}
	}
	st, err := fccradio.LoadList4Dir(dir, im.Log)
	if err != nil {
		return nil, SourceInfo{}, err
	}
	if fh, err := os.Open(filepath.Join(dir, "facility.dat")); err == nil {
		if h, err := fccradio.ParseFacility(fh); err == nil {
			im.logf("  facility: %d records, %d stations dated", h.Len(), h.Apply(st))
		}
		fh.Close()
	}
	fetched := modTime(filepath.Join(dir, "fm.txt"))
	out := make([]Signal, 0, len(st))
	for _, s := range st {
		out = append(out, fccSignal(s, fetched))
	}
	return out, SourceInfo{Fetched: fetched, Terms: "FCC public record (US federal, public domain)"}, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefF(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func fccSignal(s fccradio.Station, fetched time.Time) Signal {
	sig := Signal{
		Callsign: s.Call, Name: s.Call, City: deref(s.City), State: deref(s.State), Country: deref(s.Country),
		ERPkW: derefF(s.ERPkW), HAATm: derefF(s.HAATm), Status: deref(s.Status),
		Source: SrcFCC, Updated: fetched,
	}
	if s.Lat != nil && s.Lon != nil {
		sig.Lat, sig.Lon, sig.HasLoc = *s.Lat, *s.Lon, true
	}
	notes := []string{map[string]string{"FM": "FM full power", "FX": "FM translator", "FL": "LPFM", "AM": "AM"}[s.Service]}
	if s.Class != nil {
		notes = append(notes, "class "+*s.Class)
	}
	if s.Licensee != nil {
		notes = append(notes, *s.Licensee)
	}
	if s.CallsignSince != nil {
		notes = append(notes, "call since "+*s.CallsignSince)
	}
	sig.Notes = strings.Join(notes, "; ")
	if s.Service == "AM" {
		sig.FreqHz, sig.Mode, sig.BandwidthHz, sig.Category = int64(s.KHz)*1000, "AM", 10_000, CatBroadcastAM
	} else {
		sig.FreqHz, sig.Mode, sig.BandwidthHz, sig.Category = int64(s.KHz)*1000, "WFM", 200_000, CatBroadcastFM
	}
	id := ""
	if s.FacilityID != nil {
		id = strconv.Itoa(*s.FacilityID)
	}
	sig.SourceID = s.Service + ":" + s.Call + ":" + strconv.Itoa(s.KHz) + ":" + id
	sig.ID = SrcFCC + ":" + sig.SourceID
	return sig
}

// ---------------------------------------------------------------- NOAA Weather Radio

// NWR imports NOAA Weather Radio transmitters from NWS's station list data.
func (im Importer) NWR(ctx context.Context) ([]Signal, SourceInfo, error) {
	path := filepath.Join(im.CacheDir, "nwr", "ccl-data.js")
	if err := im.get(ctx, fccradio.NWRURL, path, nil); err != nil {
		return nil, SourceInfo{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, SourceInfo{}, err
	}
	list, _, err := fccradio.ParseNWR(b)
	if err != nil {
		return nil, SourceInfo{}, err
	}
	fetched := modTime(path)
	out := make([]Signal, 0, len(list))
	for _, n := range list {
		if n.MHz == nil {
			continue
		}
		s := Signal{
			FreqHz: int64(*n.MHz*1000+0.5) * 1000, BandwidthHz: 12_500, Mode: "NFM", Category: CatNWR,
			Callsign: n.Call, Name: strings.TrimSpace("NOAA Weather Radio " + n.Site),
			City: n.City, State: n.State, Country: "US", Lat: n.Lat, Lon: n.Lon, HasLoc: true,
			Status: n.Status, Source: SrcNWR, SourceID: n.Call, Updated: fetched,
		}
		var notes []string
		if n.WX != "" {
			notes = append(notes, n.WX)
		}
		if n.Watts != nil {
			s.ERPkW = float64(*n.Watts) / 1000
			notes = append(notes, strconv.Itoa(*n.Watts)+" W")
		}
		if n.WFO != "" {
			notes = append(notes, "WFO "+n.WFO)
		}
		s.Notes = strings.Join(notes, "; ")
		s.ID = SrcNWR + ":" + n.Call
		out = append(out, s)
	}
	return out, SourceInfo{Fetched: fetched, Terms: "NWS public record (US federal, public domain)"}, nil
}

// ---------------------------------------------------------------- SatNOGS

const satnogsBase = "https://db.satnogs.org/api/"

type satnogsTx struct {
	UUID         string   `json:"uuid"`
	Description  string   `json:"description"`
	Alive        bool     `json:"alive"`
	Type         string   `json:"type"`
	DownlinkLow  *int64   `json:"downlink_low"`
	DownlinkHigh *int64   `json:"downlink_high"`
	UplinkLow    *int64   `json:"uplink_low"`
	Mode         string   `json:"mode"`
	Baud         *float64 `json:"baud"`
	NORAD        *int     `json:"norad_cat_id"`
	Status       string   `json:"status"`
	Service      string   `json:"service"`
	SatID        string   `json:"sat_id"`
	Updated      string   `json:"updated"`
	Invert       bool     `json:"invert"`
}

type satnogsSat struct {
	SatID  string `json:"sat_id"`
	NORAD  *int   `json:"norad_cat_id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// SatNOGS imports active satellite downlinks from the SatNOGS DB
// (CC BY-SA 4.0; credit "SatNOGS DB").
func (im Importer) SatNOGS(ctx context.Context) ([]Signal, SourceInfo, error) {
	dir := filepath.Join(im.CacheDir, "satnogs")
	txPath, satPath := filepath.Join(dir, "transmitters.json"), filepath.Join(dir, "satellites.json")
	if err := im.get(ctx, satnogsBase+"transmitters/?format=json", txPath, nil); err != nil {
		return nil, SourceInfo{}, err
	}
	if err := im.get(ctx, satnogsBase+"satellites/?format=json", satPath, nil); err != nil {
		return nil, SourceInfo{}, err
	}
	var txs []satnogsTx
	var sats []satnogsSat
	if err := readJSON(txPath, &txs); err != nil {
		return nil, SourceInfo{}, err
	}
	if err := readJSON(satPath, &sats); err != nil {
		return nil, SourceInfo{}, err
	}
	names := map[string]satnogsSat{}
	for _, s := range sats {
		names[s.SatID] = s
	}
	fetched := modTime(txPath)
	var out []Signal
	for _, t := range txs {
		if !t.Alive || t.Status != "active" || t.DownlinkLow == nil || *t.DownlinkLow <= 0 {
			continue
		}
		sat := names[t.SatID]
		if sat.Status != "" && sat.Status != "alive" {
			continue
		}
		s := Signal{
			FreqHz: *t.DownlinkLow, Mode: satMode(t.Mode), Category: CatSatellite,
			Name: strings.TrimSpace(sat.Name + " " + t.Description), Status: t.Status,
			Source: SrcSatNOGS, SourceID: t.UUID, ID: SrcSatNOGS + ":" + t.UUID, Updated: fetched,
		}
		if s.Mode == "DIGITAL" {
			s.Digital = t.Mode
		}
		if t.NORAD != nil {
			s.NORAD = *t.NORAD
		} else if sat.NORAD != nil {
			s.NORAD = *sat.NORAD
		}
		if t.DownlinkHigh != nil && *t.DownlinkHigh > *t.DownlinkLow {
			s.BandwidthHz = int(*t.DownlinkHigh - *t.DownlinkLow)
			s.Notes = fmt.Sprintf("transponder %.4f–%.4f MHz", float64(*t.DownlinkLow)/1e6, float64(*t.DownlinkHigh)/1e6)
		}
		if t.Baud != nil && *t.Baud > 0 {
			s.Notes = strings.Trim(s.Notes+"; "+strconv.FormatFloat(*t.Baud, 'f', -1, 64)+" Bd", "; ")
		}
		s.Notes = strings.Trim(s.Notes+"; "+t.Service+" "+t.Type, "; ")
		out = append(out, s)
	}
	return out, SourceInfo{Fetched: fetched, Terms: "SatNOGS DB, CC BY-SA 4.0 (credit SatNOGS DB)"}, nil
}

func satMode(m string) string {
	switch strings.ToUpper(strings.TrimSpace(m)) {
	case "FM", "NFM", "FMN":
		return "NFM"
	case "AM":
		return "AM"
	case "USB", "SSB":
		return "USB"
	case "LSB":
		return "LSB"
	case "CW":
		return "CW"
	case "APT":
		return "WFM"
	}
	return "DIGITAL"
}

// ---------------------------------------------------------------- RepeaterBook

// RepeaterBook imports amateur repeaters through RepeaterBook's export API
// (client and terms in internal/repeaters): an approved app token sent as
// X-RB-App-Token, the User-Agent registered with it (it must carry a
// contact email), US states by FIPS state_id, and a full stop on HTTP 429.
// Without a token this importer does nothing.
func (im Importer) RepeaterBook(ctx context.Context) ([]Signal, SourceInfo, error) {
	terms := repeaters.RepeaterBookInfo.Terms
	if im.RepeaterBookToken == "" {
		return nil, SourceInfo{Terms: terms}, ErrNoToken
	}
	ua := im.RepeaterBookUA
	if ua == "" {
		ua = im.UserAgent
	}
	if im.RepeaterBookCountry != "" && im.RepeaterBookCountry != "United States" {
		return nil, SourceInfo{Terms: terms}, fmt.Errorf("repeaterbook: only US states are wired (exportROW.php is not)")
	}
	rb := repeaters.RepeaterBook{Token: im.RepeaterBookToken, UserAgent: ua,
		Fetcher: repeaters.Fetcher{CacheDir: im.CacheDir, Offline: im.Offline, MaxAge: im.MaxAge, Client: im.Client, Log: im.Log}}
	var out []Signal
	var fetched time.Time
	for i, state := range im.RepeaterBookStates {
		state = strings.TrimSpace(state)
		if state == "" {
			continue
		}
		rows, f, err := rb.StateRows(ctx, state)
		if err != nil {
			return out, SourceInfo{Terms: terms}, err
		}
		if f.After(fetched) {
			fetched = f
		}
		for _, r := range rows {
			if s, ok := repeaterSignal(r, f); ok {
				out = append(out, s)
			}
		}
		if i < len(im.RepeaterBookStates)-1 {
			time.Sleep(2 * time.Second) // their limits are unpublished: be slow
		}
	}
	return out, SourceInfo{Fetched: fetched, Terms: terms}, nil
}

func str(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func repeaterSignal(r map[string]any, fetched time.Time) (Signal, bool) {
	mhz, err := strconv.ParseFloat(str(r, "Frequency"), 64)
	if err != nil || mhz <= 0 {
		return Signal{}, false
	}
	s := Signal{
		FreqHz: int64(mhz*1e6 + 0.5), Mode: "NFM", BandwidthHz: 12_500, Category: CatHamRepeater,
		Callsign: str(r, "Callsign"), City: str(r, "Nearest City"), State: str(r, "State"),
		Country: str(r, "Country"), Status: str(r, "Operational Status"), Source: SrcRepeaterBk, Updated: fetched,
	}
	s.Name = strings.TrimSpace(s.Callsign + " " + str(r, "Landmark"))
	if in, err := strconv.ParseFloat(str(r, "Input Freq"), 64); err == nil && in > 0 {
		s.OffsetHz = int64(in*1e6+0.5) - s.FreqHz
	}
	if pl := str(r, "PL"); pl != "" && pl != "CSQ" {
		s.Tone = pl
	}
	lat, e1 := strconv.ParseFloat(str(r, "Lat"), 64)
	lon, e2 := strconv.ParseFloat(str(r, "Long"), 64)
	if e1 == nil && e2 == nil && (lat != 0 || lon != 0) {
		s.Lat, s.Lon, s.HasLoc = lat, lon, true
	}
	var modes []string
	for _, k := range []string{"DMR", "D-Star", "System Fusion", "NXDN", "APCO P-25", "M17", "Tetra"} {
		if v := str(r, k); v == "Yes" || v == "1" {
			modes = append(modes, k)
		}
	}
	if str(r, "FM Analog") == "No" && len(modes) > 0 {
		s.Mode, s.Digital = "DIGITAL", strings.Join(modes, "/")
	} else if len(modes) > 0 {
		s.Notes = "also " + strings.Join(modes, "/")
	}
	s.SourceID = str(r, "State ID") + "-" + str(r, "Rptr ID")
	s.ID = SrcRepeaterBk + ":" + s.SourceID
	return s, true
}

// ---------------------------------------------------------------- helpers

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

func modTime(path string) time.Time {
	if fi, err := os.Stat(path); err == nil {
		return fi.ModTime().UTC()
	}
	return time.Time{}
}

// RunAll runs every importer, keeping the previous rows of any that fail.
func (im Importer) RunAll(ctx context.Context, db *DB) map[string]error {
	errs := map[string]error{}
	run := func(name string, f func(context.Context) ([]Signal, SourceInfo, error)) {
		rows, info, err := f(ctx)
		if err != nil {
			im.logf("%s: %v", name, err)
			errs[name] = err
			if info.Terms != "" {
				db.mu.Lock()
				si := db.sources[name]
				si.Terms = info.Terms
				db.sources[name] = si
				db.mu.Unlock()
			}
			db.SetSourceError(name, err)
			return
		}
		db.Replace(name, rows, info)
		im.logf("%s: %d signals", name, len(rows))
	}
	run(SrcPlans, func(context.Context) ([]Signal, SourceInfo, error) {
		return ChannelPlans(), SourceInfo{Fetched: time.Now().UTC(), Terms: "FCC Part 80/87/90/95/97 channel plans, compiled for SpectraNode"}, nil
	})
	run(SrcFCC, im.FCC)
	run(SrcNWR, im.NWR)
	run(SrcSatNOGS, im.SatNOGS)
	run(SrcRepeaterBk, im.RepeaterBook)
	db.mu.Lock()
	db.sources[SrcRadioRefStub] = SourceInfo{Error: "not implemented: RadioReference needs a paid premium API key", Terms: "RadioReference: commercial licence"}
	db.mu.Unlock()
	return errs
}
