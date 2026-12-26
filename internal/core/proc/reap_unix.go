//go:build !windows

package proc

import (
	"errors"
	"syscall"
)

// reaped waits for pid with no block. It is true when the child ended or is not a child of this process.
func reaped(pid int) bool {
	var ws syscall.WaitStatus
	got, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
	return got == pid || errors.Is(err, syscall.ECHILD)
}
