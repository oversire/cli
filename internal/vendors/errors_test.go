package vendors_test

import (
	"errors"
	"testing"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

func TestStatusError(t *testing.T) {
	for _, c := range []struct {
		status int
		retry  string
		kind   error
		after  time.Duration
		code   string
	}{
		{status: 200},
		{status: 304},
		{status: 401, kind: vendors.ErrUnauthorized},
		{status: 403, kind: vendors.ErrForbidden},
		{status: 404, kind: vendors.ErrNotFound},
		{status: 429, kind: vendors.ErrRateLimited},
		{status: 429, retry: "30", kind: vendors.ErrRateLimited, after: 30 * time.Second},
		{status: 500, kind: vendors.ErrVendor, code: "500"},
	} {
		err := vendors.StatusError(c.status, vendors.RetryAfter(c.retry), "boom")
		if c.kind == nil {
			if err != nil {
				t.Errorf("%d: %v", c.status, err)
			}
			continue
		}
		var e *vendors.Error
		if !errors.Is(err, c.kind) || !errors.As(err, &e) || e.RetryAfter != c.after || vendors.Code(err) != c.code {
			t.Errorf("%d %q: %#v", c.status, c.retry, err)
		}
	}
}
