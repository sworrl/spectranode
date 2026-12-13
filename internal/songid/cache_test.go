package songid

import (
	"errors"
	"testing"
	"time"
)

func TestCache(t *testing.T) {
	c := NewCache(2, time.Hour)
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	if _, hit, _ := c.Get("a"); hit {
		t.Fatal("hit on empty cache")
	}
	c.Put("a", Match{Title: "A"}, nil)
	c.Put("n", Match{}, ErrNoMatch)
	c.Put("e", Match{}, errors.New("network down")) // not stored
	if m, hit, err := c.Get("a"); !hit || err != nil || m.Title != "A" {
		t.Fatal(m, hit, err)
	}
	if _, hit, err := c.Get("n"); !hit || !errors.Is(err, ErrNoMatch) {
		t.Fatal(hit, err)
	}
	if _, hit, _ := c.Get("e"); hit {
		t.Fatal("service error was cached")
	}

	// No-match answers expire after 2 minutes, matches after the TTL.
	now = now.Add(3 * time.Minute)
	if _, hit, _ := c.Get("n"); hit {
		t.Fatal("no-match outlived 2 minutes")
	}
	if _, hit, _ := c.Get("a"); !hit {
		t.Fatal("match expired early")
	}
	now = now.Add(time.Hour)
	if _, hit, _ := c.Get("a"); hit {
		t.Fatal("match outlived the TTL")
	}

	// LRU: the least recently used goes first.
	c.Put("x", Match{Title: "X"}, nil)
	c.Put("y", Match{Title: "Y"}, nil)
	c.Get("x")
	c.Put("z", Match{Title: "Z"}, nil)
	if _, hit, _ := c.Get("y"); hit {
		t.Fatal("y should have been evicted")
	}
	if _, hit, _ := c.Get("x"); !hit || c.Len() != 2 {
		t.Fatal("x evicted or wrong size")
	}

	var nilCache *Cache
	nilCache.Put("a", Match{}, nil)
	if _, hit, _ := nilCache.Get("a"); hit || nilCache.Len() != 0 {
		t.Fatal("nil cache")
	}
}

func TestCacheKeys(t *testing.T) {
	a := FingerprintKey([]uint32{1, 2, 3})
	if a != FingerprintKey([]uint32{1, 2, 3}) || a == FingerprintKey([]uint32{1, 2, 4}) {
		t.Fatal("fingerprint key")
	}
	if SignatureKey([]byte{1}) == SignatureKey([]byte{2}) || a[:3] != "cp:" || SignatureKey(nil)[:3] != "sz:" {
		t.Fatal("signature key")
	}
}
