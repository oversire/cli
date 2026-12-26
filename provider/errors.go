package provider

import "github.com/oversire/cli/internal/vendors"

// The kinds of an Error. Test with errors.Is, and read the details with errors.As(err, *Error).
var (
	ErrUnauthorized = vendors.ErrUnauthorized
	ErrForbidden    = vendors.ErrForbidden
	ErrNotFound     = vendors.ErrNotFound
	ErrRateLimited  = vendors.ErrRateLimited
	ErrUnsupported  = vendors.ErrUnsupported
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
	Code        = vendors.Code
)

// Error is the error of each adapter.
type Error = vendors.Error
