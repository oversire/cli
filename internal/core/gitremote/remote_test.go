package gitremote

import "testing"

func TestParseRemote(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"git@github.com:o/r.git", "o/r", true},
		{"https://github.com/o/r", "o/r", true},
		{"https://github.com/o/r.git\n", "o/r", true},
		{"ssh://git@github.com/o/r.git", "o/r", true},
		{"git@gitlab.com:g/sub/r.git", "g/sub/r", true},
		{"https://github.com/o", "", false},
		{"/srv/git/r.git", "", false},
		{"file:///srv/git/r.git", "", false},
		{"", "", false},
	} {
		got, ok := ParseRemote(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%q: got %q %v", tc.in, got, ok)
		}
	}
}
func TestHost(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:o/r.git":           "github.com",
		"https://github.com/o/r":           "github.com",
		"https://user@gitlab.com:8443/o/r": "gitlab.com",
		"ssh://git@github.com/o/r.git":     "github.com",
		"/srv/git/r.git":                   "",
		"file:///srv/git/r.git":            "",
		"":                                 "",
	} {
		if got := Host(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
