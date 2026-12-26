package verify

import "testing"

func TestRunItemRules(t *testing.T) {
	for _, c := range []struct{ dir, branch, session, want string }{
		{"/w/.wt/oversire-808/cli", "main", "", "OVERSIRE-808"},
		{"/w/.wt/oversire-808/cli/verify", "", "", "OVERSIRE-808"},
		{"/w/.wt/oversire-808/cli", "sling-4/x", "TREBI-1", "OVERSIRE-808"},
		{"/w/cli", "sling-41/fix-it", "TREBI-1", "SLING-41"},
		{"/w/cli", "sling-41-fix-it", "", "SLING-41"},
		{"/w/cli", "sling-41", "", "SLING-41"},
		{"/w/cli", "main", "trebi-1", "TREBI-1"},
		{"/w/.wt/cleanup/cli", "release-2x", "", ""},
		{"/w/cli", "v1-2", "", "V1-2"},
		{"/w/cli", "", "", ""},
	} {
		if got := runItem(c.dir, c.branch, c.session); got != c.want {
			t.Errorf("runItem(%q, %q, %q) = %q, want %q", c.dir, c.branch, c.session, got, c.want)
		}
	}
}
