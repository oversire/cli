package store

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// Space gives the bytes that the user can write in the file system of dir, and the size of the file system.
func Space(dir string) (free, total uint64, err error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, fmt.Errorf("store: free space of %s: %w", dir, err)
	}
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, nil); err != nil {
		return 0, 0, fmt.Errorf("store: free space of %s: %w", dir, err)
	}
	return free, total, nil
}

// Free gives the bytes that the user can write in the file system of dir.
func Free(dir string) (uint64, error) {
	free, _, err := Space(dir)
	return free, err
}
