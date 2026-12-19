package restore

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/mr-vaibh/lazarus/internal/core/model"
	"github.com/mr-vaibh/lazarus/internal/core/policy"
)

var update = flag.Bool("update", false, "rewrite golden plan files")

// goldenInput is the optional <name>.input.json next to a snapshot: the live state and the
// facts about the world that the planner is given.
type goldenInput struct {
	Live         Live                    `json:"live"`
	Dirs         []string                `json:"dirs"`
	Files        []string                `json:"files"`
	Transcripts  []string                `json:"transcripts"`
	Unsent       map[string]string       `json:"unsent"`
	HistoryLast  map[string]string       `json:"history_last"`
	PrevContinue []policy.ContinueRecord `json:"prev_continue"`
	FileFlags    []string                `json:"file_flags"`
	Locks        []string                `json:"locks"`
}

const goldenDir = "../../../testdata/golden"

func TestGolden(t *testing.T) {
	snaps, _ := filepath.Glob(filepath.Join(goldenDir, "*.snapshot.json"))
	sort.Strings(snaps)
	if len(snaps) < 4 {
		t.Fatalf("expected golden snapshots in %s, found %d", goldenDir, len(snaps))
	}
	for _, sp := range snaps {
		name := strings.TrimSuffix(filepath.Base(sp), ".snapshot.json")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(sp)
			if err != nil {
				t.Fatal(err)
			}
			s, err := model.DecodeSnapshot(raw)
			if err != nil {
				t.Fatal(err)
			}
			var in goldenInput
			if b, err := os.ReadFile(filepath.Join(goldenDir, name+".input.json")); err == nil {
				if err := json.Unmarshal(b, &in); err != nil {
					t.Fatal(err)
				}
			}
			o := testOpts()
			for _, id := range in.Transcripts {
				o.Transcripts[id] = true
			}
			o.UnsentInput, o.HistoryLast, o.PrevContinue = in.Unsent, in.HistoryLast, in.PrevContinue
			o.FileFlags, o.Locks = in.FileFlags, in.Locks
			w := newWorld(in.Dirs...)
			for _, f := range in.Files {
				w.files[f] = true
			}
			p := BuildPlan(s, in.Live, o, w)
			var b bytes.Buffer
			Print(&b, p)
			// briefings are part of the contract too
			for _, l := range p.Launches {
				if l.Agent != nil && l.Agent.Briefing != "" {
					b.WriteString("\n== briefing " + l.PaneUUID + "\n" + l.Agent.Briefing + "\n")
				}
			}
			got := b.Bytes()
			gp := filepath.Join(goldenDir, name+".plan.txt")
			if *update {
				if err := os.WriteFile(gp, got, 0o600); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(gp)
			if err != nil {
				t.Fatalf("%v (run: go test ./internal/core/restore/ -run Golden -update)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("plan differs from %s (rerun with -update if intended)\n--- got\n%s", gp, got)
			}
			// BuildPlan is deterministic
			var b2 bytes.Buffer
			s2, _ := model.DecodeSnapshot(raw)
			Print(&b2, BuildPlan(s2, in.Live, o, w))
			if !bytes.HasPrefix(got, b2.Bytes()) {
				t.Error("plan is not deterministic")
			}
		})
	}
}
