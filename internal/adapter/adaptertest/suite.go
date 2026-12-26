// Package adaptertest checks an adapter with recorded answers. Only test files and providertest import it.
package adaptertest

import (
	"context"
	"errors"
	"fmt"

	"github.com/oversire/cli/internal/vendors"
)

// Scenario is what the factory of Provider sets up.
type Scenario string

const (
	Normal       Scenario = "normal"
	Unauthorized Scenario = "unauthorized" // the vendor refuses the token
)

// eventSchema is the x-oversire-schema of provider-event.json.
const eventSchema = 1

// Report collects the problems of one suite.
type Report struct{ problems []error }

func (r *Report) Expect(ok bool, format string, a ...any) {
	if !ok {
		r.problems = append(r.problems, fmt.Errorf(format, a...))
	}
}

// Step records the error of a call. It gives false when the call failed.
func (r *Report) Step(name string, err error) bool {
	r.Expect(err == nil, "%s: %w", name, err)
	return err == nil
}

func (r *Report) Unsupported(name string, err error, c vendors.Capability) {
	var e *vendors.Error
	ok := errors.As(err, &e) && e.Kind == vendors.ErrUnsupported && e.Capability == c
	r.Expect(ok, "%s gave %v, not Unsupported(%s)", name, err, c)
}

// Add keeps err as a problem. nil adds nothing.
func (r *Report) Add(err error) {
	if err != nil {
		r.problems = append(r.problems, err)
	}
}

func (r *Report) Err() error { return errors.Join(r.problems...) }

// events checks the events of one poll. seen holds the ids of the polls before.
func (r *Report) events(p vendors.Adapter, events []vendors.ProviderEvent, seen map[string]bool) {
	for _, e := range events {
		r.Expect(e.Provider == p.ID() && e.Account == p.Account(), "event %s has the wrong provider or account", e.ID)
		r.Expect(e.Schema == eventSchema, "event %s has schema %d", e.ID, e.Schema)
		r.Expect(!seen[e.ID], "the event id %s repeats", e.ID)
		seen[e.ID] = true
	}
}

// Provider checks the base interface. Each suite gives all problems in one error, nil when the adapter passes.
// mk makes a code host or CI account with one repo in Values["repos"]. For Unauthorized it gives nil when the vendor
// has no token.
func Provider(ctx context.Context, mk func(Scenario) (vendors.Adapter, error)) error {
	r := &Report{}
	p, err := mk(Normal)
	if !r.Step("make(normal)", err) {
		return r.Err()
	}
	r.Expect(p.Account().Provider == p.ID(), "the account provider %s is not the id %s", p.Account().Provider, p.ID())
	policy := p.PollPolicy()
	r.Expect(policy.MinInterval > 0 && policy.RequestsPerHour > 0, "the poll policy allows no polls")

	me, err := p.Probe(ctx)
	if r.Step("probe", err) {
		r.Expect(me.Person.ID != "", "probe gave a person with no id")
	}
	seen := map[string]bool{}
	first, err := p.Poll(ctx, "")
	if r.Step("first poll", err) {
		r.events(p, first.Events, seen)
		next, err := p.Poll(ctx, first.Cursor)
		if r.Step("poll with a cursor", err) {
			r.events(p, next.Events, seen)
		}
	}

	bad, err := mk(Unauthorized)
	if !r.Step("make(unauthorized)", err) || bad == nil {
		return r.Err()
	}
	_, err = bad.Probe(ctx)
	r.Expect(errors.Is(err, vendors.ErrUnauthorized), "probe with a refused token gave %v", err)
	_, err = bad.Poll(ctx, "")
	r.Expect(err != nil, "poll with a refused token gave no error")
	return r.Err()
}
