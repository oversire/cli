package proc

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Children lists the direct children of pid.
func Children(pid int) ([]Child, error) {
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	var out []Child
	for _, s := range stats {
		b, err := os.ReadFile(s)
		if err != nil {
			continue // the process ended
		}
		line := string(b)
		open, end := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
		if open < 0 || end < open {
			continue
		}
		f := strings.Fields(line[end+1:]) // state, ppid, ...
		if len(f) < 2 || f[1] != strconv.Itoa(pid) {
			continue
		}
		id, _ := strconv.Atoi(strings.TrimSpace(line[:open]))
		out = append(out, Child{PID: id, Name: line[open+1 : end]})
	}
	return out, nil
}
