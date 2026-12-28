package providertest_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
)

// scenario sets up a fake for Provider. fresh gives a fake and its Err field.
func scenario[T provider.Provider](fresh func() (T, *error)) func(providertest.Scenario) (provider.Provider, error) {
	return func(s providertest.Scenario) (provider.Provider, error) {
		p, err := fresh()
		if s == providertest.Unauthorized {
			*err = provider.ErrUnauthorized
		}
		return p, nil
	}
}

func TestCapabilities(t *testing.T) {
	for _, c := range []struct {
		p    provider.Provider
		want string
	}{
		{providertest.NewFakeTracker(), "attachments attachmentsRead block dates epicHealth epics estimate intake intakeCreate itemKeys itemSearch " +
			"labels links priority projectSettings projectSettingsEdit relations subItems timeline"},
		{providertest.NewFakeCodeHost(), "changeActions changeFiles changeSearch collaborators commitChecks deleteBranch openChange owners repoWebhooks"},
		{providertest.NewFakeCI(), "cancel commitPolling dispatch gates logs rerun rerunJob"},
	} {
		var got []string
		for _, x := range provider.Capabilities(c.p) {
			got = append(got, string(x))
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s: %s", c.p.ID(), s)
		}
		if err := provider.CheckFlags(c.p); err != nil {
			t.Error(err)
		}
	}
	bad := providertest.NewFakeTracker()
	bad.Caps = append(bad.Caps, provider.CapLabels)
	if err := provider.CheckFlags(bad); err == nil {
		t.Error("a flag with an interface passed")
	}
}

func TestSuitesPassTheFakes(t *testing.T) {
	ctx := context.Background()
	check := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s:\n%v", name, err)
		}
	}
	check("tracker base", providertest.Provider(ctx, scenario(func() (*providertest.FakeTracker, *error) {
		f := providertest.NewFakeTracker()
		return f, &f.Err
	})))
	check("code host base", providertest.Provider(ctx, scenario(func() (*providertest.FakeCodeHost, *error) {
		f := providertest.NewFakeCodeHost()
		return f, &f.Err
	})))
	check("CI base", providertest.Provider(ctx, scenario(func() (*providertest.FakeCI, *error) {
		f := providertest.NewFakeCI()
		return f, &f.Err
	})))
	check("tracker", providertest.Tracker(ctx, providertest.NewFakeTracker()))

	// Without its flags, each fake must refuse the actions.
	for _, flags := range []bool{true, false} {
		h, ci := providertest.NewFakeCodeHost(), providertest.NewFakeCI()
		if !flags {
			h.Caps, ci.Caps = nil, nil
		}
		check("code host", providertest.CodeHost(ctx, h, providertest.CodeHostOptions{SHA: "abc1234"}))
		check("CI", providertest.CI(ctx, ci, providertest.CIOptions{Repo: ci.RepoRef("fake/app"), DispatchWorkflow: "ci", DispatchRef: "main"}))
	}
}

type repeatedEvent struct{ *providertest.FakeTracker }

func (f repeatedEvent) Poll(context.Context, provider.Cursor) (provider.EventPage, error) {
	a := f.Account()
	return provider.EventPage{Events: []vendors.ProviderEvent{{ID: "same", Schema: 1, Provider: a.Provider, Account: a}}}, nil
}

type noRefusal struct{ *providertest.FakeTracker }

func (noRefusal) Probe(context.Context) (provider.Identity, error) {
	return provider.Identity{Person: vendors.PersonRef{ID: "me"}}, nil
}

type lossyUpdate struct{ *providertest.FakeTracker }

func (f lossyUpdate) Update(ctx context.Context, i session.ItemRef, p source.ItemPatch) error {
	empty := ""
	p.BodyMarkdown = &empty
	return f.FakeTracker.Update(ctx, i, p)
}

type wrongOrder struct{ *providertest.FakeTracker }

func (f wrongOrder) Items(ctx context.Context, p session.ProjectRef, since time.Time, limit int) ([]provider.Item, error) {
	list, err := f.FakeTracker.Items(ctx, p, since, limit)
	slices.Reverse(list)
	return list, err
}

type nilList struct{ *providertest.FakeTracker }

func (f nilList) Items(ctx context.Context, p session.ProjectRef, since time.Time, limit int) ([]provider.Item, error) {
	list, err := f.FakeTracker.Items(ctx, p, since, limit)
	for i := range list {
		list[i].Labels = nil
	}
	return list, err
}

type noLimit struct{ *providertest.FakeCI }

func (f noLimit) Runs(ctx context.Context, q provider.RunQuery) ([]checks.CIRun, error) {
	q.Limit = 0
	return f.FakeCI.Runs(ctx, q)
}

func TestSuitesFindDefects(t *testing.T) {
	ctx := context.Background()
	base := func(p provider.Provider) error {
		return providertest.Provider(ctx, func(providertest.Scenario) (provider.Provider, error) { return p, nil })
	}
	tracker := providertest.NewFakeTracker
	ci := noLimit{providertest.NewFakeCI()}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"repeated event id": {base(repeatedEvent{tracker()}), "the event id same repeats"},
		"no refusal":        {base(noRefusal{tracker()}), "probe with a refused token gave <nil>"},
		"lossy update":      {providertest.Tracker(ctx, lossyUpdate{tracker()}), "changed the body"},
		"wrong order":       {providertest.Tracker(ctx, wrongOrder{tracker()}), "items are not newest first"},
		"nil list":          {providertest.Tracker(ctx, nilList{tracker()}), "has a null list or map"},
		"too many runs": {providertest.CI(ctx, ci, providertest.CIOptions{Repo: ci.RepoRef("fake/app"), ReadOnly: true}),
			"runs gave 4 for limit 3"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: %v", name, c.err)
		}
	}
}
