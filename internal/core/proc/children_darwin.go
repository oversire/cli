package proc

import (
	"fmt"

	sys "golang.org/x/sys/unix"
)

// Children lists the direct children of pid.
func Children(pid int) ([]Child, error) {
	all, err := sys.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	var out []Child
	for _, p := range all {
		if int(p.Eproc.Ppid) == pid {
			out = append(out, Child{PID: int(p.Proc.P_pid), Name: sys.ByteSliceToString(p.Proc.P_comm[:])})
		}
	}
	return out, nil
}
