package provider

import "github.com/oversire/cli/internal/vendors"

// The kinds of an Error. Test with errors.Is, and read the details with errors.As(err, *Error).
var (
	ErrUnauthorized = vendors.ErrUnauthorized
	ErrForbidden    = vendors.ErrForbidden
	ErrNotFound     = vendors.ErrNotFound
	ErrUnsupported  = vendors.ErrUnsupported

	RateLimited = vendors.RateLimited
	Vendor      = vendors.Vendor
	Transport   = vendors.Transport
)

// Error is the error of each adapter.
type Error = vendors.Error
