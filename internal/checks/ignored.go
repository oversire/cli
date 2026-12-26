package checks

import "time"

// IgnoredFailure is a record of ignored-failures (store.json $defs.IgnoredFailure): a failed or stuck run that the
// status light does not count. The id is the run URL, #, and the attempt, with #stuck for a run that is not completed.
type IgnoredFailure struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}
