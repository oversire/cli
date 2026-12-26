//go:build darwin || linux

package store

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Space gives the bytes that the user can write in the file system of dir, and the size of the file system.
func Space(dir string) (free, total uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, fmt.Errorf("store: free space of %s: %w", dir, err)
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), nil
}

// Free gives the bytes that the user can write in the file system of dir.
func Free(dir string) (uint64, error) {
	free, _, err := Space(dir)
	return free, err
}
