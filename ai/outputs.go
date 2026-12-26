package ai

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/wire"
)

// Outputs writes the AI results that the clients share (the store collection ai-outputs). The id and the form of a
// record are those of AIOutputBook of the app.
type Outputs struct {
	records fleet.Collection[wire.AIOutput]
	now     func() time.Time
}

func NewOutputs(c fleet.Collection[wire.AIOutput], now func() time.Time) *Outputs {
	return &Outputs{records: c, now: now}
}

func outputID(kind, subject string) string { return kind + ":" + subject }

// Put writes the result of a subject and keeps the newest keep records of the kind.
func (o *Outputs) Put(kind, subject, hash string, body any, keep int) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	id := outputID(kind, subject)
	rec := wire.AIOutput{ID: id, Kind: kind, Subject: subject, Hash: hash, Body: b, At: o.now().UTC().Truncate(time.Second)}
	if err := o.records.Put(id, rec); err != nil {
		return err
	}
	all, err := o.records.All()
	if err != nil {
		return err
	}
	delete(all, id)
	others := slices.DeleteFunc(slices.Collect(maps.Values(all)), func(r wire.AIOutput) bool { return r.Kind != kind })
	slices.SortFunc(others, func(a, b wire.AIOutput) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.ID, b.ID)) })
	for _, old := range others[min(len(others), keep-1):] {
		if err := o.records.Delete(old.ID); err != nil {
			return err
		}
	}
	return nil
}

// Body reads the body of the result of a subject into into. hash is that of the input of the result.
func (o *Outputs) Body(kind, subject string, into any) (hash string, ok bool) {
	rec, ok, err := o.records.Get(outputID(kind, subject))
	if err != nil || !ok || json.Unmarshal(rec.Body, into) != nil {
		return "", false
	}
	return rec.Hash, true
}

// Bodies gives the bodies of the results of a kind.
func (o *Outputs) Bodies(kind string) ([]json.RawMessage, error) {
	all, err := o.records.All()
	var out []json.RawMessage
	for _, r := range all {
		if r.Kind == kind {
			out = append(out, r.Body)
		}
	}
	return out, err
}

// Delete removes the result of a subject.
func (o *Outputs) Delete(kind, subject string) error {
	return o.records.Delete(outputID(kind, subject))
}
