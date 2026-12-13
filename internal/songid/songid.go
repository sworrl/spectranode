// Package songid answers "what song is this?" for the FM receiver, from
// the cheapest and most private source to the least:
//
//  1. RDS. Many stations send the title in RadioText Plus (RT+) tags, or
//     as plain RadioText such as "Artist - Title". FromRadioText turns that
//     into a Match and refuses slogans, phone numbers and web addresses.
//     Nothing leaves the station.
//
//  2. AcoustID. Chromaprint computes the open fingerprint AcoustID indexes
//     (a pure Go port of chromaprint's default algorithm, bit-compatible
//     with fpcalc on 11025 Hz input). AcoustID (acoustid.org) is an open
//     fingerprint database linked to MusicBrainz; it needs an application
//     key, and this package never calls it without one. It is built for
//     whole-track fingerprints, so a 12 s radio snippet matches only
//     sometimes.
//
//  3. Shazam. Only when the user asks. Signature computes the spectral-peak
//     signature Shazam's own clients send (the format documented by the
//     SongRec and shazamio projects) and Shazam sends it to
//     amp.shazam.com. That is an unofficial third-party service with no
//     public API contract: it can change or refuse without notice. Only the
//     fingerprint is sent, never the audio, and it needs the network.
//
// Around those: Ring keeps the last 12 s of demodulated audio at 16 kHz
// (cleared on retune so a match is never of the previous station), Cache
// remembers answers by fingerprint hash so a repeated request costs
// nothing, and Log keeps a local played-songs list per station with likes.
package songid

import (
	"errors"
	"strings"
	"time"
	"unicode"
)

// Where a Match came from, as stored in the played-songs log.
const (
	SourceRTPlus   = "rt+"      // RDS RadioText Plus title/artist tags
	SourceRT       = "rt"       // parsed from plain RadioText
	SourceAcoustID = "acoustid" // AcoustID lookup of a Chromaprint fingerprint
	SourceShazam   = "shazam"   // the unofficial Shazam recognition service
	SourceDJ       = "dj"       // typed in by a person
)

// Match is one identified song.
type Match struct {
	Title    string    `json:"title"`
	Artist   string    `json:"artist,omitempty"`
	Album    string    `json:"album,omitempty"`
	Source   string    `json:"source"`
	MBID     string    `json:"mbid,omitempty"`  // MusicBrainz recording ID (AcoustID)
	URL      string    `json:"url,omitempty"`   // a page for the track (Shazam, MusicBrainz)
	CoverURL string    `json:"cover,omitempty"` // cover art, when the service gives one
	Score    float64   `json:"score,omitempty"` // 0..1 match confidence, when the service gives one
	At       time.Time `json:"at"`
}

// Same reports whether two matches name the same song, ignoring case,
// punctuation and spacing.
func (m Match) Same(o Match) bool {
	return songKey(m.Title, m.Artist) == songKey(o.Title, o.Artist)
}

var (
	// ErrNoMatch means the service answered and did not know the audio.
	// Talk, ads and station IDs never match.
	ErrNoMatch = errors.New("songid: no match")
	// ErrNoKey means AcoustID was asked for without an application key.
	ErrNoKey = errors.New("songid: no AcoustID key configured")
	// ErrTooShort means there was not enough audio to fingerprint.
	ErrTooShort = errors.New("songid: not enough audio")
)

// songKey folds a title and artist to letters and digits, so "AC/DC" and
// "ac dc" compare equal.
func songKey(title, artist string) string {
	var b strings.Builder
	fold := func(s string) {
		for _, r := range strings.ToLower(s) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			}
		}
	}
	fold(title)
	b.WriteByte('|')
	fold(artist)
	return b.String()
}
