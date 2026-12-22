package wire

import (
	"strings"
	"testing"
)

func TestArtifactFixtures(t *testing.T) {
	roundTrip[ArtifactRow](t, "artifact-row")
	roundTrip[ArtifactsPage](t, "artifacts-page")
	roundTrip[ArtifactDetail](t, "artifact-detail")
	roundTrip[ArtifactExport](t, "artifact-export")
	roundTrip[ArtifactShare](t, "artifact-share")
	roundTrip[ArtifactShareNew](t, "artifact-share-new")
	roundTrip[ArtifactSharesPage](t, "artifact-shares-page")
	roundTrip[ArtifactPut](t, "artifact-put")
	roundTrip[ArtifactAnswer](t, "artifact-answer")
	roundTrip[ArtifactFrame](t, "artifact-frame")
	roundTrip[ArtifactTargets](t, "artifact-targets")
	roundTrip[ArtifactLink](t, "artifact-link")
	roundTrip[ArtifactPending](t, "artifact-pending")
	roundTrip[SessionAccount](t, "session-account")
	roundTrip[ArtifactMove](t, "artifact-move")
	roundTrip[ArtifactMoveResult](t, "artifact-move-result")
	roundTrip[ArtifactPull](t, "artifact-pull")
	roundTrip[ArtifactTickets](t, "artifact-tickets")
	roundTrip[ArtifactNew](t, "artifact-new")
	roundTrip[ArtifactCreated](t, "artifact-created")
	roundTrip[ArtifactSessionPage](t, "artifact-session-page")
	roundTrip[ArtifactSessionSet](t, "artifact-session-set")
	roundTrip[ArtifactFeedback](t, "artifact-feedback")
	roundTrip[ArtifactFeedbackPage](t, "artifact-feedback-page")
	roundTrip[ArtifactFeedbackWait](t, "artifact-feedback-wait")
}

func TestCheckAccountName(t *testing.T) {
	for _, name := range []string{"btd", "btd-2", "a", strings.Repeat("a", 48)} {
		if err := CheckAccountName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"", strings.Repeat("a", 49), "BTD", "a_b", "a/b", "login"} {
		if err := CheckAccountName(name); err == nil {
			t.Errorf("%q: no error", name)
		}
	}
	if got := CheckAccountName("login").Error(); got != `The account name "login" is reserved.` {
		t.Errorf("login: %q", got)
	}
	if got := CheckAccountName("BTD").Error(); !strings.Contains(got, "use 1 to 48 lower-case letters, digits or hyphens") {
		t.Errorf("BTD: %q", got)
	}
}

func TestParseArtifactTarget(t *testing.T) {
	for _, s := range []string{"mac", "claude", "claude:btd"} {
		if _, _, err := ParseArtifactTarget(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"claude:", "claude:BTD", "claude:login", "cloud", "", "trebi"} {
		if _, _, err := ParseArtifactTarget(s); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
	kind, account, err := ParseArtifactTarget("claude:btd")
	if err != nil || kind != "claude" || account != "btd" {
		t.Errorf("claude:btd gave %q %q %v", kind, account, err)
	}
}

func TestParseArtifactTargetRefusesTrebi(t *testing.T) {
	_, _, err := ParseArtifactTarget("trebi")
	if err == nil || !strings.Contains(err.Error(), "mac, claude or claude:<name>") {
		t.Errorf("trebi: %v", err)
	}
}
