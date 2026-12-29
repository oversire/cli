package server_test

import (
	"strings"
	"testing"

	agentdef "github.com/oversire/cli/internal/agent" // the package var agent of routes_settings_test.go takes the name
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/usage/prices"
)

func TestEventCatalogMatchesTheFixtures(t *testing.T) {
	cat, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	special := map[string]bool{"parent-unknown.json": true, "private-prompt.json": true, "provider-human.json": true, "system-reopen.json": true, "epic.updated-health-poll.json": true, "epic.updated-reopen.json": true, "epic.closed-auto.json": true, "settings.changed-agent.json": true, "settings.changed-verify.json": true, "verify.toolchain.installed-settings.json": true, "wait.started-turn-end.json": true, "agent.changed-cli.json": true, "account.changed-imported.json": true, "secret.resolved-account.json": true, "session.started-defined-account.json": true, "price.changed-account.json": true, "price.changed-removed.json": true, "account.changed-vendor.json": true, "account.removed-vendor.json": true, "account.changed-cloud.json": true, "settings.changed-cloud.json": true, "artifact.saved-draft.json": true, "artifact.saved-snapshot.json": true, "hooks.repaired-added.json": true, "project.settings_changed-runbooks.json": true, "runbook.changed-fixed.json": true, "autopilot.turned_on-agent.json": true, "autopilot.turned_off-scope-done.json": true, "autopilot.resumed-pause-ended.json": true, "autopilot.resumed_all-pause-ended.json": true, "queue.added-batch.json": true, "plan.started-together.json": true, "settings.changed-arbor.json": true, "artifact.session.linked-cleared.json": true, "artifact.session.linked-wait.json": true, "pace.parked-stopped.json": true, "artifact.comment.added-point.json": true, "ci.rerun-system.json": true, "worktree.removed-cleanup.json": true}
	seen := map[string]bool{}
	for name, data := range contracttest.Fixtures(t, "event") {
		var e event.Record
		if err := app.Decode(data, &e); err != nil {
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
	for _, k := range []string{session.KindSessionStarted, session.KindSessionEnded, session.KindSessionClaimed, session.KindTurnStarted, session.KindTurnEnded, session.KindTurnInterrupted,
		session.KindWaitStarted, session.KindWaitEnded, session.KindContextCompacted, session.KindSubagentEnded, review.KindReviewReady, session.KindPromptSubmitted,
		session.KindQuestionAnswered, review.KindReviewSubmitted, review.KindReviewApproved, review.KindReviewUnapproved, gitwatch.KindWorktreeAdded, gitwatch.KindWorktreeRemoved, gitwatch.KindGitCommit,
		gitwatch.KindGitRebase, gitwatch.KindGitReset, gitwatch.KindGitMerge, gitwatch.KindGitPush, queue.KindQueuePicked, queue.KindQueueHeld, queue.KindQueueAdded, queue.KindQueuePinned, runbook.KindRunbookStepStarted,
		runbook.KindRunbookStepEnded, runbook.KindRunbookChanged, fleet.KindGroupHomeChanged, fleet.KindGroupHomeRecovered, worker.KindWorkerStarted, worker.KindWorkerAnswered, worker.KindWorkerNudged, worker.KindWorkerEscalated,
		worker.KindWorkerDone, fleet.KindLinkOpened, checks.KindVerifyRunEnded, checks.KindVerifyStatusPosted, checks.KindVerifyToolchainInstalled, checks.KindVerifyDepsInstalled, checks.KindVerifyFindingOpened,
		checks.KindVerifyFindingChanged, checks.KindVerifyMapChanged, fleet.KindDevicePaired, fleet.KindDeviceRevoked, fleet.KindDeviceAccessChanged, settings.KindSettingsChanged, arbor.KindArborStarted, arbor.KindArborWorkspaceAdded,
		alerts.KindAlertSent, alerts.KindAlertSkipped, alerts.KindAlertChannelAdded, alerts.KindAlertChannelRemoved, alerts.KindAlertChannelTested, alerts.KindAlertChannelPaused,
		agentdef.KindLimitsWarned, agentdef.KindLimitsReached, agentdef.KindLimitsReset, agentdef.KindLimitsAcknowledged, prices.KindPriceChanged} {
		if _, ok := cat[k]; !ok {
			t.Errorf("constant %s is not in the catalog", k)
		}
	}
	if p := cat.Problems(event.Draft{Kind: "made.up"}); len(p) == 0 || !strings.Contains(p[0], "not in") {
		t.Fatal(p)
	}
}
