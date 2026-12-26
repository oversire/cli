package vendors

import (
	"strconv"
	"time"
)

// RetryAfter reads the value of a Retry-After header in seconds. 0: no wait.
func RetryAfter(value string) time.Duration {
	seconds, _ := strconv.Atoi(value)
	return time.Duration(max(seconds, 0)) * time.Second
}
