// Package log sets up slog: JSON lines, warn+ by default, rotated at 5 MB × 3 (§8.3).
package log

import (
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync"
)

// MaxBytes and Keep control rotation.
const (
	MaxBytes = 5 << 20
	Keep     = 3
)

// Rotating is an io.Writer that rotates path → path.1 → … → path.Keep.
type Rotating struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
}

// NewRotating opens (appends to) path.
func NewRotating(path string) *Rotating { return &Rotating{path: path} }

func (r *Rotating) open() error {
	f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) // #nosec G304 -- log path
	if err != nil {
		return err
	}
	st, _ := f.Stat()
	r.f, r.size = f, 0
	if st != nil {
		r.size = st.Size()
	}
	return nil
}

// Write appends p, rotating first if the file would exceed MaxBytes.
func (r *Rotating) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	if r.size+int64(len(p)) > MaxBytes {
		_ = r.f.Close()
		for i := Keep - 1; i >= 1; i-- {
			_ = os.Rename(r.path+"."+strconv.Itoa(i), r.path+"."+strconv.Itoa(i+1))
		}
		_ = os.Rename(r.path, r.path+".1")
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// New returns a JSON slog logger writing to path (or w if non-nil) at the given level.
func New(path string, w io.Writer, level slog.Level) *slog.Logger {
	if w == nil {
		w = NewRotating(path)
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}))
}

// Level reads LAZARUS_LOG (debug|info|warn|error); default warn.
func Level() slog.Level {
	switch os.Getenv("LAZARUS_LOG") {
	case "debug":
		return slog.LevelDebug
	case "info":
		return slog.LevelInfo
	case "error":
		return slog.LevelError
	}
	return slog.LevelWarn
}
