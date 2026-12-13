package lossless

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// Journal remembers which files a migrator has already handled, by path,
// size and mtime, so an in-place optimization (or a "can't be made
// smaller" verdict) is not redone after a restart. It is an append-only
// text file, compacted when it is mostly stale lines.
type Journal struct {
	mu    sync.Mutex
	path  string
	seen  map[string]stamp
	lines int
}

type stamp struct {
	size, mtime int64
}

// OpenJournal loads (or starts) the journal at path.
func OpenJournal(path string) *Journal {
	j := &Journal{path: path, seen: map[string]stamp{}}
	f, err := os.Open(path)
	if err != nil {
		return j
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() {
		// size mtime-ns path
		parts := strings.SplitN(sc.Text(), " ", 3)
		if len(parts) != 3 {
			continue
		}
		sz, e1 := strconv.ParseInt(parts[0], 10, 64)
		mt, e2 := strconv.ParseInt(parts[1], 10, 64)
		if e1 == nil && e2 == nil {
			j.seen[parts[2]] = stamp{sz, mt}
			j.lines++
		}
	}
	return j
}

// Done reports whether path is unchanged since it was recorded.
func (j *Journal) Done(path string, fi os.FileInfo) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	s, ok := j.seen[path]
	return ok && s.size == fi.Size() && s.mtime == fi.ModTime().UnixNano()
}

// Mark records path in its current state.
func (j *Journal) Mark(path string) {
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.seen[path] = stamp{fi.Size(), fi.ModTime().UnixNano()}
	j.lines++
	if j.lines > 2*len(j.seen)+1000 {
		j.compactLocked()
		return
	}
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "%d %d %s\n", fi.Size(), fi.ModTime().UnixNano(), path)
	f.Close()
}

// Len is the number of files recorded.
func (j *Journal) Len() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.seen)
}

func (j *Journal) compactLocked() {
	tmp := j.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return
	}
	bw := bufio.NewWriter(f)
	n := 0
	for p, s := range j.seen {
		if _, err := os.Stat(p); err != nil {
			delete(j.seen, p)
			continue
		}
		fmt.Fprintf(bw, "%d %d %s\n", s.size, s.mtime, p)
		n++
	}
	if bw.Flush() == nil && f.Close() == nil {
		if os.Rename(tmp, j.path) == nil {
			j.lines = n
		}
		return
	}
	os.Remove(tmp)
}
