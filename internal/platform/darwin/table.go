//go:build darwin

package darwin

import (
	"time"

	"golang.org/x/sys/unix"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Table lists every process with its controlling tty using one sysctl call.
func (Procs) Table() ([]model.ProcEntry, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	names := map[int32]string{}
	out := make([]model.ProcEntry, 0, len(ks))
	for i := range ks {
		k := &ks[i]
		e := model.ProcEntry{PID: int(k.Proc.P_pid), PPID: int(k.Eproc.Ppid), PGID: int(k.Eproc.Pgid),
			TPGID: int(k.Eproc.Tpgid), Comm: cstr(k.Proc.P_comm[:]),
			StartedAt: time.Unix(k.Proc.P_starttime.Sec, int64(k.Proc.P_starttime.Usec)*1000)}
		if td := k.Eproc.Tdev; td != -1 && td != 0 {
			n, ok := names[td]
			if !ok {
				n = devName(uint64(uint32(td)))
				names[td] = n
			}
			e.TTY = n
		}
		out = append(out, e)
	}
	return out, nil
}
