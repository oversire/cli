package fleet

import "errors"

// Errors of the group and of the join flows. internal/server gives the HTTP status of each one.
var (
	ErrNoGroup     = errors.New("group: this machine has no group")
	ErrOtherGroup  = errors.New("group: the roster is of another group")
	ErrRemoved     = errors.New("group: this machine was removed from the group")
	ErrNotFound    = errors.New("group: no such machine or device")
	ErrSelf        = errors.New("group: this machine cannot remove itself")
	ErrConflict    = errors.New("group: a rotate on a machine with a lower name wins")
	ErrDaemonLeave = errors.New("group: a daemon leaves through group remove on a member")
	ErrNotHome     = errors.New("group: that machine is not the home")
	ErrBadCode     = errors.New("group: the code is not valid or was used")
	ErrExpired     = errors.New("group: the request expired")
	ErrDenied      = errors.New("group: the request was denied")
	ErrRate        = errors.New("group: too many requests, try again in one minute")
	ErrBusy        = errors.New("group: too many open join requests")
	ErrInGroup     = errors.New("group: this machine is in a group with other machines; remove it there first")
	ErrDecided     = errors.New("group: the request has a decision")
	ErrBadInput    = errors.New("group: the request body is not valid")
)

// Errors of the leases.
var (
	ErrLeaseHeld = errors.New("another holder has the lease")
	ErrNotHolder = errors.New("the caller does not hold the lease")
	ErrBadLease  = errors.New("the lease request is not valid")
)

// HomeRefusal refuses a change of the home. Its JSON is the body of the 409 answer.
type HomeRefusal struct {
	Text string `json:"error"`
	Home string `json:"home"`
}

func (e *HomeRefusal) Error() string { return e.Text }

// CopyError is the error of a copy of the state to the new home. The home does not change.
type CopyError struct{ Err error }

func (e *CopyError) Error() string { return e.Err.Error() }

func (e *CopyError) Unwrap() error { return e.Err }
