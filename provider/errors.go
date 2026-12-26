package provider

import (
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

// The kinds of an Error. Test with errors.Is, and read the details with errors.As(err, *Error).
var (
	ErrUnauthorized = vendors.ErrUnauthorized
	ErrForbidden    = vendors.ErrForbidden
	ErrNotFound     = vendors.ErrNotFound
	ErrRateLimited  = vendors.ErrRateLimited
	ErrUnsupported  = vendors.ErrUnsupported
	ErrTransport    = vendors.ErrTransport
	ErrDecoding     = vendors.ErrDecoding
	ErrVendor       = vendors.ErrVendor
	ErrStale        = vendors.ErrStale
	ErrTooLarge     = vendors.ErrTooLarge
	ErrHash         = vendors.ErrHash
	ErrOtherBatch   = vendors.ErrOtherBatch

	Unsupported = vendors.Unsupported
	RateLimited = vendors.RateLimited
	Vendor      = vendors.Vendor
	Transport   = vendors.Transport
	Decoding    = vendors.Decoding
	Code        = vendors.Code
)

const (
	CodeIntakeOff     = vendors.CodeIntakeOff
	CodePendingIntake = vendors.CodePendingIntake
)

// Error is the error of each adapter.
type Error = vendors.Error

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
