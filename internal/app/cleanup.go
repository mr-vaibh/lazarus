package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mr-vaibh/lazarus/internal/store/fs"
)

// Cleanup removes state of panes closed more than closed_pane_retention_d days ago that no kept
// snapshot references, prunes the journal and old restore leftovers (§14). Runs once a day.
func (a *App) Cleanup() {
	now := a.Now()
	ret := time.Duration(a.Cfg.ClosedPaneRetentionD) * 24 * time.Hour
	referenced := map[string]bool{}
	ms, _ := a.Store().List()
	for i := range ms {
		s, err := a.Store().Assemble(&ms[i])
		if err != nil {
			return // can't tell what's referenced: delete nothing
		}
		for u := range s.Panes {
			referenced[u] = true
		}
		for u := range s.Shells {
			referenced[u] = true
		}
	}
	shells := a.ReadShellFiles()
	panes := a.ReadPaneFiles()
	candidates := map[string]time.Time{}
	for u, st := range shells {
		if st.Closed || !a.P.Procs.Alive(st.PID) {
			candidates[u] = st.UpdatedAt
		}
	}
	for u, r := range panes {
		if _, ok := shells[u]; !ok {
			candidates[u] = r.UpdatedAt
		}
	}
	var prune []string
	for u, at := range candidates {
		if referenced[u] || now.Sub(at) < ret {
			continue
		}
		for _, p := range []string{a.L.PaneFile(u), a.L.PaneFile(u) + ".lock", a.L.ShellFile(u), a.L.HistoryFile(u),
			filepath.Join(a.L.VimDir(), u+".vim")} {
			_ = os.Remove(p)
		}
		prune = append(prune, u)
	}
	a.pruneSecrets(prune)
	j := fs.Journal{Dir: a.L.JournalDir()}
	j.Prune(now, time.Duration(a.Cfg.JournalMaxAgeH)*time.Hour, int64(a.Cfg.JournalMaxMB)<<20)
	ents, _ := os.ReadDir(a.L.RestoreDir())
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > 7*24*time.Hour && !strings.HasPrefix(e.Name(), ".") {
			_ = os.Remove(filepath.Join(a.L.RestoreDir(), e.Name()))
		}
	}
	logs, _ := os.ReadDir(a.L.RestoreLogDir())
	for _, e := range logs {
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > 30*24*time.Hour {
			_ = os.Remove(filepath.Join(a.L.RestoreLogDir(), e.Name()))
		}
	}
}

// pruneSecrets deletes secret-store entries of closed panes. The daemon does it in a short-lived
// child process so the Keychain framework is never loaded into the long-running daemon (RSS).
func (a *App) pruneSecrets(uuids []string) {
	if len(uuids) == 0 {
		return
	}
	if a.SecretsInChild {
		cmd := exec.Command(a.Bin, append([]string{"secret", "prune"}, uuids...)...) // #nosec G204 -- our binary
		_ = cmd.Run()
		return
	}
	a.deleteSecrets(uuids)
}

func (a *App) deleteSecrets(uuids []string) {
	if a.P.SecretList == nil {
		return
	}
	for _, u := range uuids {
		if keys, err := a.P.SecretList("lazarus/" + u + "/"); err == nil {
			for _, k := range keys {
				_ = a.P.Secrets.Delete(k)
			}
		}
	}
}
