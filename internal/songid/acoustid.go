package songid

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// AcoustIDEndpoint is the AcoustID v2 lookup method
// (https://acoustid.org/webservice).
const AcoustIDEndpoint = "https://api.acoustid.org/v2/lookup"

// AcoustID looks fingerprints up in the AcoustID database. It does
// nothing at all unless Key holds an application key (register one at
// https://acoustid.org/new-application); with no key every call returns
// ErrNoKey without touching the network.
type AcoustID struct {
	Key      string
	Endpoint string       // default AcoustIDEndpoint
	HTTP     *http.Client // default: 15 s timeout
	MinScore float64      // results below this are ignored; default 0.5
	Cache    *Cache       // optional: answers by fingerprint hash, so a repeat costs nothing
}

// Enabled reports whether a key is configured.
func (a *AcoustID) Enabled() bool { return a != nil && strings.TrimSpace(a.Key) != "" }

// IdentifyPCM fingerprints mono 16-bit pcm at rate Hz with Chromaprint
// and looks it up.
func (a *AcoustID) IdentifyPCM(ctx context.Context, pcm []int16, rate int) (Match, error) {
	if !a.Enabled() {
		return Match{}, ErrNoKey
	}
	raw := Chromaprint(pcm, rate)
	if len(raw) == 0 {
		return Match{}, ErrTooShort
	}
	key := FingerprintKey(raw)
	if m, hit, err := a.Cache.Get(key); hit {
		return m, err
	}
	dur := int(float64(len(pcm))/float64(rate) + 0.5)
	m, err := a.Lookup(ctx, EncodeFingerprint(raw, ChromaprintAlgorithm), dur)
	a.Cache.Put(key, m, err)
	return m, err
}

// Lookup sends one fingerprint (the EncodeFingerprint string) with the
// audio duration in whole seconds, and returns the best recording.
func (a *AcoustID) Lookup(ctx context.Context, fingerprint string, durationS int) (Match, error) {
	if !a.Enabled() {
		return Match{}, ErrNoKey
	}
	ep := a.Endpoint
	if ep == "" {
		ep = AcoustIDEndpoint
	}
	hc := a.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	form := url.Values{
		"client":      {a.Key},
		"format":      {"json"},
		"duration":    {strconv.Itoa(durationS)},
		"fingerprint": {fingerprint},
		"meta":        {"recordings releasegroups compress"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, strings.NewReader(form.Encode()))
	if err != nil {
		return Match{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "SpectraNode-songid/1")
	resp, err := hc.Do(req)
	if err != nil {
		return Match{}, fmt.Errorf("songid: acoustid: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return Match{}, fmt.Errorf("songid: acoustid: %w", err)
	}
	m, perr := parseAcoustID(body, a.minScore())
	if perr != nil && resp.StatusCode/100 != 2 {
		return Match{}, fmt.Errorf("songid: acoustid: HTTP %d: %w", resp.StatusCode, perr)
	}
	return m, perr
}

func (a *AcoustID) minScore() float64 {
	if a.MinScore > 0 {
		return a.MinScore
	}
	return 0.5
}

type acoustIDResponse struct {
	Status string `json:"status"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Results []struct {
		ID         string  `json:"id"`
		Score      float64 `json:"score"`
		Recordings []struct {
			ID       string  `json:"id"`
			Title    string  `json:"title"`
			Duration float64 `json:"duration"`
			Artists  []struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				JoinPhrase string `json:"joinphrase"`
			} `json:"artists"`
			ReleaseGroups []struct {
				ID    string `json:"id"`
				Type  string `json:"type"`
				Title string `json:"title"`
			} `json:"releasegroups"`
		} `json:"recordings"`
	} `json:"results"`
}

// parseAcoustID picks the best-scoring result that carries a titled
// recording. Among that result's recordings it takes the first with a
// title and, for the album, prefers a release group of type Album.
func parseAcoustID(body []byte, minScore float64) (Match, error) {
	var r acoustIDResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return Match{}, fmt.Errorf("songid: acoustid: bad response: %w", err)
	}
	if r.Status != "ok" {
		if r.Error != nil {
			return Match{}, fmt.Errorf("songid: acoustid: error %d: %s", r.Error.Code, r.Error.Message)
		}
		return Match{}, fmt.Errorf("songid: acoustid: status %q", r.Status)
	}
	best := -1
	for i, res := range r.Results {
		if res.Score < minScore {
			continue
		}
		titled := false
		for _, rec := range res.Recordings {
			if rec.Title != "" {
				titled = true
				break
			}
		}
		if titled && (best < 0 || res.Score > r.Results[best].Score) {
			best = i
		}
	}
	if best < 0 {
		return Match{}, ErrNoMatch
	}
	res := r.Results[best]
	for _, rec := range res.Recordings {
		if rec.Title == "" {
			continue
		}
		var artist strings.Builder
		for i, ar := range rec.Artists {
			artist.WriteString(ar.Name)
			switch {
			case ar.JoinPhrase != "":
				artist.WriteString(ar.JoinPhrase)
			case i < len(rec.Artists)-1:
				artist.WriteString(", ")
			}
		}
		album := ""
		for _, rg := range rec.ReleaseGroups {
			if rg.Title == "" {
				continue
			}
			if album == "" || strings.EqualFold(rg.Type, "Album") {
				album = rg.Title
				if strings.EqualFold(rg.Type, "Album") {
					break
				}
			}
		}
		m := Match{
			Title:  rec.Title,
			Artist: strings.TrimSpace(artist.String()),
			Album:  album,
			Source: SourceAcoustID,
			MBID:   rec.ID,
			Score:  res.Score,
			At:     time.Now(),
		}
		if rec.ID != "" {
			m.URL = "https://musicbrainz.org/recording/" + rec.ID
		}
		return m, nil
	}
	return Match{}, ErrNoMatch
}
