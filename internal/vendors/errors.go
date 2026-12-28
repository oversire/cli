package vendors

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// The kinds of an Error. Test with errors.Is, and read the details with errors.As(err, *Error).
var (
	ErrUnauthorized = errors.New("The token is not valid")                     //nolint:staticcheck // a person reads the text
	ErrForbidden    = errors.New("No access")                                  //nolint:staticcheck // a person reads the text
	ErrNotFound     = errors.New("Not found")                                  //nolint:staticcheck // a person reads the text
	ErrRateLimited  = errors.New("Rate limit hit")                             //nolint:staticcheck // a person reads the text
	ErrUnsupported  = errors.New("Not supported")                              //nolint:staticcheck // a person reads the text
	ErrTransport    = errors.New("No answer from the vendor")                  //nolint:staticcheck // a person reads the text
	ErrDecoding     = errors.New("Bad answer")                                 //nolint:staticcheck // a person reads the text
	ErrVendor       = errors.New("The vendor refused the call")                //nolint:staticcheck // a person reads the text
	ErrStale        = errors.New("The item changed after you read it")         //nolint:staticcheck // a person reads the text
	ErrTooLarge     = errors.New("The file is too large")                      //nolint:staticcheck // a person reads the text
	ErrHash         = errors.New("The bytes have a different hash")            //nolint:staticcheck // a person reads the text
	ErrOtherBatch   = errors.New("The id is that of a batch with other calls") //nolint:staticcheck // a person reads the text
)

const (
	CodeIntakeOff     = "intake_off"               // the project has its intake off
	CodePendingIntake = "WORK_ITEM_PENDING_INTAKE" // the item is in the intake and has no item page
)

// Error is the error of each adapter.
type Error struct {
	Kind       error // one of the Err values
	Code       string
	Message    string
	Capability Capability    // with ErrUnsupported
	RetryAfter time.Duration // with ErrRateLimited; 0: not known
}

func (e *Error) Error() string {
	switch {
	case e.Message != "":
		return e.Message
	case e.Capability != "":
		return e.Kind.Error() + ": " + string(e.Capability)
	}
	return e.Kind.Error()
}

func (e *Error) Unwrap() error { return e.Kind }

func Unsupported(c Capability) error { return &Error{Kind: ErrUnsupported, Capability: c} }

func RateLimited(after time.Duration) error { return &Error{Kind: ErrRateLimited, RetryAfter: after} }

func Vendor(code, message string) error {
	return &Error{Kind: ErrVendor, Code: code, Message: message}
}

// Transport keeps context.Canceled as it is: a canceled call is not a fault of the vendor.
func Transport(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	return &Error{Kind: ErrTransport, Message: err.Error()}
}

// StatusError maps an HTTP status. It gives nil for 2xx and 304. retryAfter is for a 429. Only an ErrVendor keeps
// message.
func StatusError(status int, retryAfter time.Duration, message string) error {
	switch {
	case status >= 200 && status < 300, status == 304:
		return nil
	case status == 401:
		return &Error{Kind: ErrUnauthorized}
	case status == 403:
		return &Error{Kind: ErrForbidden}
	case status == 404:
		return &Error{Kind: ErrNotFound}
	case status == 429:
		return RateLimited(retryAfter)
	}
	return Vendor(strconv.Itoa(status), message)
}

func Decoding(what string) error {
	return &Error{Kind: ErrDecoding, Message: ErrDecoding.Error() + ": " + what}
}

// NoAnswer tells that a vendor did not answer a call: a failed connection, a rate limit, a time limit or a status of
// 500 or more. Each other error is a refusal. A canceled call is neither.
func NoAnswer(err error) bool {
	if errors.Is(err, ErrTransport) || errors.Is(err, ErrRateLimited) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	status, _ := strconv.Atoi(Code(err))
	return status >= 500
}

// Code gives "" when err has no code.
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
