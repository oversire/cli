//go:build !darwin

package verify

import "context"

// readScreenLock knows the lock state only on macOS.
func readScreenLock(context.Context) screenLock { return lockUnknown }
