package checks

import "time"

// Collection ignored-failures. The id is the run URL, #, and the attempt.
//
// Go-only: a failed or stuck run that the status light does not count. #stuck ends the id of a run
// that is not completed.
//
//contract:store
type IgnoredFailure struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}
