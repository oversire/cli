package adaptertest_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// scenario sets up a fake for Provider. fresh gives a fake and its Err field.
func scenario[T vendors.Adapter](fresh func() (T, *error)) func(adaptertest.Scenario) (vendors.Adapter, error) {
	return func(s adaptertest.Scenario) (vendors.Adapter, error) {
		p, err := fresh()
		if s == adaptertest.Unauthorized {
			*err = vendors.ErrUnauthorized
		}
		return p, nil
	}
}

func TestCapabilities(t *testing.T) {
	for _, c := range []struct {
		p    vendors.Adapter
		want string
	}{
		{adaptertest.NewFakeTracker(), "attachments attachmentsRead block dates epicHealth epics estimate intake intakeCreate itemKeys itemSearch " +
			"labels links priority projectSettings projectSettingsEdit relations subItems timeline"},
		{adaptertest.NewFakeCodeHost(), "changeActions changeFiles changeSearch collaborators commitChecks deleteBranch openChange owners repoWebhooks"},
		{checkstest.NewFakeCI(), "cancel commitPolling dispatch gates logs rerun rerunJob"},
	} {
		var got []string
		for _, x := range checks.Capabilities(c.p) {
			got = append(got, string(x))
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s: %s", c.p.ID(), s)
		}
		if err := checks.CheckFlags(c.p); err != nil {
			t.Error(err)
		}
	}
	bad := adaptertest.NewFakeTracker()
	bad.Caps = append(bad.Caps, source.CapLabels)
	if err := checks.CheckFlags(bad); err == nil {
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
	check("tracker base", adaptertest.Provider(ctx, scenario(func() (*adaptertest.FakeTracker, *error) {
		f := adaptertest.NewFakeTracker()
		return f, &f.Err
	})))
	check("code host base", adaptertest.Provider(ctx, scenario(func() (*adaptertest.FakeCodeHost, *error) {
		f := adaptertest.NewFakeCodeHost()
		return f, &f.Err
	})))
	check("CI base", adaptertest.Provider(ctx, scenario(func() (*checkstest.FakeCI, *error) {
		f := checkstest.NewFakeCI()
		return f, &f.Err
	})))
	check("tracker", adaptertest.Tracker(ctx, adaptertest.NewFakeTracker()))

	// Without its flags, each fake must refuse the actions.
	for _, flags := range []bool{true, false} {
		h, ci := adaptertest.NewFakeCodeHost(), checkstest.NewFakeCI()
		if !flags {
			h.Caps, ci.Caps = nil, nil
		}
		check("code host", adaptertest.CodeHost(ctx, h, adaptertest.CodeHostOptions{SHA: "abc1234"}))
		check("CI", adaptertest.CI(ctx, ci, adaptertest.CIOptions{Repo: ci.RepoRef("fake/app"), DispatchWorkflow: "ci", DispatchRef: "main"}))
	}
}

type repeatedEvent struct{ *adaptertest.FakeTracker }

func (f repeatedEvent) Poll(context.Context, vendors.Cursor) (vendors.EventPage, error) {
	a := f.Account()
	return vendors.EventPage{Events: []vendors.ProviderEvent{{ID: "same", Schema: 1, Provider: a.Provider, Account: a}}}, nil
}

type noRefusal struct{ *adaptertest.FakeTracker }

func (noRefusal) Probe(context.Context) (vendors.Identity, error) {
	return vendors.Identity{Person: vendors.PersonRef{ID: "me"}}, nil
}

type lossyUpdate struct{ *adaptertest.FakeTracker }

func (f lossyUpdate) Update(ctx context.Context, i session.ItemRef, p source.ItemPatch) error {
	empty := ""
	p.BodyMarkdown = &empty
	return f.FakeTracker.Update(ctx, i, p)
}

type wrongOrder struct{ *adaptertest.FakeTracker }

func (f wrongOrder) Items(ctx context.Context, p session.ProjectRef, since time.Time, limit int) ([]source.Item, error) {
	list, err := f.FakeTracker.Items(ctx, p, since, limit)
	slices.Reverse(list)
	return list, err
}

type nilList struct{ *adaptertest.FakeTracker }

func (f nilList) Items(ctx context.Context, p session.ProjectRef, since time.Time, limit int) ([]source.Item, error) {
	list, err := f.FakeTracker.Items(ctx, p, since, limit)
	for i := range list {
		list[i].Labels = nil
	}
	return list, err
}

type noLimit struct{ *checkstest.FakeCI }

func (f noLimit) Runs(ctx context.Context, q checks.RunQuery) ([]checks.CIRun, error) {
	q.Limit = 0
	return f.FakeCI.Runs(ctx, q)
}

func TestSuitesFindDefects(t *testing.T) {
	ctx := context.Background()
	base := func(p vendors.Adapter) error {
		return adaptertest.Provider(ctx, func(adaptertest.Scenario) (vendors.Adapter, error) { return p, nil })
	}
	tracker := adaptertest.NewFakeTracker
	ci := noLimit{checkstest.NewFakeCI()}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"repeated event id": {base(repeatedEvent{tracker()}), "the event id same repeats"},
		"no refusal":        {base(noRefusal{tracker()}), "probe with a refused token gave <nil>"},
		"lossy update":      {adaptertest.Tracker(ctx, lossyUpdate{tracker()}), "changed the body"},
		"wrong order":       {adaptertest.Tracker(ctx, wrongOrder{tracker()}), "items are not newest first"},
		"nil list":          {adaptertest.Tracker(ctx, nilList{tracker()}), "has a null list or map"},
		"too many runs": {adaptertest.CI(ctx, ci, adaptertest.CIOptions{Repo: ci.RepoRef("fake/app"), ReadOnly: true}),
			"runs gave 4 for limit 3"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: %v", name, c.err)
		}
	}
}
