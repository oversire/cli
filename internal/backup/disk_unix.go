//go:build !windows

package backup

import (
	"os"
	"syscall"
)

// sameDisk tells if a and b are on one file system.
func sameDisk(a, b string) bool {
	device := func(path string) (any, bool) {
		info, err := os.Stat(path)
		if err != nil {
			return nil, false
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return nil, false
		}
		return st.Dev, true
	}
	x, okx := device(a)
	y, oky := device(b)
	return okx && oky && x == y
}
