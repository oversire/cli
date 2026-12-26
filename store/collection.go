package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/oversire/cli/wire"
)

// ErrStale tells that another write of the record came between.
var ErrStale = errors.New("stale")

// InvalidError tells that a record breaks the contract or is too large. Text is for the user.
type InvalidError struct{ Text string }

func (e *InvalidError) Error() string { return e.Text }

// Collection reads and writes the records of one collection of the log.
type Collection[T any] struct {
	log    *OpLog
	name   string
	device func() string
}

// NewCollection gives the collection name of l. device gives the writer of the ops.
func NewCollection[T any](l *OpLog, name string, device func() string) Collection[T] {
	return Collection[T]{log: l, name: name, device: device}
}

// All gives the live records by id. A record that does not decode is not in the map.
func (c Collection[T]) All() (map[string]T, error) {
	recs, err := c.log.Records(c.name)
	if err != nil {
		return nil, err
	}
	out := make(map[string]T, len(recs))
	for id, rec := range recs {
		var v T
		if err := json.Unmarshal(rec, &v); err != nil {
			slog.Warn("store: a record does not decode", "collection", c.name, "id", id)
			continue
		}
		out[id] = v
	}
	return out, nil
}

// Get gives one record. ok tells that the record is there, also when it does not decode. err is then set.
func (c Collection[T]) Get(id string) (v T, ok bool, err error) {
	rec, ok, err := c.log.Record(c.name, id)
	if err != nil || !ok {
		return v, false, err
	}
	err = json.Unmarshal(rec, &v)
	return v, true, err
}

// Put writes the record v. It gives ErrStale or *InvalidError.
func (c Collection[T]) Put(id string, v T) error {
	rec, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.write(id, wire.StorePut, rec)
}

// Delete removes the record.
func (c Collection[T]) Delete(id string) error { return c.write(id, wire.StoreDelete, nil) }

func (c Collection[T]) write(id string, kind wire.StoreOpKind, rec json.RawMessage) error {
	device := c.device()
	hlc, err := c.log.nextHLC(c.name, id, device)
	if err != nil {
		return err
	}
	op := wire.StoreOp{Schema: wire.StoreSchema, Collection: c.name, ID: id, Op: kind, Record: rec, HLC: hlc, Device: device}
	if err := cmp.Or(c.log.check(op, "op"), hubWrites(op, "op")); err != nil {
		return &InvalidError{strings.TrimPrefix(err.Error(), "op.record")}
	}
	res, err := c.log.Apply([]wire.StoreOp{op})
	if err == nil && len(res.Accepted) == 0 {
		return ErrStale
	}
	return err
}
