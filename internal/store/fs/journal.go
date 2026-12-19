package fs

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// JournalEntry is one saved version of a file an agent wrote (§9.6).
type JournalEntry struct {
	Path    string    `json:"path"`
	Kind    string    `json:"kind"` // original | good
	Session string    `json:"session"`
	At      time.Time `json:"at"`
	Size    int64     `json:"size"`
	Blob    string    `json:"blob"` // file name inside the entry dir
}

// Journal stores file versions under journal/<sha256 of path>/.
type Journal struct {
	Dir string
	// MaxFileBytes: larger files are skipped.
	MaxFileBytes int64
	Clone        func(src, dst string) error
}

func (j Journal) dirFor(p string) string { return filepath.Join(j.Dir, HashBytes([]byte(p))[:32]) }

// Record saves a version of p. kind "original" is saved only once per session.
func (j Journal) Record(p, kind, session string, now time.Time) error {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return nil // nothing to save (new file, or not a regular file)
	}
	if j.MaxFileBytes > 0 && st.Size() > j.MaxFileBytes {
		return nil
	}
	d := j.dirFor(p)
	if err := os.MkdirAll(d, DirPerm); err != nil {
		return err
	}
	if kind == "original" {
		marker := filepath.Join(d, "orig-"+safeName(session))
		f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, FilePerm) // #nosec G304
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return nil
			}
			return err
		}
		_ = f.Close()
	}
	blob := strconv.FormatInt(now.UnixNano(), 10) + "-" + kind
	if err := j.Clone(p, filepath.Join(d, blob)); err != nil {
		if kind == "original" {
			// let a later PreToolUse of this session try again
			_ = os.Remove(filepath.Join(d, "orig-"+safeName(session)))
		}
		return err
	}
	_ = os.Chmod(filepath.Join(d, blob), FilePerm)
	e := JournalEntry{Path: p, Kind: kind, Session: session, At: now, Size: st.Size(), Blob: blob}
	b, _ := json.Marshal(e)
	f, err := os.OpenFile(filepath.Join(d, "index.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, FilePerm) // #nosec G304
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func safeName(s string) string {
	if s == "" {
		return "none"
	}
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '.' || r == '\\' {
			return '_'
		}
		return r
	}, s)
}

// Entries returns all versions of every journaled file, oldest first, grouped by path.
func (j Journal) Entries() (map[string][]JournalEntry, error) {
	out := map[string][]JournalEntry{}
	dirs, err := os.ReadDir(j.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		es := j.readIndex(filepath.Join(j.Dir, d.Name()))
		for _, e := range es {
			out[e.Path] = append(out[e.Path], e)
		}
	}
	for k := range out {
		sort.Slice(out[k], func(a, b int) bool { return out[k][a].At.Before(out[k][b].At) })
	}
	return out, nil
}

func (j Journal) readIndex(d string) []JournalEntry {
	f, err := os.Open(filepath.Join(d, "index.jsonl")) // #nosec G304
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []JournalEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e JournalEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			if _, err := os.Stat(filepath.Join(d, e.Blob)); err == nil {
				out = append(out, e)
			}
		}
	}
	return out
}

// BlobPath returns where a version's content lives.
func (j Journal) BlobPath(e JournalEntry) string { return filepath.Join(j.dirFor(e.Path), e.Blob) }

// Prune deletes versions older than maxAge and then the oldest versions until the journal is
// under maxBytes. Returns the number of versions deleted.
func (j Journal) Prune(now time.Time, maxAge time.Duration, maxBytes int64) int {
	all, err := j.Entries()
	if err != nil {
		return 0
	}
	type ent struct {
		e JournalEntry
		p string
	}
	var list []ent
	var total int64
	for _, es := range all {
		for _, e := range es {
			list = append(list, ent{e, j.BlobPath(e)})
			total += e.Size
		}
	}
	sort.Slice(list, func(a, b int) bool { return list[a].e.At.Before(list[b].e.At) })
	n := 0
	for _, x := range list {
		if (maxAge > 0 && now.Sub(x.e.At) > maxAge) || (maxBytes > 0 && total > maxBytes) {
			if os.Remove(x.p) == nil {
				n++
				total -= x.e.Size
			}
		}
	}
	// drop empty dirs
	dirs, _ := os.ReadDir(j.Dir)
	for _, d := range dirs {
		dp := filepath.Join(j.Dir, d.Name())
		if len(j.readIndex(dp)) == 0 {
			_ = os.RemoveAll(dp)
		}
	}
	return n
}
