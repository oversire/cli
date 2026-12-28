package wire

import (
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/usage"
)

func TestEventFixtures(t *testing.T) {
	roundTrip[Event](t, "event")
	roundTrip[EventDraft](t, "event-draft")
	roundTrip[EventPage](t, "event-page")
	roundTrip[EventAppend](t, "event-append")
	roundTrip[event.EventAppendResult](t, "event-append-result")
	roundTrip[usage.ItemLinks](t, "item-links")
}

func TestEventCatalogMatchesTheFixtures(t *testing.T) {
	cat, err := LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	special := map[string]bool{"parent-unknown.json": true, "private-prompt.json": true, "provider-human.json": true, "system-reopen.json": true, "epic.updated-health-poll.json": true, "epic.closed-auto.json": true, "settings.changed-agent.json": true, "settings.changed-verify.json": true, "verify.toolchain.installed-settings.json": true, "wait.started-turn-end.json": true, "agent.changed-cli.json": true, "account.changed-imported.json": true, "secret.resolved-account.json": true, "session.started-defined-account.json": true, "price.changed-account.json": true, "price.changed-removed.json": true, "account.changed-vendor.json": true, "account.removed-vendor.json": true, "account.changed-cloud.json": true, "settings.changed-cloud.json": true, "artifact.saved-draft.json": true, "artifact.saved-snapshot.json": true, "hooks.repaired-added.json": true, "project.settings_changed-runbooks.json": true, "runbook.changed-fixed.json": true, "autopilot.turned_on-agent.json": true, "autopilot.turned_off-scope-done.json": true, "autopilot.resumed-pause-ended.json": true, "autopilot.resumed_all-pause-ended.json": true, "queue.added-batch.json": true, "plan.started-together.json": true, "settings.changed-arbor.json": true, "artifact.session.linked-cleared.json": true, "artifact.session.linked-wait.json": true, "pace.parked-stopped.json": true, "artifact.comment.added-point.json": true, "ci.rerun-system.json": true, "worktree.removed-cleanup.json": true}
	seen := map[string]bool{}
	for name, data := range fixtures(t, "event") {
		var e Event
		if err := Decode(data, &e); err != nil {
			t.Fatal(name, err)
		}
		if p := cat.Problems(e.EventDraft); len(p) > 0 {
			t.Errorf("%s: %v", name, p)
		}
		if !special[name] {
			if name != e.Kind+".json" {
				t.Errorf("%s holds kind %s", name, e.Kind)
			}
			seen[e.Kind] = true
		}
	}
	for k := range cat {
		if !seen[k] {
			t.Errorf("kind %s has no fixture", k)
		}
	}
	for _, k := range []string{KindSessionStarted, KindSessionEnded, KindSessionClaimed, KindTurnStarted, KindTurnEnded, KindTurnInterrupted,
		KindWaitStarted, KindWaitEnded, KindContextCompacted, KindSubagentEnded, KindReviewReady, KindPromptSubmitted,
		KindQuestionAnswered, KindReviewSubmitted, KindReviewApproved, KindReviewUnapproved, KindWorktreeAdded, KindWorktreeRemoved, KindGitCommit,
		KindGitRebase, KindGitReset, KindGitMerge, KindGitPush, KindQueuePicked, KindQueueHeld, KindQueueAdded, KindQueuePinned, KindRunbookStepStarted,
		KindRunbookStepEnded, KindRunbookChanged, KindAutomationRan, KindGroupHomeChanged, KindGroupHomeRecovered, KindWorkerStarted, KindWorkerAnswered, KindWorkerNudged, KindWorkerEscalated,
		KindWorkerDone, KindLinkOpened, KindVerifyRunEnded, KindVerifyStatusPosted, KindVerifyToolchainInstalled, KindVerifyDepsInstalled, KindVerifyFindingOpened,
		KindVerifyFindingChanged, KindVerifyMapChanged, KindAppOpened, KindDevicePaired, KindDeviceRevoked, KindDeviceAccessChanged, KindSettingsChanged, KindArborStarted, KindArborWorkspaceAdded,
		KindAlertSent, KindAlertSkipped, KindAlertChannelAdded, KindAlertChannelRemoved, KindAlertChannelTested, KindAlertChannelPaused,
		KindLimitsWarned, KindLimitsReached, KindLimitsReset, KindLimitsAcknowledged, KindPriceChanged} {
		if _, ok := cat[k]; !ok {
			t.Errorf("constant %s is not in the catalog", k)
		}
	}
	if p := cat.Problems(EventDraft{Kind: "made.up"}); len(p) == 0 || !strings.Contains(p[0], "not in") {
		t.Fatal(p)
	}
}
