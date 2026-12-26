//go:build !windows

package proc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// killGrace is the time between SIGTERM and SIGKILL for the process group.
const killGrace = 10 * time.Second

// setup puts the command in its own process group. A cancel stops the group
// and each process that descends from the command, also one in its own group.
func setup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		pid := cmd.Process.Pid
		rootStart := listStarts()[pid]
		tree := descendants(pid)
		err := syscall.Kill(-pid, syscall.SIGTERM)
		tree.signal(syscall.SIGTERM)
		time.AfterFunc(killGrace, func() {
			if rootStart != "" && listStarts()[pid] != rootStart {
				// The pid is gone or reused: stop only the known processes.
				tree.signal(syscall.SIGKILL)
				return
			}
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			tree.merge(descendants(pid)).signal(syscall.SIGKILL)
		})
		return err
	}
	cmd.WaitDelay = killGrace + 2*time.Second
}

// procTree is a set of processes. The start time guards against a reused pid.
type procTree map[int]string

// descendants lists the processes whose parent chain goes to root.
// It reads `ps` once. An orphan has parent 1 later, so take the list before a stop.
func descendants(root int) procTree {
	out, err := PS(context.Background(), "pid=,ppid=,lstart=")
	if err != nil {
		return nil
	}
	parent := map[int]int{}
	start := map[int]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		parent[pid], start[pid] = ppid, strings.Join(f[2:], " ")
	}
	tree := procTree{}
	for pid := range parent {
		for p, hops := pid, 0; hops < 64; hops++ {
			pp, ok := parent[p]
			if !ok || pp <= 1 {
				break
			}
			if pp == root {
				tree[pid] = start[pid]
				break
			}
			p = pp
		}
	}
	return tree
}

// merge adds the processes of o. A process that is in both keeps its first start time.
func (t procTree) merge(o procTree) procTree {
	if t == nil {
		t = procTree{}
	}
	for pid, st := range o {
		if _, ok := t[pid]; !ok {
			t[pid] = st
		}
	}
	return t
}

// signal sends sig to each process that still runs with the same start time.
func (t procTree) signal(sig syscall.Signal) {
	if len(t) == 0 {
		return
	}
	now := listStarts()
	for pid, st := range t {
		if now[pid] == st {
			_ = syscall.Kill(pid, sig)
		}
	}
}

// listStarts gives the start time of each running process.
func listStarts() map[int]string {
	out, err := PS(context.Background(), "pid=,lstart=")
	if err != nil {
		return nil
	}
	m := map[int]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil {
			m[pid] = strings.Join(f[1:], " ")
		}
	}
	return m
}

// PS gives these columns of `ps -Ao` for all processes, in the C locale.
func PS(ctx context.Context, columns string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ps", "-Ao", columns)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd.Output()
}

func exitCode(ee *exec.ExitError) int {
	if st, ok := ee.Sys().(syscall.WaitStatus); ok && st.Signaled() {
		return 128 + int(st.Signal())
	}
	return ee.ExitCode()
}

// LookPathIn finds name in the PATH value pathEnv. A name with a separator stays as it is.
func LookPathIn(name, pathEnv string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		return name, nil
	}
	for _, d := range filepath.SplitList(pathEnv) {
		if d == "" {
			d = "."
		}
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", &exec.Error{Name: name, Err: errors.New("The command is not in the PATH.")} //nolint:staticcheck // a person reads the text
}
