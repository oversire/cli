package problems_test

import (
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify/problems"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

func TestProblems(t *testing.T) {
	var why string // the fault of the part; empty: the part is good
	fault := func() string { return why }
	good := func() string { return "" }
	account := vendors.AccountID{Provider: "plane", ID: "acme"}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		id     string
		source problems.Source
	}{
		{"vendor.plane:acme", problems.Vendors("mbp", func() []vendors.AccountID { return []vendors.AccountID{account} },
			func(vendors.AccountID) (string, string, string) {
				if why == "" {
					return "ok", "me", ""
				}
				return "failed", "", why
			})},
		{"poll.plane:acme", problems.Polls("mbp", func() []vendors.VendorAccountState {
			return []vendors.VendorAccountState{{Account: account, Error: why}}
		})},
		{"cloud.hub", problems.Cloud("mbp", fault, good)},
		{"cloud.sync", problems.Cloud("mbp", good, fault)},
		{"cloud.alerts", problems.Alerts("mbp", fault)},
		{"update", problems.Update("mbp", fault)},
		{"hooks.claude", problems.Hooks("mbp", func() []session.HarnessHooks {
			h := session.HarnessHooks{Name: "claude", Exe: why}
			if why != "" {
				h.Problem = session.HookExeMissing
			}
			return []session.HarnessHooks{h, {Name: "codex"}}
		})},
		{"ai", problems.AI("mbp", fault)},
		{"member.mba", problems.Members("mbp", func() bool { return true }, func() []fleet.GroupMember {
			seen := now
			if why != "" {
				seen = now.Add(-10 * time.Minute)
			}
			return []fleet.GroupMember{{Machine: "mbp", Roles: []string{config.RoleServe}, LastSeen: &now},
				{Machine: "mba", Roles: []string{config.RoleServe}, LastSeen: &seen}}
		}, func() time.Time { return now })},
	} {
		t.Run(tc.id, func(t *testing.T) {
			why = ""
			set := problems.NewSet(tc.source)
			var told [][]problems.Problem
			set.Watch(func(p []problems.Problem) { told = append(told, p) })
			open := func() []string {
				ids := []string{}
				for _, p := range set.Open() {
					if p.Since.IsZero() || p.Route == "" || p.Message == "" || p.Area == "" {
						t.Fatalf("%+v", p)
					}
					ids = append(ids, p.ID)
				}
				return ids
			}
			expect := func(want ...string) {
				t.Helper()
				if got := open(); !slices.Equal(got, want) {
					t.Fatalf("open %v, want %v", got, want)
				}
			}
			expect()
			why = "boom"
			expect(tc.id)
			why = ""
			expect()
			why = "boom"
			expect(tc.id)
			if !set.Dismiss(tc.id) || set.Dismiss(tc.id) {
				t.Fatal("dismiss")
			}
			expect()
			if len(told) == 0 || len(told[len(told)-1]) != 0 {
				t.Fatalf("watch: %v", told)
			}
			// A problem that closes and comes back shows again.
			why = ""
			expect()
			why = "boom"
			expect(tc.id)
		})
	}

	// A new message ends a dismissal, and no message holds a secret.
	message := "no answer"
	set := problems.NewSet(problems.AI("mbp", func() string { return message }))
	set.Dismiss("ai")
	message = "token=abcdefgh12345678 is not valid"
	got := set.Open()
	if len(got) != 1 || got[0].Message == message {
		t.Fatalf("%+v", got)
	}
}
