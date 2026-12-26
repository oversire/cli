package app

import (
	"errors"
	"fmt"
)

// Kind says why a call is refused.
type Kind int

const (
	NotFound Kind = iota + 1
	Conflict
	Invalid
	// Unavailable says that the daemon cannot do the call now: a part is missing on the
	// machine, or it is busy.
	Unavailable
)

func (k Kind) String() string {
	switch k {
	case NotFound:
		return "notFound"
	case Conflict:
		return "conflict"
	case Invalid:
		return "invalid"
	case Unavailable:
		return "unavailable"
	}
	return fmt.Sprintf("RefusalKind(%d)", int(k))
}

// Of tells if err is a Refusal of kind k.
func (k Kind) Of(err error) bool {
	var r *Refusal
	return errors.As(err, &r) && r.Kind == k
}

// Refusal is an error that the caller can fix.
type Refusal struct {
	Kind Kind
	Text string
}

func (e *Refusal) Error() string { return e.Text }

// Refuse makes a Refusal with a formatted text.
func Refuse(k Kind, format string, a ...any) *Refusal {
	return &Refusal{Kind: k, Text: fmt.Sprintf(format, a...)}
}
