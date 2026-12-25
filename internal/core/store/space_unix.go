//go:build darwin || linux

package store

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Free gives the bytes that the user can write in the file system of dir.
func Free(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("store: free space of %s: %w", dir, err)
	}
	return st.Bavail * uint64(st.Bsize), nil
}
