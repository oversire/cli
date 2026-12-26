package prices

import (
	"time"

	"github.com/oversire/cli/internal/usage"
)

// Period gives the period of p that holds t, in UTC. A subscription renews at 00:00 of its renew day in zone. A renew
// day after the last day of a month uses the last day. A yearly period also has a renew month.
// The kinds card and none have the calendar month of t in zone.
func Period(p usage.AccountPricing, t time.Time, zone *time.Location) (since, until time.Time) {
	if zone == nil {
		zone = time.UTC
	}
	t = t.In(zone)
	if p.Kind != usage.PricingSubscription {
		since = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, zone)
		return since.UTC(), since.AddDate(0, 1, 0).UTC()
	}
	day := 1
	if p.RenewDay != nil {
		day = *p.RenewDay
	}
	if p.Period == usage.PeriodYearly {
		month := 1
		if p.RenewMonth != nil {
			month = *p.RenewMonth
		}
		since = renewAt(t.Year(), time.Month(month), day, zone)
		if since.After(t) {
			since = renewAt(t.Year()-1, time.Month(month), day, zone)
		}
		return since.UTC(), renewAt(since.In(zone).Year()+1, time.Month(month), day, zone).UTC()
	}
	since = renewAt(t.Year(), t.Month(), day, zone)
	if since.After(t) {
		since = renewAt(t.Year(), t.Month()-1, day, zone)
	}
	s := since.In(zone)
	return since.UTC(), renewAt(s.Year(), s.Month()+1, day, zone).UTC()
}

// renewAt gives 00:00 of day in the month, with the day cut to the last day of that month. The month can be 0 or 13.
func renewAt(year int, month time.Month, day int, zone *time.Location) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, zone)
	last := first.AddDate(0, 1, -1).Day()
	return time.Date(first.Year(), first.Month(), min(day, last), 0, 0, 0, 0, zone)
}
