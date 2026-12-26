package agentaccount

import "time"

const (
	maxSamples  = 60
	sampleEvery = time.Minute
	rateSpan    = time.Hour
	rateMinSpan = 10 * time.Minute
	resetSlack  = time.Minute // a vendor can give a resetsAt that moves by some seconds between reads
)

type sample struct {
	At   time.Time `json:"at"`
	Used float64   `json:"used"`
}

// window is the use history of one window of one account.
type window struct {
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	Samples  []sample   `json:"samples"`
}

// add keeps s when it is 1 min or more after the last sample. A new resetsAt starts a new history.
func (w *window) add(s sample, resetsAt *time.Time) {
	if !sameReset(w.ResetsAt, resetsAt) {
		w.Samples = nil
	}
	w.ResetsAt = resetsAt
	if n := len(w.Samples); n > 0 && s.At.Sub(w.Samples[n-1].At) < sampleEvery {
		return
	}
	w.Samples = append(w.Samples, s)
	if n := len(w.Samples); n > maxSamples {
		w.Samples = append([]sample(nil), w.Samples[n-maxSamples:]...)
	}
}

// FullAt estimates when the window is full at the rate of the last 60 min. It is ReachAt for 100%.
func FullAt(s []sample, resetsAt *time.Time, now time.Time) *time.Time {
	return ReachAt(s, 100, resetsAt, now)
}

// ReachAt estimates when the use reaches target percent at the rate of the last 60 min. Nil without a rising use
// over 10 min or more, when target is at or below the last use, or when the time is past resetsAt or before now.
func ReachAt(s []sample, target float64, resetsAt *time.Time, now time.Time) *time.Time {
	var recent []sample
	for _, x := range s {
		if !x.At.Before(now.Add(-rateSpan)) {
			recent = append(recent, x)
		}
	}
	if len(recent) < 2 {
		return nil
	}
	first, last := recent[0], recent[len(recent)-1]
	span := last.At.Sub(first.At)
	if span < rateMinSpan || last.Used <= first.Used {
		return nil
	}
	rate := (last.Used - first.Used) / float64(span)
	at := last.At.Add(time.Duration((target - last.Used) / rate))
	if t := at.Truncate(time.Minute); !t.Equal(at) {
		at = t.Add(time.Minute)
	}
	if at.Before(now) || (resetsAt != nil && at.After(*resetsAt)) {
		return nil
	}
	at = at.UTC()
	return &at
}

// sameReset is true when both are absent, or both are within resetSlack.
func sameReset(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	d := a.Sub(*b)
	return d <= resetSlack && d >= -resetSlack
}

// historyKey and the crossing key: <account>|<window ref>.
func historyKey(account, ref string) string { return account + "|" + ref }
