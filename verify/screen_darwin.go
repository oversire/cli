package verify

import (
	"context"
	"os/exec"
	"time"
)

// readScreenLock asks ioreg if the screen is locked. An error gives lockUnknown.
func readScreenLock(ctx context.Context) screenLock {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-n", "Root", "-d1", "-a").Output()
	if err != nil {
		return lockUnknown
	}
	return screenLockIn(out)
}
