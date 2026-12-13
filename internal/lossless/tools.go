package lossless

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// External encoders are well-known FOSS command-line tools installed (and
// pinned) in each image: flac, oxipng, cwebp/dwebp, jpegtran. Where one is
// missing the formats that need it are skipped, never faked.

var (
	toolMu   sync.Mutex
	toolPath = map[string]string{}
)

// Have reports whether tool is on PATH.
func Have(tool string) bool {
	toolMu.Lock()
	defer toolMu.Unlock()
	p, ok := toolPath[tool]
	if !ok {
		p, _ = exec.LookPath(tool)
		toolPath[tool] = p
	}
	return p != ""
}

// ErrNoTool means a needed encoder is not installed.
var ErrNoTool = errors.New("lossless: tool not installed")

// run executes tool at background priority, with stdin from in (may be
// nil) and stdout to out (may be nil, then discarded). stderr is kept for
// the error message.
func run(ctx context.Context, in io.Reader, out io.Writer, tool string, args ...string) error {
	if !Have(tool) {
		return fmt.Errorf("%w: %s", ErrNoTool, tool)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Stdin, cmd.Stdout = in, out
	var stderr bytes.Buffer
	cmd.Stderr = &limitWriter{w: &stderr, n: 4096}
	if err := cmd.Start(); err != nil {
		return err
	}
	lowerPID(cmd.Process.Pid)
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%s: %v: %s", tool, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// tmpName is a hidden sibling of dst for writing before the rename.
func tmpName(dst string) string {
	return filepath.Join(filepath.Dir(dst), ".lossless-"+filepath.Base(dst)+".tmp")
}

// IsTemp reports whether name is one of our in-progress temporary files.
func IsTemp(name string) bool {
	return strings.HasPrefix(filepath.Base(name), ".lossless-")
}

// keepTimes gives dst the modification time of src, so retention by age
// (and "newest first" lists) is unchanged by a conversion.
func keepTimes(src os.FileInfo, dst string) {
	os.Chtimes(dst, src.ModTime(), src.ModTime())
}

// syncPath flushes a finished file to disk before the original it
// replaces is deleted.
func syncPath(p string) error {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
