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

// The pace kinds of the event rows.
const (
	KindPaceChanged = "pace.changed"
	KindPaceHeld    = "pace.held"
	KindPaceParked  = "pace.parked"
	KindPaceWoke    = "pace.woke"
)

// PaceRule is the rule that makes a worker ask the pace at each safe point. The prompt of a worker ends with it,
// and the prompt of each step of an autopilot run too.
const PaceRule = "At each safe point (after a commit, before a test run), run `oversire pace gate`. When it says park, end your turn with the result PARKED."

// PaceLevel is the state of a window or an account. Open set.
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

// PaceReserve is the part of a window, in percent, that automatic work keeps for the user.
type PaceReserve struct {
	FiveHour int `json:"fiveHour"` // windows of up to 1 day
	Week     int `json:"week"`     // windows of up to 7 days
	Month    int `json:"month"`    // longer windows
}

// PaceApplies is the kinds of automatic work that the states ahead, at_reserve and failed hold.
type PaceApplies struct {
	Runs      bool `json:"runs"`
	Autopilot bool `json:"autopilot"`
	Delegated bool `json:"delegated"`
}

// PaceWork is a kind of automatic work.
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

// PaceAccountSetting is the setting of one account. An account that is not in the list follows the settings.
type PaceAccountSetting struct {
	Account string       `json:"account"`
	Off     bool         `json:"off,omitempty"`
	Reserve *PaceReserve `json:"reserve,omitempty"`
}

// PaceSettings are the settings on home, and the body of PUT /v1/pace/settings. Via is set only in the PUT body.
type PaceSettings struct {
	Revision  int                  `json:"revision"`
	UpdatedAt *time.Time           `json:"updatedAt,omitempty"`
	UpdatedBy string               `json:"updatedBy,omitempty"`
	On        bool                 `json:"on"`
	Reserve   PaceReserve          `json:"reserve"`
	Margin    int                  `json:"margin"` // 0 to 20 points
	AtReserve PaceAtReserveMode    `json:"atReserve"`
	Wake      PaceWake             `json:"wake"`
	Applies   PaceApplies          `json:"applies"`
	Accounts  []PaceAccountSetting `json:"accounts,omitempty"`
	Via       string               `json:"via,omitempty"`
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

// PaceWindow is one plan limit window with its pace. The percents are line, used and headroom.
type PaceWindow struct {
	Ref       string     `json:"ref"`
	Minutes   int        `json:"minutes"` // 0: not known
	Used      float64    `json:"used"`
	Line      float64    `json:"line"` // 0 when the window is unread
	Reserve   int        `json:"reserve"`
	Headroom  float64    `json:"headroom"` // 100 − reserve − used
	State     PaceLevel  `json:"state"`
	ResetsAt  *time.Time `json:"resetsAt,omitempty"`
	Until     *time.Time `json:"until,omitempty"`     // when new automatic starts go again
	ReserveAt *time.Time `json:"reserveAt,omitempty"` // when the use reaches the reserve at the rate of the last hour
}

// PaceState is the pace of one account. The worst window sets the state. A writer sets Machines and Windows to non-nil slices.
type PaceState struct {
	Account  string       `json:"account"`
	Harness  string       `json:"harness"`
	Plan     string       `json:"plan,omitempty"`
	Defined  string       `json:"defined,omitempty"` // the AgentAccountDef id that this account matches
	Machines []string     `json:"machines"`
	State    PaceLevel    `json:"state"`
	Worst    string       `json:"worst,omitempty"` // the WindowRef of the window that sets the state
	Line     float64      `json:"line"`            // those of the worst window, or 0
	Used     float64      `json:"used"`
	Headroom float64      `json:"headroom"`
	Until    *time.Time   `json:"until,omitempty"`  // the until of the worst window
	WakeAt   *time.Time   `json:"wakeAt,omitempty"` // when parked workers wake
	Since    *time.Time   `json:"since,omitempty"`  // when the state began
	Override PaceOverride `json:"override"`
	Reserve  PaceReserve  `json:"reserve"`
	Windows  []PaceWindow `json:"windows"`
}

// PacePage is the answer of GET /v1/pace on home. The accounts are in the order of their state, the worst first.
type PacePage struct {
	Settings PaceSettings `json:"settings"`
	Accounts []PaceState  `json:"accounts"`
	Home     string       `json:"home,omitempty"` // the machine that computed the pace
	At       time.Time    `json:"at"`
}

// PaceHold is why the new automatic starts of an account wait.
type PaceHold struct {
	Account string     `json:"account"`
	Harness string     `json:"harness,omitempty"`
	State   PaceLevel  `json:"state"`
	Window  string     `json:"window,omitempty"`
	Until   *time.Time `json:"until,omitempty"`
	Text    string     `json:"text"`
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
