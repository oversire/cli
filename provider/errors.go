package provider

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// The kinds of an Error. Test with errors.Is, and read the details with errors.As(err, *Error).
var (
	ErrUnauthorized = errors.New("The token is not valid")
	ErrForbidden    = errors.New("No access")
	ErrNotFound     = errors.New("Not found")
	ErrRateLimited  = errors.New("Rate limit hit")
	ErrUnsupported  = errors.New("Not supported")
	ErrTransport    = errors.New("No answer from the vendor")
	ErrDecoding     = errors.New("Bad answer")
	ErrVendor       = errors.New("The vendor refused the call")
	ErrStale        = errors.New("The item changed after you read it")
	ErrTooLarge     = errors.New("The file is too large")
	ErrHash         = errors.New("The bytes have a different hash")
	ErrOtherBatch   = errors.New("The id is that of a batch with other calls")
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

func Decoding(what string) error {
	return &Error{Kind: ErrDecoding, Message: ErrDecoding.Error() + ": " + what}
}

// StatusError maps an HTTP status. It gives nil for 2xx and 304. Only an ErrVendor keeps message.
func StatusError(status int, h http.Header, message string) error {
	switch {
	case status >= 200 && status < 300, status == http.StatusNotModified:
		return nil
	case status == http.StatusUnauthorized:
		return &Error{Kind: ErrUnauthorized}
	case status == http.StatusForbidden:
		return &Error{Kind: ErrForbidden}
	case status == http.StatusNotFound:
		return &Error{Kind: ErrNotFound}
	case status == http.StatusTooManyRequests:
		return RateLimited(retryAfter(h))
	}
	return Vendor(strconv.Itoa(status), message)
}

// retryAfter gives 0 when the header has no number of seconds.
func retryAfter(h http.Header) time.Duration {
	seconds, _ := strconv.Atoi(h.Get("Retry-After"))
	return time.Duration(max(seconds, 0)) * time.Second
}

// Code gives "" when err has no code.
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
