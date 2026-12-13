package songid

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Entry is one song heard on one station, as stored in the played-songs
// log (one JSON object per line).
type Entry struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	FreqHz int64     `json:"freq_hz"`
	Call   string    `json:"call"`
	Title  string    `json:"title"`
	Artist string    `json:"artist"`
	Album  string    `json:"album"`
	Source string    `json:"source"` // SourceRTPlus, SourceRT, SourceAcoustID, SourceShazam, SourceDJ
	MBID   string    `json:"mbid"`
	URL    string    `json:"url"`
	Liked  bool      `json:"liked"`
}

// DedupeWindow is how long the same song on the same station counts as
// the same play (RadioText repeats the title every few seconds, and a
// user may press identify twice).
const DedupeWindow = 10 * time.Minute

// Log is the local played-songs log: one JSONL file per station in a
// directory the caller chooses, named after the call sign (or the
// frequency when there is none). Each station keeps its newest
// maxPerStation unliked entries; liked ones are kept until unliked, up to
// ten times that. Nothing here leaves the station. Safe for concurrent
// use.
type Log struct {
	mu   sync.Mutex
	dir  string
	max  int
	byID map[string]string   // entry id -> station key
	st   map[string][]*Entry // station key -> entries, oldest first
	now  func() time.Time
}

// OpenLog loads (or starts) the log in dir. maxPerStation <= 0 means 2000.
func OpenLog(dir string, maxPerStation int) (*Log, error) {
	if maxPerStation <= 0 {
		maxPerStation = 2000
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	l := &Log{dir: dir, max: maxPerStation, byID: map[string]string{}, st: map[string][]*Entry{}, now: time.Now}
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		key := strings.TrimSuffix(filepath.Base(f), ".jsonl")
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(nil, 1<<20)
		var list []*Entry
		dirty := len(b) > 0 && b[len(b)-1] != '\n'
		for sc.Scan() {
			var e Entry
			if json.Unmarshal(sc.Bytes(), &e) != nil || e.ID == "" {
				dirty = true // a torn last line after a crash, or junk: skip it
				continue
			}
			list = append(list, &e)
		}
		sort.SliceStable(list, func(i, j int) bool { return list[i].At.Before(list[j].At) })
		l.st[key] = list
		for _, e := range list {
			l.byID[e.ID] = key
		}
		if dirty {
			// Rewrite now, or the next appended line would join the torn one.
			if err := l.rewrite(key); err != nil {
				return nil, err
			}
		}
	}
	return l, nil
}

// stationKey names a station's file: the call sign, upper-cased, letters
// digits and dashes only, or "f" and the frequency in Hz.
func stationKey(call string, freqHz int64) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(call)) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "f" + strconv.FormatInt(freqHz, 10)
	}
	return b.String()
}

// Add records m as heard on the station (call may be empty). When the
// same song was logged on the same station within DedupeWindow it is not
// added again: the existing entry is returned with added false, after
// filling in any artist, album, MBID or URL the new match knows and it
// did not.
func (l *Log) Add(freqHz int64, call string, m Match) (e Entry, added bool, err error) {
	if strings.TrimSpace(m.Title) == "" {
		return Entry{}, false, errors.New("songid: log: empty title")
	}
	at := m.At
	if at.IsZero() {
		at = l.now()
	}
	key := stationKey(call, freqHz)
	tk, ak := songKey(m.Title, ""), songKey(m.Artist, "")

	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.st[key]
	for i := len(list) - 1; i >= 0; i-- {
		p := list[i]
		if at.Sub(p.At) > DedupeWindow {
			break
		}
		pa := songKey(p.Artist, "")
		// The same title, and the same artist unless one side does not
		// know it (RT+ often sends only the title).
		if songKey(p.Title, "") != tk || p.At.Sub(at) > DedupeWindow || pa != ak && pa != "|" && ak != "|" {
			continue
		}
		changed := false
		fill := func(dst *string, v string) {
			if *dst == "" && v != "" {
				*dst, changed = v, true
			}
		}
		fill(&p.Artist, strings.TrimSpace(m.Artist))
		fill(&p.Album, m.Album)
		fill(&p.MBID, m.MBID)
		fill(&p.URL, m.URL)
		if changed {
			err = l.rewrite(key)
		}
		return *p, false, err
	}
	n := &Entry{
		ID: newID(), At: at.UTC(), FreqHz: freqHz, Call: strings.TrimSpace(call),
		Title: strings.TrimSpace(m.Title), Artist: strings.TrimSpace(m.Artist), Album: m.Album,
		Source: m.Source, MBID: m.MBID, URL: m.URL,
	}
	l.st[key] = append(list, n)
	l.byID[n.ID] = key
	if l.trim(key) {
		err = l.rewrite(key)
	} else {
		err = l.appendLine(key, n)
	}
	return *n, true, err
}

// List returns up to limit entries for the station with this call sign
// (or, with call "", for every station), newest first. limit <= 0 means
// all of them.
func (l *Log) List(call string, limit int) []Entry {
	if strings.TrimSpace(call) == "" {
		return l.list("", limit)
	}
	return l.list(stationKey(call, 0), limit)
}

// ListFreq is List for a station without a call sign, by frequency.
func (l *Log) ListFreq(freqHz int64, limit int) []Entry {
	return l.list(stationKey("", freqHz), limit)
}

func (l *Log) list(key string, limit int) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var all []*Entry
	if key == "" {
		for _, list := range l.st {
			all = append(all, list...)
		}
	} else {
		all = append(all, l.st[key]...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].At.After(all[j].At) })
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	out := make([]Entry, len(all))
	for i, e := range all {
		out[i] = *e
	}
	return out
}

// SetLiked marks an entry liked or not and returns it.
func (l *Log) SetLiked(id string, liked bool) (Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key, ok := l.byID[id]
	if !ok {
		return Entry{}, fmt.Errorf("songid: log: no entry %q", id)
	}
	for _, e := range l.st[key] {
		if e.ID == id {
			if e.Liked == liked {
				return *e, nil
			}
			e.Liked = liked
			l.trim(key)
			return *e, l.rewrite(key)
		}
	}
	return Entry{}, fmt.Errorf("songid: log: no entry %q", id)
}

// trim drops the oldest unliked entries past the limit (and the oldest
// liked ones past ten times it). It reports whether anything was dropped.
func (l *Log) trim(key string) bool {
	list := l.st[key]
	unliked, liked := 0, 0
	for _, e := range list {
		if e.Liked {
			liked++
		} else {
			unliked++
		}
	}
	dropU, dropL := unliked-l.max, liked-10*l.max
	if dropU <= 0 && dropL <= 0 {
		return false
	}
	kept := list[:0]
	for _, e := range list {
		switch {
		case !e.Liked && dropU > 0:
			dropU--
			delete(l.byID, e.ID)
		case e.Liked && dropL > 0:
			dropL--
			delete(l.byID, e.ID)
		default:
			kept = append(kept, e)
		}
	}
	l.st[key] = kept
	return true
}

func (l *Log) path(key string) string { return filepath.Join(l.dir, key+".jsonl") }

func (l *Log) appendLine(key string, e *Entry) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.path(key), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// rewrite replaces a station's file with its current entries, via a
// temporary file and a rename so a crash never leaves half a log.
func (l *Log) rewrite(key string) error {
	var buf bytes.Buffer
	for _, e := range l.st[key] {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	tmp := l.path(key) + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, l.path(key))
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
