package enhance

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/wire"
)

const (
	reviewKind  = "enhance-review"
	writtenKind = "enhance-written" // the app reads this mark
	keep        = 200
	// timeout is the most work time of one run. The time that a question waits does not count.
	timeout  = 30 * time.Minute
	interval = 30 * time.Second
	replyMax = 8000
	noResult = "The agent sent no result that OverSire can read."

	stateRunning = "running"
	stateReady   = "ready"
	stateFailed  = "failed"
	stateApplied = "applied"
)

// review is the body of the ai-outputs record of kind enhance-review.
type review struct {
	Subject  string              `json:"subject"` // the part of the start key: the item key, else the intake id
	Project  string              `json:"project"`
	Intake   string              `json:"intake,omitempty"` // the intake item id
	Title    string              `json:"title"`
	State    string              `json:"state"`
	Result   *wire.EnhanceResult `json:"result,omitempty"`
	Original string              `json:"original,omitempty"` // the description at the start; empty when the record is too long
	Reply    string              `json:"reply,omitempty"`    // failed: the last text of the agent
	Error    string              `json:"error,omitempty"`
	At       time.Time           `json:"at"` // running: the start of the turn. Else its end
}

// Follow saves the result of each run at the end of its turn, until ctx ends.
func (e *Enhance) Follow(ctx context.Context) error {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		e.Check(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// Check looks at each run one time.
func (e *Enhance) Check(ctx context.Context) {
	if !e.o.Owns() {
		return
	}
	records, err := e.records()
	if err != nil {
		e.o.Log.Warn("enhance: read the results", "err", err) //nolint:sloglint // the line stays as it was
		return
	}
	for _, rec := range records {
		if rec.State != stateRunning {
			continue
		}
		turn, done := e.turns.Ended(ctx, keyPrefix+rec.Subject, rec.At, 0, timeout)
		if !done {
			continue
		}
		// The read of a session takes time: the user can start a new run, and the home can move.
		if cur, ok := e.record(rec.Subject); !ok || !cur.At.Equal(rec.At) || cur.State != stateRunning || !e.o.Owns() {
			continue
		}
		rec.At, rec.State, rec.Error = e.now(), stateFailed, turn.Failure
		if turn.Failure == "" {
			rec.Error, rec.Reply = noResult, app.Clip(cmp.Or(turn.Text, turn.Last), replyMax)
			for _, text := range []string{turn.Text, turn.Last} {
				if result, ok := parseResult(text); ok {
					rec.State, rec.Result, rec.Error, rec.Reply = stateReady, &result, "", ""
					break
				}
			}
		}
		if err := e.put(rec); err != nil {
			e.o.Log.Warn("enhance: save the result", "item", rec.Subject, "err", err) //nolint:sloglint // the line stays as it was
		}
	}
}

func (e *Enhance) records() ([]review, error) {
	bodies, err := e.o.Reviews.Bodies(reviewKind)
	var out []review
	for _, raw := range bodies {
		var r review
		if json.Unmarshal(raw, &r) == nil {
			out = append(out, r)
		}
	}
	return out, err
}

func (e *Enhance) record(subject string) (review, bool) {
	var r review
	_, ok := e.o.Reviews.Body(reviewKind, subject, &r)
	return r, ok
}

// put writes a record. A record that is too long loses the reply, then the original text, then the result.
func (e *Enhance) put(r review) error {
	cuts := []func(){
		func() { r.Reply = "" },
		func() { r.Original = "" },
		func() { r.Result, r.State, r.Error = nil, stateFailed, "The result is too long." },
	}
	for {
		err := e.o.Reviews.Put(reviewKind, r.Subject, "", r, keep)
		var invalid *fleet.InvalidError
		if !errors.As(err, &invalid) || len(cuts) == 0 {
			return err
		}
		cuts[0]()
		cuts = cuts[1:]
	}
}

// now is the time of a record, to the second.
func (e *Enhance) now() time.Time { return e.o.Now().UTC().Truncate(time.Second) }
