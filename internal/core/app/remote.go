package app

import "errors"

// ErrDown is the error of a call to a different machine that got no answer.
var ErrDown = errors.New("no answer")

// RemoteError is an answer of a different machine that is not 2xx.
type RemoteError struct {
	Code   int
	Status string // for example "403 Forbidden"
}

func (e *RemoteError) Error() string { return "the answer is " + e.Status }
