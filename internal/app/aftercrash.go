package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

// repoDirs returns the git directories of every folder in the snapshot (claude cwds, shell cwds).
func (a *App) repoDirs(s *model.Snapshot) []string {
	seen := map[string]bool{}
	var out []string
	add := func(d string) {
		if d == "" {
			return
		}
		for p := filepath.Clean(d); p != "/" && p != "."; p = filepath.Dir(p) {
			g := filepath.Join(p, ".git")
			st, err := os.Stat(g)
			if err != nil {
				continue
			}
			gd := g
			if !st.IsDir() { // worktree: "gitdir: <path>"
				b, err := os.ReadFile(g) // #nosec G304
				if err != nil {
					break
				}
				if v, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
					if !filepath.IsAbs(v) {
						v = filepath.Join(p, v)
					}
					gd = v
				}
			}
			if !seen[gd] {
				seen[gd] = true
				out = append(out, gd)
			}
			break
		}
	}
	for _, r := range s.Panes {
		if r.Claude != nil {
			add(r.Claude.Cwd)
		}
	}
	for _, st := range s.Shells {
		add(st.Cwd)
	}
	sort.Strings(out)
	return out
}

// findGitLocks lists *.lock files in git dirs older than boot (left by killed git processes).
func (a *App) findGitLocks(s *model.Snapshot, boot time.Time) []string {
	if a.gitRunning() {
		return nil
	}
	var out []string
	for _, gd := range a.repoDirs(s) {
		for _, pat := range []string{"*.lock", "refs/heads/*.lock", "worktrees/*/*.lock"} {
			ms, _ := filepath.Glob(filepath.Join(gd, pat))
			for _, m := range ms {
				st, err := os.Stat(m)
				if err != nil || !st.Mode().IsRegular() {
					continue
				}
				if boot.IsZero() || st.ModTime().Before(boot) {
					out = append(out, m)
				}
			}
		}
	}
	return out
}

// removeGitLocks deletes stale git locks (§10.3) and returns what was removed.
func (a *App) removeGitLocks(s *model.Snapshot, boot time.Time) []string {
	var out []string
	for _, l := range a.findGitLocks(s, boot) {
		if err := os.Remove(l); err == nil {
			a.Log.Warn("removed stale git lock", "path", l)
			out = append(out, l)
		}
	}
	return out
}

func (a *App) gitRunning() bool {
	t, err := a.P.Procs.Table()
	if err != nil {
		return true // be safe: don't delete anything
	}
	for _, p := range t {
		if p.Comm == "git" || strings.HasPrefix(p.Comm, "git-") {
			return true
		}
	}
	return false
}

// FileIssue is one journaled file that may be damaged.
type FileIssue struct {
	Path   string
	Reason string
	Good   fs.JournalEntry
	All    []fs.JournalEntry
}

// FileIssues lists journaled files whose current content is missing, empty, cut off,
// or different from the last good version (§9.6).
func (a *App) FileIssues() []FileIssue {
	j := fs.Journal{Dir: a.L.JournalDir()}
	all, err := j.Entries()
	if err != nil {
		return nil
	}
	var out []FileIssue
	paths := make([]string, 0, len(all))
	for p := range all {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		es := all[p]
		var good *fs.JournalEntry
		for i := len(es) - 1; i >= 0; i-- {
			if es[i].Kind == "good" {
				good = &es[i]
				break
			}
		}
		if good == nil {
			continue
		}
		cur, err := os.ReadFile(p) // #nosec G304 -- journaled path
		reason := ""
		switch {
		case err != nil:
			reason = "missing"
		case len(cur) == 0 && good.Size > 0:
			reason = "empty"
		default:
			gb, err := os.ReadFile(j.BlobPath(*good)) // #nosec G304
			if err != nil || bytes.Equal(gb, cur) {
				continue
			}
			if len(cur) < len(gb) && bytes.HasPrefix(gb, cur) {
				reason = fmt.Sprintf("cut off (%d of %d bytes)", len(cur), len(gb))
			} else {
				reason = "differs from the last version an agent wrote"
			}
		}
		out = append(out, FileIssue{Path: p, Reason: reason, Good: *good, All: es})
	}
	return out
}

// damagedFiles returns issues that look like crash damage (for briefings and the summary).
func (a *App) damagedFiles() []string {
	var out []string
	for _, f := range a.FileIssues() {
		if f.Reason == "empty" || strings.HasPrefix(f.Reason, "cut off") {
			out = append(out, f.Path+" ("+f.Reason+")")
		}
	}
	return out
}
