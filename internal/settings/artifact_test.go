package settings_test

import (
	"strings"
	"testing"

	"github.com/oversire/cli/internal/settings"
)

func TestCheckAccountName(t *testing.T) {
	for _, name := range []string{"btd", "btd-2", "a", strings.Repeat("a", 48)} {
		if err := settings.CheckAccountName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"", strings.Repeat("a", 49), "BTD", "a_b", "a/b", "login"} {
		if err := settings.CheckAccountName(name); err == nil {
			t.Errorf("%q: no error", name)
		}
	}
	if got := settings.CheckAccountName("login").Error(); got != `The account name "login" is reserved.` {
		t.Errorf("login: %q", got)
	}
	if got := settings.CheckAccountName("BTD").Error(); !strings.Contains(got, "use 1 to 48 lower-case letters, digits or hyphens") {
		t.Errorf("BTD: %q", got)
	}
}

func TestParseArtifactTarget(t *testing.T) {
	for _, s := range []string{"mac", "claude", "claude:btd"} {
		if _, _, err := settings.ParseArtifactTarget(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"claude:", "claude:BTD", "claude:login", "cloud", "", "trebi"} {
		if _, _, err := settings.ParseArtifactTarget(s); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
	kind, account, err := settings.ParseArtifactTarget("claude:btd")
	if err != nil || kind != "claude" || account != "btd" {
		t.Errorf("claude:btd gave %q %q %v", kind, account, err)
	}
}

func TestParseArtifactTargetRefusesTrebi(t *testing.T) {
	_, _, err := settings.ParseArtifactTarget("trebi")
	if err == nil || !strings.Contains(err.Error(), "mac, claude or claude:<name>") {
		t.Errorf("trebi: %v", err)
	}
}
