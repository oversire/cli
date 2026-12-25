package store

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// Free gives the bytes that the user can write in the file system of dir.
func Free(dir string) (uint64, error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, fmt.Errorf("store: free space of %s: %w", dir, err)
	}
	var free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, nil, nil); err != nil {
		return 0, fmt.Errorf("store: free space of %s: %w", dir, err)
	}
	return free, nil
}
