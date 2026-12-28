package vendors_test

import (
	"context"
	"errors"
	"fmt"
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

func TestNoAnswer(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{vendors.Transport(errors.New("connection refused")), true},
		{vendors.RateLimited(time.Minute), true},
		{fmt.Errorf("call: %w", context.DeadlineExceeded), true},
		{vendors.StatusError(502, 0, "bad gateway"), true},
		{vendors.Transport(context.Canceled), false},
		{vendors.StatusError(404, 0, ""), false},
		{vendors.Vendor("422", "no such state"), false},
		{vendors.Vendor("validation", "a sub-item cannot have sub-items."), false},
	} {
		if got := vendors.NoAnswer(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}
