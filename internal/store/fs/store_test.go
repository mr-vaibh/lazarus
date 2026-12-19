package fs

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
)

func testLayout(t *testing.T) Layout {
	d := t.TempDir()
	l := Layout{ConfigDir: d, StateDir: d}
	if err := l.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestWriteAtomic(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sub", "f.json")
	if err := WriteAtomic(p, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(p, []byte("two")); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomicNoSync(p, []byte("three")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	st, _ := os.Stat(p)
	if string(b) != "three" || st.Mode().Perm() != FilePerm {
		t.Fatalf("%q %v", b, st.Mode())
	}
	if dst, _ := os.Stat(filepath.Dir(p)); dst.Mode().Perm() != DirPerm {
		t.Fatalf("dir perm %v", dst.Mode())
	}
	ents, _ := os.ReadDir(filepath.Dir(p))
	if len(ents) != 1 {
		t.Fatalf("temp files left: %v", ents)
	}
	// rename onto a directory fails cleanly and leaves no temp file
	if err := os.Mkdir(filepath.Join(d, "isdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "isdir", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(filepath.Join(d, "isdir"), []byte("x")); err == nil {
		t.Fatal("rename over non-empty dir should fail")
	}
	ents, _ = os.ReadDir(d)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("temp left: %s", e.Name())
		}
	}
	if err := WriteAtomic(filepath.Join(d, "sub", "f.json", "child"), nil); err == nil {
		t.Fatal("mkdir under a file should fail")
	}
	if err := SyncDir(filepath.Join(d, "nope")); err == nil {
		t.Fatal("SyncDir on missing dir")
	}
}

func TestWriteAtomicConcurrentReadersNeverSeePartial(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	a, b := bytes.Repeat([]byte("a"), 64<<10), bytes.Repeat([]byte("b"), 64<<10)
	_ = WriteAtomic(p, a)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			data := a
			if i%2 == 0 {
				data = b
			}
			_ = WriteAtomicNoSync(p, data)
		}
		close(stop)
	}()
	for {
		select {
		case <-stop:
			wg.Wait()
			return
		default:
		}
		got, err := os.ReadFile(p)
		if err != nil || (!bytes.Equal(got, a) && !bytes.Equal(got, b)) {
			t.Fatalf("partial read len=%d err=%v", len(got), err)
		}
	}
}

func TestLockFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x", "daemon.lock")
	l1, err := LockFile(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	l1.WriteLockOwner()
	if b, _ := os.ReadFile(p); strings.TrimSpace(string(b)) != fmt.Sprint(os.Getpid()) {
		t.Fatalf("owner %q", b)
	}
	if _, err := LockFile(p, 0); err != ErrLocked {
		t.Fatalf("second lock: %v", err)
	}
	start := time.Now()
	if _, err := LockFile(p, 30*time.Millisecond); err != ErrLocked || time.Since(start) < 30*time.Millisecond {
		t.Fatalf("timeout lock: %v after %v", err, time.Since(start))
	}
	go func() { time.Sleep(20 * time.Millisecond); _ = l1.Unlock() }()
	l2, err := LockFile(p, 2*time.Second)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	_ = l2.Unlock()
	_ = l2.Unlock() // idempotent
	var nilLock *Lock
	_ = nilLock.Unlock()
	nilLock.WriteLockOwner()
	if _, err := LockFile("/dev/null/x/y", 0); err == nil {
		t.Fatal("lock under /dev/null")
	}
}

func TestTouch(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "flag")
	if err := Touch(p); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(p, old, old)
	if err := Touch(p); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(p); time.Since(st.ModTime()) > time.Minute {
		t.Fatal("mtime not updated")
	}
}

func TestLayoutPaths(t *testing.T) {
	t.Setenv("LAZARUS_HOME", "/x/lz")
	l := DefaultLayout()
	if l.StateDir != "/x/lz" || l.PaneFile("u") != "/x/lz/state/panes/u.json" || l.ShellFile("u") != "/x/lz/state/shell/u.env" ||
		l.HistoryFile("u") != "/x/lz/state/history/u" || l.PendingFile() != "/x/lz/pending" || l.ConfigFile() != "/x/lz/config.toml" {
		t.Fatalf("%+v", l)
	}
	for _, p := range []string{l.PromptTemplate(), l.TmuxConf(), l.VimDir(), l.RestoreDir(), l.DirtyDir(), l.LatestFile(), l.JournalDir(),
		l.RunsDir(), l.RestoreLogDir(), l.LogFile(), l.BackupsDir(), l.DaemonLock(), l.RestoreLock(), l.PausedFile(), l.HoldFile(),
		l.StatusFile(), l.LastRestoreFile(), l.BlobsDir(), l.ScrollDir()} {
		if !strings.HasPrefix(p, "/x/lz/") {
			t.Errorf("%s outside state dir", p)
		}
	}
	t.Setenv("LAZARUS_HOME", "")
	t.Setenv("HOME", "/home/u")
	if l := DefaultLayout(); !strings.HasPrefix(l.StateDir, "/home/u/") {
		t.Fatalf("%+v", l)
	}
}

func snapshot(id, boot string, mutate func(*model.Snapshot)) *model.Snapshot {
	s := &model.Snapshot{SchemaVersion: model.SchemaVersion, ID: id, BootID: boot, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		TerminalRunning: true,
		Terminal: &model.TerminalState{App: "iterm2", Windows: []model.Window{{ID: "w", Tabs: []model.Tab{{Root: &model.SplitNode{
			Session: &model.TermSession{ID: "s", Scroll: &model.Scroll{Chunks: []string{"tc1"}}}}}}}}},
		Mux: []model.MuxState{{Socket: "/tmp/a", Sessions: []model.MuxSession{{Name: "m", Windows: []model.MuxWindow{{Panes: []model.MuxPane{
			{ID: "%1", Scroll: &model.Scroll{Chunks: []string{"pc1", "pc2"}}}}}}}}}},
		Panes:    map[string]model.PaneRecord{"u": {PaneUUID: "u"}},
		Shells:   map[string]model.ShellState{"u": {Cwd: "/w"}},
		Programs: map[string]model.PaneProgram{"u": {Kind: model.KindShell}},
	}
	if mutate != nil {
		mutate(s)
	}
	return s
}

func TestSaveLoadRoundTripAndDedup(t *testing.T) {
	st := &Store{L: testLayout(t), Keep: 50}
	s1 := snapshot("0001", "b", nil)
	r1, err := st.Save(s1, nil)
	if err != nil || r1.Unchanged || r1.BytesWritten == 0 {
		t.Fatalf("%+v %v", r1, err)
	}
	if ReadPointer(st.L.LatestFile()) != "0001" {
		t.Fatal("latest pointer")
	}
	got, err := st.Load("0001")
	if err != nil {
		t.Fatal(err)
	}
	if got.Terminal.App != "iterm2" || got.Mux[0].Socket != "/tmp/a" || got.Shells["u"].Cwd != "/w" || !got.CreatedAt.Equal(s1.CreatedAt) ||
		got.Programs["u"].Kind != model.KindShell || got.Panes["u"].PaneUUID != "u" {
		t.Fatalf("round trip %+v", got)
	}
	// identical content → Unchanged, nothing written
	r2, err := st.Save(snapshot("0002", "b", nil), &r1.Manifest)
	if err != nil || !r2.Unchanged || r2.Manifest.ID != "0001" {
		t.Fatalf("dedup %+v %v", r2, err)
	}
	if _, err := os.Stat(filepath.Join(st.L.SnapshotsDir(), "0002.json")); !os.IsNotExist(err) {
		t.Fatal("unchanged snapshot written")
	}
	// one section changes → new manifest, only that blob written
	s3 := snapshot("0003", "b", func(s *model.Snapshot) { s.Shells["u"] = model.ShellState{Cwd: "/other"} })
	r3, err := st.Save(s3, &r1.Manifest)
	if err != nil || r3.Unchanged {
		t.Fatal("changed snapshot deduped")
	}
	if r3.Manifest.Sections[SecTerminal] != r1.Manifest.Sections[SecTerminal] || r3.Manifest.Sections[SecShells] == r1.Manifest.Sections[SecShells] {
		t.Fatal("sections not content-addressed")
	}
	if r3.BytesWritten >= r1.BytesWritten {
		t.Fatalf("unchanged sections rewritten: %d vs %d", r3.BytesWritten, r1.BytesWritten)
	}
	// a new boot is never deduped against the previous boot's snapshot
	r4, _ := st.Save(snapshot("0004", "b2", nil), &r1.Manifest)
	if r4.Unchanged {
		t.Fatal("different boot deduped")
	}
	ms, _ := st.List()
	if len(ms) != 3 || ms[0].ID != "0001" || ms[2].ID != "0004" {
		t.Fatalf("list %+v", ms)
	}
}

func TestLoadVerifiesChecksums(t *testing.T) {
	st := &Store{L: testLayout(t)}
	r, _ := st.Save(snapshot("0001", "b", nil), nil)
	h := r.Manifest.Sections[SecShells]
	p := filepath.Join(st.L.BlobsDir(), h[:2], h)
	// replace the blob with valid gzip of different content
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(`{"u":{"cwd":"/evil"}}`))
	_ = zw.Close()
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load("0001"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("tampered blob accepted: %v", err)
	}
	// not gzip at all
	_ = os.WriteFile(p, []byte("garbage"), 0o600)
	if _, err := st.Load("0001"); err == nil {
		t.Fatal("garbage blob accepted")
	}
	// truncated gzip
	_ = os.WriteFile(p, buf.Bytes()[:len(buf.Bytes())/2], 0o600)
	if _, err := st.Load("0001"); err == nil {
		t.Fatal("truncated blob accepted")
	}
	_ = os.Remove(p)
	if _, err := st.Load("0001"); err == nil {
		t.Fatal("missing blob accepted")
	}
	if _, err := GetBlob(st.L.BlobsDir(), "../x"); err == nil {
		t.Fatal("bad blob id accepted")
	}
}

func TestLoadBadManifests(t *testing.T) {
	st := &Store{L: testLayout(t)}
	for _, id := range []string{"", "../x", `a\b`} {
		if _, err := st.ReadManifest(id); err == nil {
			t.Errorf("id %q accepted", id)
		}
	}
	dir := st.L.SnapshotsDir()
	_ = os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "other.json"), []byte(`{"id":"mismatch"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "typed.json"), []byte(`{"id":5}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "date.json"), []byte(`{"id":"date","created_at":"yesterday"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "sec.json"), []byte(`{"id":"sec","created_at":"2026-01-01T00:00:00Z","sections":{"panes":"zz"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, ".hidden.json"), []byte(`{}`), 0o600)
	for _, id := range []string{"bad", "other", "typed", "date", "sec"} {
		if _, err := st.Load(id); err == nil {
			t.Errorf("%s loaded", id)
		}
	}
	ms, err := st.List()
	if err != nil || len(ms) != 2 { // date and sec have readable manifests
		t.Fatalf("list %+v %v", ms, err)
	}
	missing := &Store{L: Layout{StateDir: filepath.Join(t.TempDir(), "nope")}}
	if ms, err := missing.List(); err != nil || ms != nil {
		t.Fatal("missing dir list")
	}
	// a section blob with JSON of the wrong shape
	h, _, _ := PutBlob(st.L.BlobsDir(), []byte(`[1]`))
	for _, sec := range []string{SecTerminal, SecPanes, SecShells, SecPrograms, SecTmuxPfx + "/s"} {
		m := &Manifest{ID: "x", CreatedAt: "2026-01-01T00:00:00Z", Sections: map[string]string{sec: h}}
		if _, err := st.Assemble(m); err == nil {
			t.Errorf("section %s with wrong shape accepted", sec)
		}
	}
}

func TestLoadNewestValidFallsBack(t *testing.T) {
	st := &Store{L: testLayout(t)}
	var ids []string
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("000%d", i)
		ids = append(ids, id)
		if _, err := st.Save(snapshot(id, "b", func(s *model.Snapshot) { s.Shells["u"] = model.ShellState{Cwd: "/v" + id} }), nil); err != nil {
			t.Fatal(err)
		}
	}
	// corrupt the newest snapshot's manifest
	_ = os.WriteFile(filepath.Join(st.L.SnapshotsDir(), "0003.json"), []byte(`{"id":"0003",`), 0o600)
	s, bad := st.LoadNewestValid(ids)
	if s == nil || s.ID != "0002" || len(bad) != 1 || bad[0] != "0003" {
		t.Fatalf("got %v bad %v", s, bad)
	}
	if s, bad := st.LoadNewestValid([]string{"nope1", "nope2"}); s != nil || len(bad) != 2 {
		t.Fatal("all invalid")
	}
}

func TestMarkRestored(t *testing.T) {
	st := &Store{L: testLayout(t)}
	_, _ = st.Save(snapshot("0001", "b", nil), nil)
	if err := st.MarkRestored("0001", "b2"); err != nil {
		t.Fatal(err)
	}
	m, _ := st.ReadManifest("0001")
	if m.RestoredInBoot == nil || *m.RestoredInBoot != "b2" {
		t.Fatal("not marked")
	}
	if err := st.MarkRestored("nope", "b"); err == nil {
		t.Fatal("missing snapshot marked")
	}
	// the pending rule sees it as restored
	ms, _ := st.List()
	metas := []policy.SnapMeta{{ID: ms[0].ID, BootID: ms[0].BootID, RestoredInBoot: ms[0].RestoredInBoot}}
	if policy.PendingCandidates(metas, "b2") != nil {
		t.Fatal("restored snapshot still pending")
	}
}

func manifests(ids ...string) []Manifest {
	var out []Manifest
	for _, id := range ids {
		out = append(out, Manifest{ID: id})
	}
	return out
}

func TestPruneNeverDeletesProtectedOrNewest(t *testing.T) {
	st := &Store{L: testLayout(t), Keep: 3}
	ids := []string{"01", "02", "03", "04", "05", "06", "07"}
	for _, id := range ids {
		_ = os.WriteFile(filepath.Join(st.L.SnapshotsDir(), id+".json"), []byte("{}"), 0o600)
	}
	// pending snapshots of the previous boot are the oldest ones
	del := st.Prune(manifests(ids...), map[string]bool{"01": true, "02": true})
	sort.Strings(del)
	if strings.Join(del, ",") != "03,04" {
		t.Fatalf("deleted %v", del)
	}
	for _, id := range []string{"01", "02", "05", "06", "07"} {
		if _, err := os.Stat(filepath.Join(st.L.SnapshotsDir(), id+".json")); err != nil {
			t.Errorf("%s deleted", id)
		}
	}
	// protected ones are kept even when everything is protected; nothing over keep → nothing deleted
	if del := st.Prune(manifests("05", "06", "07"), nil); len(del) != 0 {
		t.Fatalf("deleted %v", del)
	}
	st.Keep = 0 // defaults to 50
	if del := st.Prune(manifests(ids...), nil); len(del) != 0 {
		t.Fatalf("deleted %v with default keep", del)
	}
}

func TestGCKeepsReferencedBlobsAndScroll(t *testing.T) {
	gcMinAge = 0
	t.Cleanup(func() { gcMinAge = 10 * time.Minute })
	st := &Store{L: testLayout(t)}
	keep := snapshot("0001", "b", nil)
	drop := snapshot("0002", "b", func(s *model.Snapshot) { s.Shells["u"] = model.ShellState{Cwd: "/dropped"} })
	rk, _ := st.Save(keep, nil)
	rd, _ := st.Save(drop, nil)
	sd := st.L.ScrollDir()
	put := func(s string) string { h, _, _ := PutBlob(sd, []byte(s)); return h }
	// scroll chunks: referenced by the kept snapshot (via real hashes), live in the daemon, garbage
	keepRef, _, _ := PutScroll(sd, "line\n", "")
	keep.Mux[0].Sessions[0].Windows[0].Panes[0].Scroll = keepRef
	termRef := put("terminal chunk")
	keep.Terminal.Windows[0].Tabs[0].Root.Session.Scroll = &model.Scroll{Chunks: []string{termRef}}
	liveChunk := put("daemon chunk")
	garbage := put("garbage chunk")
	n, err := st.GCBlobs([]*model.Snapshot{keep}, []Manifest{rk.Manifest}, map[string]bool{liveChunk: true})
	if err != nil || n < 2 {
		t.Fatalf("removed %d %v", n, err)
	}
	if _, err := st.Load("0001"); err != nil {
		t.Fatalf("kept snapshot broken by GC: %v", err)
	}
	if _, err := st.Load("0002"); err == nil {
		t.Fatal("dropped snapshot's unique blob survived")
	}
	for _, h := range append(keepRef.Chunks, termRef, liveChunk) {
		if _, err := GetBlob(sd, h); err != nil {
			t.Errorf("referenced chunk %s removed: %v", h, err)
		}
	}
	if _, err := GetBlob(sd, garbage); err == nil {
		t.Error("garbage chunk kept")
	}
	_ = rd
	if ScrollRefs(nil) != nil {
		t.Fatal("nil refs")
	}
}

func TestScrollChunkingReuse(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&b, "line %d: some build output %x\n", i, i*7919)
	}
	text := b.String()
	chunks := SplitChunks(text)
	if strings.Join(chunks, "") != text {
		t.Fatal("chunks don't reassemble")
	}
	for _, c := range chunks[:len(chunks)-1] {
		n := strings.Count(c, "\n")
		if n < chunkMinLines || n > chunkMaxLines {
			t.Fatalf("chunk of %d lines", n)
		}
	}
	// The scrollback scrolls: 40 lines drop off the top, 25 new lines arrive.
	lines := strings.SplitAfter(text, "\n")
	shifted := strings.Join(lines[40:], "")
	for i := 0; i < 25; i++ {
		shifted += fmt.Sprintf("new line %d\n", i)
	}
	old := map[string]bool{}
	for _, c := range chunks {
		old[c] = true
	}
	c2 := SplitChunks(shifted)
	reused := 0
	for _, c := range c2 {
		if old[c] {
			reused++
		}
	}
	if float64(reused) < 0.8*float64(len(c2)) {
		t.Fatalf("only %d of %d chunks reused", reused, len(c2))
	}
	dir := t.TempDir()
	r1, w1, err := PutScroll(dir, text, "sig1")
	if err != nil || w1 != len(text) || r1.Lines != 3000 || r1.Sig != "sig1" {
		t.Fatalf("%+v %d %v", r1, w1, err)
	}
	r2, w2, _ := PutScroll(dir, shifted, "sig2")
	if w2 > len(shifted)/4 {
		t.Fatalf("shifted text wrote %d of %d bytes", w2, len(shifted))
	}
	got, ok := GetScroll(dir, r2)
	if !ok || got != shifted {
		t.Fatal("scroll round trip")
	}
	if s, ok := GetScroll(dir, nil); s != "" || !ok {
		t.Fatal("nil scroll")
	}
	// a missing chunk fails soft
	r2.Chunks = append([]string{"0000000000000000000000000000000000000000000000000000000000000000"}, r2.Chunks...)
	if got, ok := GetScroll(dir, r2); ok || got != shifted {
		t.Fatal("missing chunk not reported")
	}
	if SplitChunks("") != nil {
		t.Fatal("empty")
	}
	// one huge line-less blob still chunks at max lines
	long := strings.Repeat("x\n", 2000)
	for _, c := range SplitChunks(long) {
		if strings.Count(c, "\n") > chunkMaxLines {
			t.Fatal("max lines")
		}
	}
	if _, _, err := PutScroll("/dev/null/x", "a\n", ""); err == nil {
		t.Fatal("write error not returned")
	}
}

func TestJournalRecordOnceAndPrune(t *testing.T) {
	dir := t.TempDir()
	work := t.TempDir()
	f := filepath.Join(work, "a.go")
	_ = os.WriteFile(f, []byte("original"), 0o600)
	clone := func(src, dst string) error {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	}
	j := Journal{Dir: dir, MaxFileBytes: 1 << 20, Clone: clone}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := j.Record(f, "original", "S1", t0); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(f, []byte("edit 1"), 0o600)
	_ = j.Record(f, "original", "S1", t0.Add(time.Second)) // second PreToolUse in the same session: ignored
	_ = j.Record(f, "good", "S1", t0.Add(2*time.Second))
	_ = os.WriteFile(f, []byte("edit 2"), 0o600)
	_ = j.Record(f, "good", "S1", t0.Add(3*time.Second))
	_ = j.Record(f, "original", "S2", t0.Add(4*time.Second))          // a new session clones its original again
	_ = j.Record(filepath.Join(work, "new.go"), "original", "S1", t0) // not existing yet: nothing
	es, err := j.Entries()
	if err != nil {
		t.Fatal(err)
	}
	got := es[f]
	var kinds []string
	for _, e := range got {
		kinds = append(kinds, e.Kind+"/"+e.Session)
		if st, err := os.Stat(j.BlobPath(e)); err != nil || st.Mode().Perm() != FilePerm {
			t.Errorf("blob %v %v", st, err)
		}
	}
	if strings.Join(kinds, ",") != "original/S1,good/S1,good/S1,original/S2" {
		t.Fatalf("entries %v", kinds)
	}
	if b, _ := os.ReadFile(j.BlobPath(got[0])); string(b) != "original" {
		t.Fatalf("original content %q", b)
	}
	if len(es) != 1 {
		t.Fatalf("unexpected paths %v", es)
	}
	// too big → skipped
	big := filepath.Join(work, "big")
	_ = os.WriteFile(big, make([]byte, 100), 0o600)
	j2 := j
	j2.MaxFileBytes = 10
	_ = j2.Record(big, "good", "S1", t0)
	if es, _ := j.Entries(); len(es[big]) != 0 {
		t.Fatal("big file journaled")
	}
	// prune by age keeps recent versions
	if n := j.Prune(t0.Add(time.Hour+3500*time.Millisecond), time.Hour, 0); n != 3 {
		t.Fatalf("pruned %d", n)
	}
	es, _ = j.Entries()
	if len(es[f]) != 1 || es[f][0].Session != "S2" {
		t.Fatalf("after age prune %+v", es[f])
	}
	// prune by size removes the rest, and the empty dir
	if n := j.Prune(t0, 0, 1); n != 1 {
		t.Fatalf("size prune %d", n)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 0 {
		t.Fatalf("dirs left %v", ents)
	}
	if es, err := (Journal{Dir: filepath.Join(dir, "missing")}).Entries(); err != nil || len(es) != 0 {
		t.Fatal("missing journal dir")
	}
}

func TestJournalCloneFailureRetriesOriginal(t *testing.T) {
	work := t.TempDir()
	f := filepath.Join(work, "a")
	_ = os.WriteFile(f, []byte("x"), 0o600)
	fail := true
	j := Journal{Dir: t.TempDir(), Clone: func(src, dst string) error {
		if fail {
			return fmt.Errorf("disk full")
		}
		b, _ := os.ReadFile(src)
		return os.WriteFile(dst, b, 0o600)
	}}
	if err := j.Record(f, "original", "S", time.Now()); err == nil {
		t.Fatal("clone error swallowed")
	}
	fail = false
	if err := j.Record(f, "original", "S", time.Now()); err != nil {
		t.Fatal(err)
	}
	if es, _ := j.Entries(); len(es[f]) != 1 || es[f][0].Kind != "original" {
		t.Fatalf("original not recorded after a failed clone: %+v", es)
	}
	if safeName("") != "none" || safeName("a/b.c") != "a_b_c" {
		t.Fatal("safeName")
	}
}

func TestJournalConcurrentOriginal(t *testing.T) {
	work := t.TempDir()
	f := filepath.Join(work, "a")
	_ = os.WriteFile(f, []byte("x"), 0o600)
	j := Journal{Dir: t.TempDir(), Clone: func(src, dst string) error { b, _ := os.ReadFile(src); return os.WriteFile(dst, b, 0o600) }}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = j.Record(f, "original", "S", time.Unix(int64(i), 0))
		}(i)
	}
	wg.Wait()
	if es, _ := j.Entries(); len(es[f]) != 1 {
		t.Fatalf("%d originals for one session", len(es[f]))
	}
}
