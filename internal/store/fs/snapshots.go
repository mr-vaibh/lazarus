package fs

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Manifest is the small file snapshots/<id>.json. The sections themselves are gzipped,
// content-addressed blobs in snapshots/blobs, so an unchanged section is never written twice.
type Manifest struct {
	SchemaVersion   int               `json:"schema_version"`
	ID              string            `json:"id"`
	BootID          string            `json:"boot_id"`
	CreatedAt       string            `json:"created_at"`
	TerminalRunning bool              `json:"terminal_running"`
	RestoredInBoot  *string           `json:"restored_in_boot"`
	Host            string            `json:"host,omitempty"`
	Sections        map[string]string `json:"sections"` // section name → blob hash
	Warnings        []string          `json:"warnings,omitempty"`
}

// Store is the snapshot ring buffer.
type Store struct {
	L Layout
	// Keep is how many snapshots to keep (plus the pending one, which is never pruned).
	Keep int
}

// Section names.
const (
	SecTerminal = "terminal"
	SecPanes    = "panes"
	SecShells   = "shells"
	SecPrograms = "programs"
	SecTmuxPfx  = "tmux/"
)

// splitSections turns a snapshot into named section documents.
func splitSections(s *model.Snapshot) (map[string]any, error) {
	out := map[string]any{}
	if s.Terminal != nil {
		out[SecTerminal] = s.Terminal
	}
	for i := range s.Mux {
		out[SecTmuxPfx+s.Mux[i].Socket] = &s.Mux[i]
	}
	if len(s.Panes) > 0 {
		out[SecPanes] = s.Panes
	}
	if len(s.Shells) > 0 {
		out[SecShells] = s.Shells
	}
	if len(s.Programs) > 0 {
		out[SecPrograms] = s.Programs
	}
	return out, nil
}

// HashBytes returns the hex sha256 of b.
func HashBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// PutBlob stores data gzipped under its content hash; it is a no-op if the blob exists.
// Returns the hash and whether bytes were written.
func PutBlob(dir string, data []byte) (string, bool, error) {
	h := HashBytes(data)
	p := filepath.Join(dir, h[:2], h)
	if _, err := os.Stat(p); err == nil {
		return h, false, nil
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	_, _ = zw.Write(data)
	if err := zw.Close(); err != nil {
		return "", false, err
	}
	if err := WriteAtomic(p, buf.Bytes()); err != nil {
		return "", false, err
	}
	return h, true, nil
}

// GetBlob reads and verifies a blob.
func GetBlob(dir, h string) ([]byte, error) {
	if len(h) < 3 || strings.ContainsAny(h, "/.") {
		return nil, fmt.Errorf("bad blob id %q", h)
	}
	raw, err := os.ReadFile(filepath.Join(dir, h[:2], h)) // #nosec G304 -- hash-named file in state dir
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", h, err)
	}
	data, err := io.ReadAll(io.LimitReader(zr, 512<<20))
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", h, err)
	}
	if HashBytes(data) != h {
		return nil, fmt.Errorf("blob %s: checksum mismatch", h)
	}
	return data, nil
}

// SaveResult reports what a Save wrote.
type SaveResult struct {
	Manifest     Manifest
	BytesWritten int
	Unchanged    bool // every section and the header were identical to the previous snapshot
}

// Save writes a snapshot. If prev is non-nil and every section hash and header field equal it,
// nothing is written (Unchanged).
func (st *Store) Save(s *model.Snapshot, prev *Manifest) (SaveResult, error) {
	secs, err := splitSections(s)
	if err != nil {
		return SaveResult{}, err
	}
	m := Manifest{
		SchemaVersion: model.SchemaVersion, ID: s.ID, BootID: s.BootID,
		CreatedAt: s.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"), TerminalRunning: s.TerminalRunning,
		RestoredInBoot: s.RestoredInBoot, Host: s.Host, Sections: map[string]string{}, Warnings: s.Warnings,
	}
	written := 0
	for name, doc := range secs {
		b, err := json.Marshal(doc)
		if err != nil {
			return SaveResult{}, fmt.Errorf("marshal %s: %w", name, err)
		}
		h, wrote, err := PutBlob(st.L.BlobsDir(), b)
		if err != nil {
			return SaveResult{}, fmt.Errorf("write section %s: %w", name, err)
		}
		if wrote {
			written += len(b)
		}
		m.Sections[name] = h
	}
	if prev != nil && prev.BootID == m.BootID && prev.TerminalRunning == m.TerminalRunning && equalMaps(prev.Sections, m.Sections) {
		return SaveResult{Manifest: *prev, Unchanged: true}, nil
	}
	b, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return SaveResult{}, err
	}
	if err := WriteAtomic(filepath.Join(st.L.SnapshotsDir(), m.ID+".json"), b); err != nil {
		return SaveResult{}, err
	}
	written += len(b)
	if err := WriteAtomic(st.L.LatestFile(), []byte(m.ID+"\n")); err != nil {
		return SaveResult{}, err
	}
	return SaveResult{Manifest: m, BytesWritten: written}, nil
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// List returns every readable manifest, oldest first. Unreadable manifests are skipped.
func (st *Store) List() ([]Manifest, error) {
	ents, err := os.ReadDir(st.L.SnapshotsDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Manifest
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".json") || strings.HasPrefix(n, ".") {
			continue
		}
		m, err := st.ReadManifest(strings.TrimSuffix(n, ".json"))
		if err != nil {
			continue
		}
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ReadManifest reads one manifest.
func (st *Store) ReadManifest(id string) (*Manifest, error) {
	if strings.ContainsAny(id, "/\\") || id == "" {
		return nil, fmt.Errorf("bad snapshot id %q", id)
	}
	raw, err := os.ReadFile(filepath.Join(st.L.SnapshotsDir(), id+".json")) // #nosec G304 -- validated id
	if err != nil {
		return nil, err
	}
	up, err := model.Upgrade(raw)
	if err != nil {
		return nil, fmt.Errorf("snapshot %s: %w", id, err)
	}
	var m Manifest
	if err := json.Unmarshal(up, &m); err != nil {
		return nil, fmt.Errorf("snapshot %s: %w", id, err)
	}
	if m.ID != id {
		return nil, fmt.Errorf("snapshot %s: id mismatch", id)
	}
	return &m, nil
}

// Load reads and assembles a full snapshot, verifying every section.
func (st *Store) Load(id string) (*model.Snapshot, error) {
	m, err := st.ReadManifest(id)
	if err != nil {
		return nil, err
	}
	return st.Assemble(m)
}

// Assemble builds a snapshot from a manifest.
func (st *Store) Assemble(m *Manifest) (*model.Snapshot, error) {
	s := &model.Snapshot{SchemaVersion: model.SchemaVersion, ID: m.ID, BootID: m.BootID,
		TerminalRunning: m.TerminalRunning, RestoredInBoot: m.RestoredInBoot, Host: m.Host, Warnings: m.Warnings}
	if err := s.CreatedAt.UnmarshalText([]byte(m.CreatedAt)); err != nil {
		return nil, fmt.Errorf("snapshot %s: created_at: %w", m.ID, err)
	}
	names := make([]string, 0, len(m.Sections))
	for k := range m.Sections {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := GetBlob(st.L.BlobsDir(), m.Sections[name])
		if err != nil {
			return nil, fmt.Errorf("snapshot %s section %s: %w", m.ID, name, err)
		}
		switch {
		case name == SecTerminal:
			s.Terminal = &model.TerminalState{}
			err = json.Unmarshal(data, s.Terminal)
		case name == SecPanes:
			err = json.Unmarshal(data, &s.Panes)
		case name == SecShells:
			err = json.Unmarshal(data, &s.Shells)
		case name == SecPrograms:
			err = json.Unmarshal(data, &s.Programs)
		case strings.HasPrefix(name, SecTmuxPfx):
			var ms model.MuxState
			err = json.Unmarshal(data, &ms)
			s.Mux = append(s.Mux, ms)
		}
		if err != nil {
			return nil, fmt.Errorf("snapshot %s section %s: %w", m.ID, name, err)
		}
	}
	return s, nil
}

// LoadNewestValid returns the newest snapshot among ids (newest last) that assembles cleanly,
// and the ids that were skipped as corrupt.
func (st *Store) LoadNewestValid(ids []string) (*model.Snapshot, []string) {
	var bad []string
	for i := len(ids) - 1; i >= 0; i-- {
		s, err := st.Load(ids[i])
		if err == nil {
			return s, bad
		}
		bad = append(bad, ids[i])
	}
	return nil, bad
}

// MarkRestored sets restored_in_boot on a snapshot's manifest.
func (st *Store) MarkRestored(id, boot string) error {
	m, err := st.ReadManifest(id)
	if err != nil {
		return err
	}
	m.RestoredInBoot = &boot
	b, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	return WriteAtomic(filepath.Join(st.L.SnapshotsDir(), id+".json"), b)
}

// Prune deletes the oldest snapshots beyond Keep, never touching any id in protect.
// Returns deleted ids.
func (st *Store) Prune(all []Manifest, protect map[string]bool) []string {
	keep := st.Keep
	if keep <= 0 {
		keep = 50
	}
	var deleted []string
	// Only snapshots older than the newest `keep` are candidates; protected ones are kept on
	// top of those (never counted against keep, so they can't push out the newest snapshots).
	for i := 0; i < len(all)-keep; i++ {
		if protect[all[i].ID] {
			continue
		}
		if err := os.Remove(filepath.Join(st.L.SnapshotsDir(), all[i].ID+".json")); err == nil || errors.Is(err, os.ErrNotExist) {
			deleted = append(deleted, all[i].ID)
		}
	}
	return deleted
}

// GCBlobs removes section blobs and scroll chunks no kept manifest references.
// extraScroll lists scroll chunks still in use by the live daemon.
func (st *Store) GCBlobs(keepSnapshots []*model.Snapshot, kept []Manifest, extraScroll map[string]bool) (int, error) {
	live := map[string]bool{}
	for _, m := range kept {
		for _, h := range m.Sections {
			live[h] = true
		}
	}
	scroll := map[string]bool{}
	for k := range extraScroll {
		scroll[k] = true
	}
	for _, s := range keepSnapshots {
		for _, ref := range ScrollRefs(s) {
			for _, c := range ref.Chunks {
				scroll[c] = true
			}
		}
	}
	n := 0
	n += sweep(st.L.BlobsDir(), live)
	n += sweep(st.L.ScrollDir(), scroll)
	return n, nil
}

// GCSections removes only section blobs no manifest references (used when a kept snapshot can't
// be assembled, so its scrollback references are unknown and scroll chunks must be left alone).
func (st *Store) GCSections(kept []Manifest) int {
	live := map[string]bool{}
	for _, m := range kept {
		for _, h := range m.Sections {
			live[h] = true
		}
	}
	return sweep(st.L.BlobsDir(), live)
}

// gcMinAge protects freshly written blobs from a concurrent GC (tests set it to 0).
var gcMinAge = 10 * time.Minute

func sweep(dir string, live map[string]bool) int {
	n := 0
	subs, _ := os.ReadDir(dir)
	for _, sd := range subs {
		if !sd.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(dir, sd.Name()))
		for _, f := range files {
			if strings.HasPrefix(f.Name(), ".") || live[f.Name()] {
				continue
			}
			// Another process may have just written this blob for a manifest it hasn't saved yet.
			if fi, err := f.Info(); err == nil && time.Since(fi.ModTime()) < gcMinAge {
				continue
			}
			if os.Remove(filepath.Join(dir, sd.Name(), f.Name())) == nil {
				n++
			}
		}
	}
	return n
}

// ScrollRefs lists every scrollback reference in a snapshot.
func ScrollRefs(s *model.Snapshot) []*model.Scroll {
	var out []*model.Scroll
	if s == nil {
		return nil
	}
	if s.Terminal != nil {
		for _, w := range s.Terminal.Windows {
			for _, t := range w.Tabs {
				for _, l := range t.Root.Leaves() {
					if l.Scroll != nil {
						out = append(out, l.Scroll)
					}
				}
			}
		}
	}
	for _, m := range s.Mux {
		for _, se := range m.Sessions {
			for _, w := range se.Windows {
				for _, p := range w.Panes {
					if p.Scroll != nil {
						out = append(out, p.Scroll)
					}
				}
			}
		}
	}
	return out
}

// ReadPointer reads a pointer file such as latest or pending; "" if absent.
func ReadPointer(path string) string {
	b, err := os.ReadFile(path) // #nosec G304 -- state path
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
