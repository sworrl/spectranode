package hamdb

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
)

// Where the source files live. data.fcc.gov serves the ULS files (the
// www.fcc.gov pages that link them sit behind a bot wall; these do not).
const (
	WeeklyURL = "https://data.fcc.gov/download/pub/uls/complete/l_amat.zip"
	DailyURL  = "https://data.fcc.gov/download/pub/uls/daily/l_am_%s.zip"
	ZCTAURL   = "https://www2.census.gov/geo/docs/maps-data/data/gazetteer/2025_Gazetteer/2025_Gaz_zcta_national.zip"
)

var days = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Fetcher downloads the raw files into Dir and builds the database.
type Fetcher struct {
	Dir       string
	UserAgent string
	Client    *http.Client
	Offline   bool          // use what is on disk
	MaxAge    time.Duration // refetch the weekly dump when older (default 7 days); dailies after 12 h
	NoDailies bool
	Log       func(string, ...any)
}

func (f Fetcher) logf(s string, a ...any) {
	if f.Log != nil {
		f.Log(s, a...)
	}
}

func (f Fetcher) get(ctx context.Context, url, dst string, maxAge time.Duration) error {
	if fi, err := os.Stat(dst); err == nil && fi.Size() > 0 && (f.Offline || time.Since(fi.ModTime()) < maxAge) {
		return nil
	}
	if f.Offline {
		return fmt.Errorf("%s: not downloaded and offline", filepath.Base(dst))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", f.UserAgent)
	c := f.Client
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Minute}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, resp.Body)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && resp.ContentLength > 0 && n != resp.ContentLength {
		err = fmt.Errorf("%s: short read %d of %d bytes", url, n, resp.ContentLength)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	f.logf("hamdb: downloaded %s (%.1f MB)", filepath.Base(dst), float64(n)/1e6)
	return os.Rename(tmp, dst)
}

// Run downloads (as needed) and imports, returning a ready database.
func (f Fetcher) Run(ctx context.Context, o ImportOptions) (*DB, error) {
	maxAge := f.MaxAge
	if maxAge <= 0 {
		maxAge = 7 * 24 * time.Hour
	}
	raw := filepath.Join(f.Dir, "raw")
	weekly := filepath.Join(raw, "l_amat.zip")
	if err := f.get(ctx, WeeklyURL, weekly, maxAge); err != nil {
		return nil, err
	}
	zctaPath := filepath.Join(raw, filepath.Base(ZCTAURL))
	if err := f.get(ctx, ZCTAURL, zctaPath, 365*24*time.Hour); err != nil {
		return nil, err
	}
	var dailies []string
	if !f.NoDailies {
		for _, d := range days {
			p := filepath.Join(raw, "l_am_"+d+".zip")
			if err := f.get(ctx, fmt.Sprintf(DailyURL, d), p, 12*time.Hour); err != nil {
				f.logf("hamdb: daily %s: %v", d, err)
				continue
			}
			dailies = append(dailies, p)
		}
	}
	zcta, err := LoadZCTA(zctaPath)
	if err != nil {
		return nil, err
	}
	if o.Log == nil {
		o.Log = f.Log
	}
	recs, infos, err := Import(weekly, dailies, zcta, o)
	if err != nil {
		return nil, err
	}
	for i := range infos {
		infos[i].File = strings.TrimPrefix(infos[i].File, raw+string(filepath.Separator))
	}
	db := Build(recs, Meta{Built: time.Now().UTC(), Dumps: infos, ZCTAFile: filepath.Base(zctaPath), ZCTAs: len(zcta), Inactive: o.IncludeInactive})
	debug.FreeOSMemory() // the import's working set is ~4× the result
	m := db.Meta()
	f.logf("hamdb: %d licences, %d placed at a ZIP point", m.Records, m.WithLoc)
	return db, nil
}

// SnapshotPath is where Run's result is saved under Dir.
func (f Fetcher) SnapshotPath() string { return filepath.Join(f.Dir, "hamdb.gob.zst") }
