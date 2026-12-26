// Package pace computes the pace of each agent account of the group (OVERSIRE-1144): the use of each plan limit
// window against a pace line, the part of the window that automatic work may use by now. The home daemon keeps
// the settings and the last states. The pace gate, the park and the wake of the automatic work follow from it.
// Contract: contract/schema/pace.json.
package pace

import (
	"errors"
	"fmt"
	"time"
)

// KindPaceHeld is the event kind of a start that the pace holds. The automation writes it too.
const KindPaceHeld = "pace.held"

// PaceRule is the rule that makes a worker ask the pace at each safe point. The prompt of a worker ends with it,
// and the prompt of each step of an autopilot run too.
const PaceRule = "At each safe point (after a commit, before a test run), run `oversire pace gate`. When it says park, end your turn with the result PARKED."

// The state of a window or an account. on_pace: the use is at or under the line plus the margin; a window that
// was ahead is on_pace again only when its use is at or under the line. ahead: the use is over the line by more
// than the margin. at_reserve: the use reached 100% minus the reserve, or the vendor refused a call. off: pacing
// is off, for all accounts or for this one. unread: the account gives no quota numbers, or the window has no
// length or no resetsAt. failed: the last read failed or is more than 30 min old. New automatic starts wait on
// ahead, at_reserve and failed. Work that runs goes on. Open set: a reader keeps a value that it does not know.
// The order is off, unread, on_pace, failed, ahead, at_reserve.
//
//contract:pace
type PaceLevel string

const (
	PaceOnPace    PaceLevel = "on_pace"
	PaceAhead     PaceLevel = "ahead"
	PaceAtReserve PaceLevel = "at_reserve"
	PaceOff       PaceLevel = "off"
	PaceUnread    PaceLevel = "unread"
	PaceFailed    PaceLevel = "failed"
)

// Rank gives the order off, unread, on_pace, failed, ahead, at_reserve. A value that it does not know is 0.
func (l PaceLevel) Rank() int {
	switch l {
	case PaceUnread:
		return 1
	case PaceOnPace:
		return 2
	case PaceFailed:
		return 3
	case PaceAhead:
		return 4
	case PaceAtReserve:
		return 5
	}
	return 0
}

// HoldsStarts is true for the states on which new automatic starts wait: ahead, at_reserve and failed.
func (l PaceLevel) HoldsStarts() bool { return l == PaceAhead || l == PaceAtReserve || l == PaceFailed }

// The part of a window, in percent, that automatic work keeps for the user.
//
//contract:pace
type PaceReserve struct {
	// Windows of up to 1 day: five_hour, daily and a custom window of at most 1440 min.
	FiveHour int `json:"fiveHour" contract:"minimum=0 maximum=90"`
	// Windows of more than 1 day and up to 7 days: weekly.
	Week int `json:"week" contract:"minimum=0 maximum=90"`
	// Longer windows: monthly.
	Month int `json:"month" contract:"minimum=0 maximum=90"`
}

// The kinds of automatic work that the states ahead, at_reserve and failed hold.
//
//contract:pace
type PaceApplies struct {
	Runs      bool `json:"runs"`
	Autopilot bool `json:"autopilot"`
	Delegated bool `json:"delegated"`
}

// A kind of automatic work. run: a runbook run or a Conductor run. autopilot: the Autopilot of a project.
// delegated: a delegated ticket.
//
//contract:pace
type PaceWork string

const (
	PaceWorkRun       PaceWork = "run"
	PaceWorkAutopilot PaceWork = "autopilot"
	PaceWorkDelegated PaceWork = "delegated"
)

// On tells if the settings hold `work`.
func (a PaceApplies) On(work PaceWork) bool {
	switch work {
	case PaceWorkAutopilot:
		return a.Autopilot
	case PaceWorkDelegated:
		return a.Delegated
	}
	return a.Runs
}

// PaceAtReserveMode is what happens to the workers of an account at the reserve.
type PaceAtReserveMode string

const (
	PaceAtReservePark PaceAtReserveMode = "park" // phase 2 parks them
	PaceAtReserveHold PaceAtReserveMode = "hold" // they go on; only new starts wait
)

// PaceWake is how parked workers wake.
type PaceWake string

const (
	PaceWakePace  PaceWake = "pace"  // when each window is on pace again
	PaceWakeReset PaceWake = "reset" // at the reset of the window that parked them
)

// PaceOverride is what an account does with the settings.
type PaceOverride string

const (
	PaceOverrideFollow PaceOverride = "follow"
	PaceOverrideOff    PaceOverride = "off"
	PaceOverrideCustom PaceOverride = "custom"
)

// The setting of one account. off: the account is not paced. reserve: the account keeps its own reserve. An
// account that is not in the list follows the settings.
//
//contract:pace
type PaceAccountSetting struct {
	Account string       `json:"account" contract:"ref=agent-account.AgentAccountID"`
	Off     bool         `json:"off,omitempty"`
	Reserve *PaceReserve `json:"reserve,omitempty"`
}

// The settings on home, and the body of PUT /v1/pace/settings. The defaults: on; reserve 20, 10, 10; margin 5;
// atReserve park; wake pace; applies to each kind of work. A PUT must send the revision that it read. An old
// revision gives 409 with the current settings. via is set only in the PUT body.
//
//contract:pace
type PaceSettings struct {
	// Grows with each change. A PUT must send the revision that it read.
	Revision  int        `json:"revision" contract:"minimum=0"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
	// Who made the last change, for example app@mbp or cli@mini.
	UpdatedBy string `json:"updatedBy,omitempty" contract:"minLength=1 maxLength=200"`
	// The master switch.
	On      bool        `json:"on"`
	Reserve PaceReserve `json:"reserve"`
	// The margin in points. A window is ahead only when its use is over the line by more than the margin.
	Margin int `json:"margin" contract:"minimum=0 maximum=20"`
	// park: phase 2 parks the workers of the account at the reserve. hold: the workers go on, and only new starts wait.
	AtReserve PaceAtReserveMode `json:"atReserve"`
	// How parked workers wake. pace: when each window of the account is on pace again. reset: at the reset of the
	// window that parked them.
	Wake    PaceWake    `json:"wake"`
	Applies PaceApplies `json:"applies"`
	// The settings of single accounts. At most 200, and an account id is in the list one time.
	Accounts []PaceAccountSetting `json:"accounts,omitempty" contract:"maxItems=200"`
	// The program, for example cli or app@mbp. Only in the PUT body.
	Via string `json:"via,omitempty" contract:"minLength=1 maxLength=200"`
}

// MaxPaceAccounts is the most account settings.
const MaxPaceAccounts = 200

// DefaultPaceSettings gives the settings of a new install: on, a reserve of 20, 10 and 10, margin 5, park, wake on pace, each work.
func DefaultPaceSettings() PaceSettings {
	return PaceSettings{
		On: true, Reserve: PaceReserve{FiveHour: 20, Week: 10, Month: 10}, Margin: 5,
		AtReserve: PaceAtReservePark, Wake: PaceWakePace, Applies: PaceApplies{Runs: true, Autopilot: true, Delegated: true},
	}
}

// For gives the switch and the reserve of one account, and how it takes them.
func (s PaceSettings) For(account string) (on bool, r PaceReserve, override PaceOverride) {
	on, r, override = s.On, s.Reserve, PaceOverrideFollow
	for _, a := range s.Accounts {
		if a.Account != account {
			continue
		}
		switch {
		case a.Off:
			on, override = false, PaceOverrideOff
		case a.Reserve != nil:
			r, override = *a.Reserve, PaceOverrideCustom
		}
		break
	}
	return on, r, override
}

// Validate checks the values that the contract limits.
func (s PaceSettings) Validate() error {
	if err := s.Reserve.validate("reserve"); err != nil {
		return err
	}
	switch {
	case s.Margin < 0 || s.Margin > 20:
		return errors.New("margin must be 0 to 20.") //nolint:staticcheck // a person reads the text
	case s.AtReserve != PaceAtReservePark && s.AtReserve != PaceAtReserveHold:
		return errors.New("atReserve must be park or hold.") //nolint:staticcheck // a person reads the text
	case s.Wake != PaceWakePace && s.Wake != PaceWakeReset:
		return errors.New("wake must be pace or reset.") //nolint:staticcheck // a person reads the text
	case len(s.Accounts) > MaxPaceAccounts:
		return fmt.Errorf("accounts has at most %d entries.", MaxPaceAccounts) //nolint:staticcheck // a person reads the text
	}
	seen := map[string]bool{}
	for _, a := range s.Accounts {
		if seen[a.Account] {
			return fmt.Errorf("the account %s is twice in accounts.", a.Account) //nolint:staticcheck // a person reads the text
		}
		seen[a.Account] = true
		if a.Reserve != nil {
			if err := a.Reserve.validate("reserve of " + a.Account); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r PaceReserve) validate(name string) error {
	for _, v := range []struct {
		kind string
		n    int
	}{{"fiveHour", r.FiveHour}, {"week", r.Week}, {"month", r.Month}} {
		if v.n < 0 || v.n > 90 {
			return fmt.Errorf("%s.%s must be 0 to 90.", name, v.kind) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// One plan limit window with its pace.
//
//contract:pace
type PaceWindow struct {
	Ref string `json:"ref" contract:"ref=agent-account.WindowRef"`
	// The window length: minutes of the window, else the length of its key. 0: not known.
	Minutes int `json:"minutes" contract:"minimum=0"`
	// The use in percent.
	Used float64 `json:"used" contract:"minimum=0 maximum=100"`
	// The pace line in percent. 0 when the window is unread.
	Line float64 `json:"line" contract:"minimum=0 maximum=100"`
	// The reserve of the window kind.
	Reserve int `json:"reserve" contract:"minimum=0 maximum=90"`
	// The room in points before the use reaches the reserve: 100 − reserve − used.
	Headroom float64   `json:"headroom"`
	State    PaceLevel `json:"state"`
	// Absent: not known.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	// When new automatic starts go again. ahead: the time when the line reaches the use. at_reserve: the reset.
	// Absent in the other states.
	Until *time.Time `json:"until,omitempty"`
	// When the use reaches the reserve at the rate of the last hour, from the use history of the window. Only with
	// a rising use.
	ReserveAt *time.Time `json:"reserveAt,omitempty"`
}

// The pace of one account. line, used and headroom are those of the worst window, or 0 when there is none.
// Go-only: a writer sets Machines and Windows to non-nil slices.
//
//contract:pace
type PaceState struct {
	Account string `json:"account" contract:"ref=agent-account.AgentAccountID"`
	// An agent-wire harness name, for example claude or codex.
	Harness string `json:"harness" contract:"minLength=1"`
	// The vendor plan name. Absent: not known.
	Plan string `json:"plan,omitempty" contract:"minLength=1 maxLength=80"`
	// The id of the defined account (store.json AgentAccountDef) that this account matches. Absent: no definition
	// links to it.
	Defined string `json:"defined,omitempty" contract:"ref=store.AgentAccountDefID"`
	// The machines where a daemon saw the account.
	Machines []string  `json:"machines" contract:"uniqueItems items.ref=daemon.MachineName"`
	State    PaceLevel `json:"state"`
	// The WindowRef of the window that sets the state. Absent when no window is paced.
	Worst    string  `json:"worst,omitempty" contract:"ref=agent-account.WindowRef"`
	Line     float64 `json:"line" contract:"minimum=0 maximum=100"`
	Used     float64 `json:"used" contract:"minimum=0 maximum=100"`
	Headroom float64 `json:"headroom"`
	// The until of the worst window. Absent when new starts go.
	Until *time.Time `json:"until,omitempty"`
	// When parked workers wake. wake pace: when each window is on pace again. wake reset: the reset of the window
	// at the reserve. Absent when no window holds.
	WakeAt *time.Time `json:"wakeAt,omitempty"`
	// When the state began.
	Since *time.Time `json:"since,omitempty"`
	// follow: the account follows the settings. off: pacing is off for the account. custom: the account keeps its
	// own reserve.
	Override PaceOverride `json:"override"`
	// The reserve of the account: that of the settings, or its own.
	Reserve PaceReserve `json:"reserve"`
	// The windows with their pace. Empty when the account is off, gives no quota numbers, or the read failed.
	Windows []PaceWindow `json:"windows"`
}

// The answer of GET /v1/pace on home. The accounts are in the order of their state, the worst first.
//
//contract:pace
type PacePage struct {
	Settings PaceSettings `json:"settings"`
	Accounts []PaceState  `json:"accounts"`
	// The machine that computed the pace.
	Home string `json:"home,omitempty" contract:"ref=daemon.MachineName"`
	// The time of the evaluation.
	At time.Time `json:"at"`
}

// Why the new automatic starts of an account wait. The daemon gives it to the start gate. The pace.held rows use
// its fields.
//
//contract:pace
type PaceHold struct {
	Account string    `json:"account" contract:"ref=agent-account.AgentAccountID"`
	Harness string    `json:"harness,omitempty" contract:"minLength=1"`
	State   PaceLevel `json:"state"`
	// The window that sets the state. Absent for failed.
	Window string `json:"window,omitempty" contract:"ref=agent-account.WindowRef"`
	// When new automatic starts go again. Absent for failed.
	Until *time.Time `json:"until,omitempty"`
	// One line for the user and the agents. No email, no token, no vendor account id.
	Text string `json:"text" contract:"minLength=1 maxLength=500"`
}

// The verdict of POST /v1/pace/gate. The gate route and its types are not in the contract: only the CLI and the
// daemon use them.
const (
	PaceGo   = "go"
	PacePark = "park"
	PaceWait = "wait" // the verdict of GET /v1/pace/wait when the pace still holds

	WakeByConductor = "conductor" // the conductor session continues a subagent
	WakeByDaemon    = "daemon"    // the daemon continues a session
)

// PaceContinue is one parked subagent that its conductor continues. Prompt is the continue prompt. Not in the contract.
type PaceContinue struct {
	Key       string    `json:"key,omitempty"`
	Harness   string    `json:"harness,omitempty"`
	Session   string    `json:"session"`
	Parent    string    `json:"parent,omitempty"`
	Account   string    `json:"account,omitempty"`
	Commit    string    `json:"commit,omitempty"`
	Refused   string    `json:"refused,omitempty"`
	Prompt    string    `json:"prompt"`
	ParkedAt  time.Time `json:"parkedAt"`
	Continues int       `json:"continues"`
}

// PaceWakeAnswer is the answer of GET /v1/pace/wait. Verdict is go or wait. Not in the contract.
type PaceWakeAnswer struct {
	Verdict  string         `json:"verdict"`
	Accounts []PaceState    `json:"accounts"`
	Continue []PaceContinue `json:"continue"`
	NeedsYou []PaceContinue `json:"needsYou,omitempty"`
	Until    *time.Time     `json:"until,omitempty"` // the wake time of the parked workers
}

// PaceGateRequest is the body of POST /v1/pace/gate: the caller of `oversire pace gate`, by its env values.
type PaceGateRequest struct {
	Harness         string `json:"harness,omitempty"`
	Session         string `json:"session,omitempty"`         // the harness session id from the env
	OversireSession string `json:"oversireSession,omitempty"` // OVERSIRE_SESSION: a session of the oversire runtime
	PaneKey         string `json:"paneKey,omitempty"`         // ORCA_PANE_KEY: a session of an Orca pane
	Cwd             string `json:"cwd,omitempty"`
	Key             string `json:"key,omitempty"` // the item key of the worktree group of the caller
	Account         string `json:"account,omitempty"`
}

// PaceRegistration tells a worker how the daemon registered it. Kind is session or subagent.
type PaceRegistration struct {
	Key     string `json:"key,omitempty"`
	Harness string `json:"harness,omitempty"`
	Session string `json:"session,omitempty"`
	Parent  string `json:"parent,omitempty"`
	Kind    string `json:"kind"`
}

// PaceGateAnswer is the answer of POST /v1/pace/gate. Verdict is go or park; Slow tells stage 2A with the verdict go.
type PaceGateAnswer struct {
	Verdict        string            `json:"verdict"`
	Slow           bool              `json:"slow,omitempty"`
	Account        string            `json:"account,omitempty"`
	Label          string            `json:"label,omitempty"`
	Window         string            `json:"window,omitempty"`
	State          PaceLevel         `json:"state,omitempty"`
	UsedPercent    float64           `json:"usedPercent,omitempty"`
	LinePercent    float64           `json:"linePercent,omitempty"`
	ReservePercent float64           `json:"reservePercent,omitempty"`
	Until          *time.Time        `json:"until,omitempty"`
	WakeBy         string            `json:"wakeBy,omitempty"`
	Registered     *PaceRegistration `json:"registered,omitempty"`
	Note           string            `json:"note,omitempty"`
}
