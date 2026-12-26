package verify

import (
	"context"
	"time"

	"github.com/oversire/cli/internal/core/proc"
)

// readScreenLock asks ioreg if the screen is locked. An error gives lockUnknown.
func readScreenLock(ctx context.Context) screenLock {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := proc.Output(ctx, "", nil, "/usr/sbin/ioreg", "-n", "Root", "-d1", "-a")
	if err != nil {
		return lockUnknown
	}
	return screenLockIn([]byte(out))
}
