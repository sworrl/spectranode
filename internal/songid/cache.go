package songid

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// Cache remembers identification results by fingerprint hash, so asking
// again about the same audio costs nothing (no CPU for a second lookup,
// no request to a service). "No match" answers are kept too, for a
// shorter time, so a repeated press during an ad does not hammer the
// service. It is a fixed-size LRU and safe for concurrent use.
type Cache struct {
	mu     sync.Mutex
	max    int
	ttl    time.Duration
	negTTL time.Duration
	ll     *list.List // front = most recent
	m      map[string]*list.Element
	now    func() time.Time
}

type cacheItem struct {
	key     string
	match   Match
	noMatch bool
	expires time.Time
}

// NewCache keeps up to max results for ttl each (no-match results for
// at most 2 minutes).
func NewCache(max int, ttl time.Duration) *Cache {
	if max < 1 {
		max = 1
	}
	return &Cache{max: max, ttl: ttl, negTTL: min(ttl, 2*time.Minute), ll: list.New(), m: map[string]*list.Element{}, now: time.Now}
}

// FingerprintKey is the cache key for a raw Chromaprint fingerprint.
func FingerprintKey(raw []uint32) string {
	h := sha256.New()
	var b [4]byte
	for _, x := range raw {
		binary.LittleEndian.PutUint32(b[:], x)
		h.Write(b[:])
	}
	return "cp:" + hex.EncodeToString(h.Sum(nil)[:16])
}

// SignatureKey is the cache key for a Shazam signature.
func SignatureKey(sig []byte) string {
	s := sha256.Sum256(sig)
	return "sz:" + hex.EncodeToString(s[:16])
}

// Get returns the cached result for key. hit is false when nothing
// usable is cached; otherwise err is nil with the match, or ErrNoMatch.
func (c *Cache) Get(key string) (m Match, hit bool, err error) {
	if c == nil {
		return Match{}, false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.m[key]
	if !found {
		return Match{}, false, nil
	}
	it := e.Value.(*cacheItem)
	if c.now().After(it.expires) {
		c.ll.Remove(e)
		delete(c.m, key)
		return Match{}, false, nil
	}
	c.ll.MoveToFront(e)
	if it.noMatch {
		return Match{}, true, ErrNoMatch
	}
	return it.match, true, nil
}

// Put stores a result. Only a match (err nil) or ErrNoMatch is stored;
// network and service errors are not, so the next try asks again.
func (c *Cache) Put(key string, m Match, err error) {
	if c == nil {
		return
	}
	no := errors.Is(err, ErrNoMatch)
	if err != nil && !no {
		return
	}
	ttl := c.ttl
	if no {
		ttl = c.negTTL
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	it := &cacheItem{key: key, match: m, noMatch: no, expires: c.now().Add(ttl)}
	if e, hit := c.m[key]; hit {
		e.Value = it
		c.ll.MoveToFront(e)
		return
	}
	c.m[key] = c.ll.PushFront(it)
	for c.ll.Len() > c.max {
		last := c.ll.Back()
		c.ll.Remove(last)
		delete(c.m, last.Value.(*cacheItem).key)
	}
}

// Len is the number of cached results, expired or not.
func (c *Cache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}
