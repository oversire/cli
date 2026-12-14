package prices

import (
	"testing"

	"github.com/oversire/cli/wire"
)

func sub(day int) wire.AccountPricing {
	fee := 200.0
	return wire.AccountPricing{Account: "claude:personal", Kind: wire.PricingSubscription, Fee: &fee, RenewDay: &day}
}

func TestPeriodRenewDay(t *testing.T) {
	z := berlin(t)
	check := func(p wire.AccountPricing, at, since, until string) {
		t.Helper()
		s, u := Period(p, day(at, z), z)
		if !s.Equal(day(since, z)) || !u.Equal(day(until, z)) {
			t.Errorf("%s: %s to %s, want %s to %s", at, s.In(z), u.In(z), since, until)
		}
	}
	check(sub(3), "2026-12-14 12:00", "2026-12-03 00:00", "2027-01-03 00:00")
	check(sub(3), "2026-12-02 23:59", "2026-11-03 00:00", "2026-12-03 00:00")
	check(sub(3), "2026-12-03 00:00", "2026-12-03 00:00", "2027-01-03 00:00")
	check(sub(31), "2027-02-10 12:00", "2027-01-31 00:00", "2027-02-28 00:00")
	check(sub(31), "2027-02-28 12:00", "2027-02-28 00:00", "2027-03-31 00:00")
	check(sub(31), "2028-02-29 12:00", "2028-02-29 00:00", "2028-03-31 00:00")
	check(sub(31), "2028-03-10 12:00", "2028-02-29 00:00", "2028-03-31 00:00")
	month, d := 3, 15
	yearly := wire.AccountPricing{Kind: wire.PricingSubscription, Period: wire.PeriodYearly, RenewMonth: &month, RenewDay: &d}
	check(yearly, "2026-12-14 12:00", "2026-03-15 00:00", "2027-03-15 00:00")
	check(yearly, "2027-02-01 12:00", "2026-03-15 00:00", "2027-03-15 00:00")
	check(wire.AccountPricing{Kind: wire.PricingCard}, "2026-12-14 12:00", "2026-12-01 00:00", "2027-01-01 00:00")
	check(wire.AccountPricing{Kind: wire.PricingNone}, "2026-02-14 12:00", "2026-02-01 00:00", "2026-03-01 00:00")
	check(wire.AccountPricing{Kind: wire.PricingSubscription}, "2026-12-14 12:00", "2026-12-01 00:00", "2027-01-01 00:00")
}
