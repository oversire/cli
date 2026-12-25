// Package providertest checks an adapter with recorded answers or with fakes. Only test files import it.
package providertest

import (
	"context"
	"errors"
	"fmt"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// Scenario is what the factory of Provider sets up.
type Scenario string

const (
	Normal       Scenario = "normal"
	Unauthorized Scenario = "unauthorized" // the vendor refuses the token
)

// eventSchema is the x-oversire-schema of provider-event.json.
const eventSchema = 1

// report collects the problems of one suite.
type report struct{ problems []error }

func (r *report) expect(ok bool, format string, a ...any) {
	if !ok {
		r.problems = append(r.problems, fmt.Errorf(format, a...))
	}
}

// step records the error of a call. It gives false when the call failed.
func (r *report) step(name string, err error) bool {
	r.expect(err == nil, "%s: %w", name, err)
	return err == nil
}

func (r *report) unsupported(name string, err error, c provider.Capability) {
	var e *provider.Error
	ok := errors.As(err, &e) && e.Kind == provider.ErrUnsupported && e.Capability == c
	r.expect(ok, "%s gave %v, not Unsupported(%s)", name, err, c)
}

func (r *report) flags(p provider.Provider) {
	if err := provider.CheckFlags(p); err != nil {
		r.problems = append(r.problems, err)
	}
}

func (r *report) err() error { return errors.Join(r.problems...) }

// events checks the events of one poll. seen holds the ids of the polls before.
func (r *report) events(p provider.Provider, events []wire.ProviderEvent, seen map[string]bool) {
	for _, e := range events {
		r.expect(e.Provider == p.ID() && e.Account == p.Account(), "event %s has the wrong provider or account", e.ID)
		r.expect(e.Schema == eventSchema, "event %s has schema %d", e.ID, e.Schema)
		r.expect(!seen[e.ID], "the event id %s repeats", e.ID)
		seen[e.ID] = true
	}
}

// Provider checks the base interface. Each suite gives all problems in one error, nil when the adapter passes.
// mk makes a code host or CI account with one repo in Values["repos"]. For Unauthorized it gives nil when the vendor
// has no token.
func Provider(ctx context.Context, mk func(Scenario) (provider.Provider, error)) error {
	r := &report{}
	p, err := mk(Normal)
	if !r.step("make(normal)", err) {
		return r.err()
	}
	r.flags(p)
	r.expect(p.Account().Provider == p.ID(), "the account provider %s is not the id %s", p.Account().Provider, p.ID())
	policy := p.PollPolicy()
	r.expect(policy.MinInterval > 0 && policy.RequestsPerHour > 0, "the poll policy allows no polls")

	me, err := p.Probe(ctx)
	if r.step("probe", err) {
		r.expect(me.Person.ID != "", "probe gave a person with no id")
	}
	seen := map[string]bool{}
	first, err := p.Poll(ctx, "")
	if r.step("first poll", err) {
		r.events(p, first.Events, seen)
		next, err := p.Poll(ctx, first.Cursor)
		if r.step("poll with a cursor", err) {
			r.events(p, next.Events, seen)
		}
	}

	bad, err := mk(Unauthorized)
	if !r.step("make(unauthorized)", err) || bad == nil {
		return r.err()
	}
	_, err = bad.Probe(ctx)
	r.expect(errors.Is(err, provider.ErrUnauthorized), "probe with a refused token gave %v", err)
	_, err = bad.Poll(ctx, "")
	r.expect(err != nil, "poll with a refused token gave no error")
	return r.err()
}
