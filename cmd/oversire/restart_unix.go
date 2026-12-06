//go:build !windows

package main

import (
	"os"
	"syscall"
)

// restart replaces this process with the new binary. The pid stays, so the service sees no exit.
// The children of this image stay children of the new image. Its Reaper waits for them.
func restart(exe string) error {
	return syscall.Exec(exe, os.Args, os.Environ())
}
