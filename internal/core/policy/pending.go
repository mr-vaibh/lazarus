package policy

import "time"

// SnapMeta is the part of a snapshot the pending rules need.
type SnapMeta struct {
	ID              string
	BootID          string
	TerminalRunning bool
	RestoredInBoot  *string
}

// PendingFallbacks is how many older snapshots of the pending boot are protected too,
// so a corrupt newest snapshot can fall back to the previous one (§19 test 8).
const PendingFallbacks = 3

// PendingCandidates returns, newest last, the snapshots of the pending boot:
// the newest snapshot from a previous boot, if it hasn't been restored, plus up to
// PendingFallbacks older snapshots from that same boot. metas must be sorted oldest first.
func PendingCandidates(metas []SnapMeta, currentBoot string) []string {
	idx := -1
	for i := len(metas) - 1; i >= 0; i-- {
		if metas[i].BootID != currentBoot {
			idx = i
			break
		}
	}
	if idx < 0 || metas[idx].RestoredInBoot != nil {
		return nil
	}
	boot := metas[idx].BootID
	var out []string
	for i := idx; i >= 0 && len(out) <= PendingFallbacks; i-- {
		if metas[i].BootID == boot && metas[i].RestoredInBoot == nil {
			out = append([]string{metas[i].ID}, out...)
		}
	}
	return out
}

// SameBootCandidates returns, newest last, snapshots taken in this boot while the terminal
// was running (used when the terminal app crashed or was quit, §10.1).
func SameBootCandidates(metas []SnapMeta, currentBoot string) []string {
	var out []string
	for _, m := range metas {
		if m.BootID == currentBoot && m.TerminalRunning {
			out = append(out, m.ID)
		}
	}
	if len(out) > PendingFallbacks+1 {
		out = out[len(out)-PendingFallbacks-1:]
	}
	return out
}

// Protected returns ids that pruning must never delete.
func Protected(metas []SnapMeta, currentBoot string) map[string]bool {
	p := map[string]bool{}
	for _, id := range PendingCandidates(metas, currentBoot) {
		p[id] = true
	}
	for _, id := range SameBootCandidates(metas, currentBoot) {
		p[id] = true
	}
	return p
}

// ContinueDecision is the once-per-crash / loop / staleness verdict for auto-continue (§11.D).
type ContinueDecision int

// Possible decisions.
const (
	ContinueYes ContinueDecision = iota
	ContinueAlreadyDone
	ContinueLoop
	ContinueAskStale
)

// ContinueRecord is what we persist about a continued session.
type ContinueRecord struct {
	SnapshotID  string    `json:"snapshot_id"`
	SessionID   string    `json:"session_id"`
	ContinuedAt time.Time `json:"continued_at"`
}

// DecideContinue applies the safety rules: at most once per snapshot; if the same session was
// continued less than 2 minutes before the crash (it crashed again right away) → loop, warn;
// crash older than maxAge → ask.
func DecideContinue(prev []ContinueRecord, snapshotID, sessionID string, crashAt, now time.Time, maxAge time.Duration) ContinueDecision {
	for _, r := range prev {
		if r.SessionID != sessionID {
			continue
		}
		if r.SnapshotID == snapshotID {
			return ContinueAlreadyDone
		}
		if !crashAt.IsZero() && crashAt.Sub(r.ContinuedAt) < 2*time.Minute && crashAt.Sub(r.ContinuedAt) >= -time.Minute {
			return ContinueLoop
		}
	}
	if maxAge > 0 && !crashAt.IsZero() && now.Sub(crashAt) > maxAge {
		return ContinueAskStale
	}
	return ContinueYes
}
