package songid

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// ShazamEndpoint is the recognition URL Shazam's Android client uses
// (as in SongRec and the HioneOS radio this is ported from). Two random
// UUIDs complete the path.
const ShazamEndpoint = "https://amp.shazam.com/discovery/v5/en/US/android/-/tag/"

const shazamQuery = "?sync=true&webv3=true&sampling=true&connected=&shazamapiversion=v3&sharehub=true&video=v3"

// ShazamClient sends signatures to Shazam. The zero value is ready to use.
type ShazamClient struct {
	Endpoint string       // default ShazamEndpoint
	HTTP     *http.Client // default: 20 s timeout
	Timezone string       // IANA zone sent with the request; default from TZ or the system
	Cache    *Cache       // optional: answers by signature hash, so a repeat costs nothing
}

// Shazam identifies 16 kHz mono pcm with Shazam's recognition service.
//
// This is an unofficial third-party service with no public API contract:
// it is what Shazam's own apps call, and it may change or refuse without
// notice. Only the spectral-peak fingerprint is sent, never the audio. It
// needs the network. Call it only when the user asks (a button press),
// never automatically.
//
// It returns ErrNoMatch when the service answered but did not know the
// audio, ErrTooShort for under 3 s of audio, and any other error when the
// service could not be reached or answered something unexpected.
func Shazam(ctx context.Context, pcm16k []int16) (Match, error) {
	var c ShazamClient
	return c.Identify(ctx, pcm16k)
}

// Identify is Shazam with this client's settings.
func (c *ShazamClient) Identify(ctx context.Context, pcm16k []int16) (Match, error) {
	if len(pcm16k) < 3*ShazamRate {
		return Match{}, ErrTooShort
	}
	return c.IdentifySignature(ctx, Signature(pcm16k), len(pcm16k))
}

// IdentifySignature sends an already computed signature of samples
// samples (so a caller can cache by the signature before sending).
func (c *ShazamClient) IdentifySignature(ctx context.Context, sig []byte, samples int) (Match, error) {
	key := SignatureKey(sig)
	if m, hit, err := c.Cache.Get(key); hit {
		return m, err
	}
	m, err := c.send(ctx, sig, samples)
	c.Cache.Put(key, m, err)
	return m, err
}

func (c *ShazamClient) send(ctx context.Context, sig []byte, samples int) (Match, error) {
	ep := c.Endpoint
	if ep == "" {
		ep = ShazamEndpoint
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	tz := c.Timezone
	if tz == "" {
		tz = localZone()
	}
	u := ep + strings.ToUpper(uuid4()) + "/" + uuid4() + shazamQuery
	body := map[string]any{
		"timezone": tz,
		"signature": map[string]any{
			"uri":      "data:audio/vnd.shazam.sig;base64," + base64.StdEncoding.EncodeToString(sig),
			"samplems": int64(samples) * 1000 / ShazamRate,
		},
		"timestamp":   time.Now().UnixMilli(),
		"context":     map[string]any{},
		"geolocation": map[string]any{},
	}
	b, err := json.Marshal(body)
	if err != nil {
		return Match{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return Match{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Language", "en_US")
	req.Header.Set("User-Agent", "Dalvik/2.1.0 (Linux; U; Android 14)")
	resp, err := hc.Do(req)
	if err != nil {
		return Match{}, fmt.Errorf("songid: shazam: %w", err)
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return Match{}, fmt.Errorf("songid: shazam: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return Match{}, fmt.Errorf("songid: shazam: HTTP %d", resp.StatusCode)
	}
	return parseShazam(rb)
}

type shazamResponse struct {
	Matches []json.RawMessage `json:"matches"`
	Track   *struct {
		Key      string `json:"key"`
		Title    string `json:"title"`
		Subtitle string `json:"subtitle"`
		URL      string `json:"url"`
		Images   struct {
			CoverArt   string `json:"coverart"`
			CoverArtHQ string `json:"coverarthq"`
		} `json:"images"`
		Sections []struct {
			Metadata []struct {
				Title string `json:"title"`
				Text  string `json:"text"`
			} `json:"metadata"`
		} `json:"sections"`
	} `json:"track"`
}

func parseShazam(b []byte) (Match, error) {
	var r shazamResponse
	if err := json.Unmarshal(b, &r); err != nil {
		return Match{}, fmt.Errorf("songid: shazam: bad response: %w", err)
	}
	if r.Track == nil || r.Track.Title == "" {
		return Match{}, ErrNoMatch
	}
	t := r.Track
	m := Match{
		Title:    t.Title,
		Artist:   t.Subtitle,
		Source:   SourceShazam,
		URL:      t.URL,
		CoverURL: t.Images.CoverArtHQ,
		At:       time.Now(),
	}
	if m.CoverURL == "" {
		m.CoverURL = t.Images.CoverArt
	}
	for _, s := range t.Sections {
		for _, md := range s.Metadata {
			if strings.EqualFold(md.Title, "Album") && md.Text != "" {
				m.Album = md.Text
			}
		}
	}
	return m, nil
}

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// localZone names the local time zone the way an Android client would
// (an IANA name), falling back to UTC.
func localZone() string {
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" && !strings.HasPrefix(tz, "/") {
		return tz
	}
	if n := time.Local.String(); n != "" && n != "Local" {
		return n
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	if p, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.Index(p, "zoneinfo/"); i >= 0 {
			return p[i+len("zoneinfo/"):]
		}
	}
	return "Etc/UTC"
}
