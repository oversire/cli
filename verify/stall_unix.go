//go:build !windows

package verify

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// psSampler reads the CPU time of all processes with one `ps` call.
type psSampler struct {
	out func(ctx context.Context) ([]byte, error) // the output of ps; a test sets it
}

func newCPUSampler() CPUSampler { return psSampler{out: runPS} }

func runPS(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-Ao", "pid=,ppid=,pgid=,time=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd.Output()
}

func (p psSampler) Sample(ctx context.Context, roots []int) (map[int]TreeCPU, error) {
	out, err := p.out(ctx)
	if err != nil {
		return nil, err
	}
	rows := parsePS(out)
	trees := map[int]TreeCPU{}
	for _, root := range roots {
		if t := treeOf(rows, root); t != nil {
			trees[root] = t
		}
	}
	return trees, nil
}

type psRow struct {
	pid, ppid, pgid int
	cpu             time.Duration
}

// parsePS reads the lines of `ps -Ao pid=,ppid=,pgid=,time=`. It skips a bad line.
func parsePS(out []byte) []psRow {
	var rows []psRow
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 4 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		pgid, err3 := strconv.Atoi(f[2])
		cpu, ok := parseCPUTime(f[3])
		if err1 != nil || err2 != nil || err3 != nil || !ok {
			continue
		}
		rows = append(rows, psRow{pid, ppid, pgid, cpu})
	}
	return rows
}

// parseCPUTime reads the time column of ps: M:SS.cc on macOS (the minutes can go above 59), [DD-]HH:MM:SS on Linux.
func parseCPUTime(s string) (time.Duration, bool) {
	var days int
	if d, rest, ok := strings.Cut(s, "-"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n < 0 {
			return 0, false
		}
		days, s = n, rest
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	secs, err := strconv.ParseFloat(parts[len(parts)-1], 64)
	if err != nil || secs < 0 || secs >= 60 {
		return 0, false
	}
	total := time.Duration(days) * 24 * time.Hour
	for i, unit := range []time.Duration{time.Minute, time.Hour}[:len(parts)-1] {
		n, err := strconv.Atoi(parts[len(parts)-2-i])
		if err != nil || n < 0 {
			return 0, false
		}
		total += time.Duration(n) * unit
	}
	return total + time.Duration(secs*float64(time.Second)), true
}

// treeOf gives the root, the processes whose parent chain goes to the root (at most 64 hops), and the processes
// with the root as their group. It gives nil when the root is not in rows.
func treeOf(rows []psRow, root int) TreeCPU {
	parent := make(map[int]int, len(rows))
	for _, r := range rows {
		parent[r.pid] = r.ppid
	}
	if _, ok := parent[root]; !ok {
		return nil
	}
	t := TreeCPU{}
	for _, r := range rows {
		if r.pid == root || r.pgid == root || descendsFrom(parent, r.pid, root) {
			t[r.pid] = r.cpu
		}
	}
	return t
}

func descendsFrom(parent map[int]int, pid, root int) bool {
	for p, hops := pid, 0; hops < 64; hops++ {
		pp, ok := parent[p]
		if !ok || pp <= 1 {
			return false
		}
		if pp == root {
			return true
		}
		p = pp
	}
	return false
}
