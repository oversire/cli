// Package vendors holds the accounts of the vendors and what the daemon reads from them.
package vendors

import (
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
)

type AccountID struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

type PersonRef struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Login string `json:"login,omitempty"`
}

type RepoRef struct {
	Account AccountID `json:"account"`
	Path    string    `json:"path"` // "org/repo"
	URL     string    `json:"url"`
}

// PersonDetail is one person, joined from trackers, code hosts and machines.
type PersonDetail struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Login    string   `json:"login,omitempty"`
	Email    string   `json:"email,omitempty"`
	Sources  []string `json:"sources,omitempty"`
	Machines []string `json:"machines,omitempty"`
}

type ProjectRef struct {
	Account AccountID `json:"account"`
	ID      string    `json:"id"`
	Key     string    `json:"key,omitempty"`
}

type ItemRef struct {
	Project ProjectRef `json:"project"`
	ID      string     `json:"id"`
	Key     string     `json:"key"`
	URL     string     `json:"url"`
}

// StoreKey is "<account id>/<id>", the same as ProjectRef.storeKey in the app.
func (p ProjectRef) StoreKey() string { return p.Account.ID + "/" + p.ID }

// SettingsProject gives the project as the settings functions read it.
func (p ProjectRef) SettingsProject(identifier string) settings.Project {
	return settings.Project{Account: p.Account.ID, ID: p.ID, Identifier: identifier}
}

// ItemAreasID is the store id of the item records (ItemAreas.id(of:) in the app).
func (r ItemRef) ItemAreasID() string { return r.Project.StoreKey() + "/" + r.ID }

// ProviderEvent is a hint that a subject changed (provider-event.json).
type ProviderEvent struct {
	ID       string           `json:"id"`
	Schema   int              `json:"schema"`
	Provider string           `json:"provider"`
	Account  AccountID        `json:"account"`
	Kind     string           `json:"kind"`
	Action   string           `json:"action"`
	Subject  event.SubjectRef `json:"subject"`
	At       time.Time        `json:"at"`
	Summary  *EventSummary    `json:"summary,omitempty"`
}

type EventSummary struct {
	Title      string `json:"title,omitempty"`
	Status     string `json:"status,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	Actor      string `json:"actor,omitempty"`
}

// EventsPage is the answer of GET /v1/events?after=<seq>.
type EventsPage struct {
	Events    []ProviderEvent `json:"events"`
	Head      int64           `json:"head"`
	Next      int64           `json:"next"`
	More      bool            `json:"more"`
	Truncated bool            `json:"truncated"`
}

// VendorMark names the actor of a change that the app or an agent made (vendor-data.json VendorMark).
// Kind is item, epic or run.
type VendorMark struct {
	Kind      string          `json:"kind"`
	ID        string          `json:"id"`
	Attempt   int             `json:"attempt,omitempty"`
	Status    string          `json:"status,omitempty"`
	ActorType event.ActorType `json:"actorType"`
	Actor     string          `json:"actor,omitempty"`
	Via       string          `json:"via,omitempty"`
}

// RowContext is the machine that reads and the time of the read.
type RowContext struct {
	Machine string
	Now     time.Time
}

// Draft makes one row of a poll. A zero at is the time of the read.
func (c RowContext) Draft(id string, at time.Time, kind string, actorType event.ActorType, actor, summary string, p map[string]any) event.Draft {
	if at.IsZero() {
		at = c.Now
	}
	body, _ := json.Marshal(p) // strings, numbers and lists of them always marshal
	return event.Draft{ID: id, At: at, Kind: kind, Machine: c.Machine, ActorType: actorType, Actor: actor, Via: "poll",
		Summary: app.ClipWithEllipsis(strings.Join(strings.Fields(summary), " "), event.MaxSummary), Payload: body}
}

// Budget is the quota of a login at a vendor (ci.json CIBudget).
type Budget struct {
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"resetAt"`
}

// VendorRunArgs is the args of the action vendor.run (app-call.json VendorRunArgs). Set Project or Account.
type VendorRunArgs struct {
	Project string   `json:"project,omitempty"`
	Account string   `json:"account,omitempty"`
	Args    []string `json:"args"`
	Cwd     string   `json:"cwd,omitempty"`
}

// VendorRunOutput is the data of a vendor.run result (app-call.json VendorRunOutput).
type VendorRunOutput struct {
	Vendor    string `json:"vendor"`
	Account   string `json:"account"`
	Exit      int    `json:"exit"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
	TimedOut  bool   `json:"timedOut,omitempty"`
	Ms        int64  `json:"ms"`
}

// VendorCLIRow is one row of the data of vendor.list (app-call.json VendorCLIRow).
// Path is the binary that vendor.run runs. An app before OVERSIRE-580 sends no State.
type VendorCLIRow struct {
	Provider   string   `json:"provider"`
	Vendor     string   `json:"vendor"`
	Binary     string   `json:"binary"`
	Path       string   `json:"path,omitempty"`
	Version    string   `json:"version,omitempty"`
	MinVersion string   `json:"minVersion,omitempty"`
	Source     string   `json:"source,omitempty"`
	State      string   `json:"state,omitempty"`
	Accounts   []string `json:"accounts"`
	Projects   []string `json:"projects"`
	OwnVersion string   `json:"ownVersion,omitempty"`
	Job        string   `json:"job,omitempty"`
}

// VendorCatalog is the data of the action vendor.catalog (app-call.json VendorCatalog): each vendor that OverSire
// has, also with no account.
type VendorCatalog struct {
	Vendors []VendorKind `json:"vendors"`
}

// VendorKind is one vendor. A page draws the account form from its fields.
type VendorKind struct {
	Provider string        `json:"provider"`
	Layer    string        `json:"layer"`
	Name     string        `json:"name"`
	Fields   []VendorField `json:"fields"`
	Auth     []string      `json:"auth"` // as VendorAccountRow.Auth
}

// VendorField is one value of an account form. A field of the kind secret goes in the arg token.
type VendorField struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Kind     string   `json:"kind"` // text, secret, url or choice
	Choices  []string `json:"choices,omitempty"`
	Optional bool     `json:"optional,omitempty"`
	Help     string   `json:"help,omitempty"`
}

// VendorAccountRow is one row of the data of vendorAccount.list (app-call.json VendorAccountRow).
// It holds no token.
type VendorAccountRow struct {
	ID          string            `json:"id"`
	Provider    string            `json:"provider"`
	DisplayName string            `json:"displayName"`
	Layer       string            `json:"layer"`
	Values      map[string]string `json:"values"`
	Auth        []string          `json:"auth"`
	Secret      string            `json:"secret"`
	State       string            `json:"state"`
	User        string            `json:"user,omitempty"`
	Error       string            `json:"error,omitempty"`
	Projects    []string          `json:"projects"`
	Live        string            `json:"live,omitempty"`
}

// VendorAccountAddArgs is the args of the action vendorAccount.add (app-call.json VendorAccountAddArgs).
// Token is a secret: it goes on stdin of the command and never in a log.
type VendorAccountAddArgs struct {
	Provider  string            `json:"provider"`
	Values    map[string]string `json:"values"`
	Token     string            `json:"token,omitempty"`
	Replace   bool              `json:"replace,omitempty"`
	Replacing string            `json:"replacing,omitempty"`
}

// VendorActionArgs is the args of the actions vendor.install and vendor.remove (app-call.json VendorActionArgs).
type VendorActionArgs struct {
	Vendor string `json:"vendor"`
}

// VendorChange is the data of a vendor.install or vendor.remove result (app-call.json VendorChange).
type VendorChange struct {
	Vendor   string `json:"vendor"`
	Binary   string `json:"binary"`
	Action   string `json:"action"`
	Version  string `json:"version,omitempty"`
	Previous string `json:"previous,omitempty"`
	Path     string `json:"path,omitempty"`
	Release  string `json:"release,omitempty"`
}

// Problem tells why the app does not run the binary, or "" for state ok and for no state.
// The texts are those of VendorBinary.problem in the app.
func (r VendorCLIRow) Problem() string {
	hint := "Run `oversire vendor install " + r.Provider + "`."
	if r.Binary == "gh" {
		hint = "Install gh with Homebrew: `brew install gh`."
	}
	switch r.State {
	case "missing":
		return r.Binary + " is not installed. " + hint
	case "old":
		if r.Version == "" {
			return r.Binary + " at " + r.Path + " gives no version. OverSire needs " + r.MinVersion + " or newer. " + hint
		}
		return r.Binary + " " + r.Version + " is older than " + r.MinVersion + ". " + hint
	}
	return ""
}

// VendorSkillArgs is the args of the action vendor.skill (app-call.json VendorSkillArgs).
type VendorSkillArgs struct {
	Vendor string `json:"vendor"`
}

// VendorSkillOutput is the data of a vendor.skill result (app-call.json VendorSkillOutput).
// Reference is skill, help or notInstalled.
type VendorSkillOutput struct {
	Vendor    string `json:"vendor"`
	Binary    string `json:"binary"`
	Path      string `json:"path,omitempty"`
	Reference string `json:"reference"`
	Markdown  string `json:"markdown"`
}

// VendorAccountState is the poll state of one account of the daemon (vendor-data.json VendorAccountState).
type VendorAccountState struct {
	Account      AccountID  `json:"account"`
	Ready        bool       `json:"ready"`
	PolledAt     *time.Time `json:"polledAt,omitempty"`
	BlockedUntil *time.Time `json:"blockedUntil,omitempty"`
	Error        string     `json:"error,omitempty"`
	Live         string     `json:"live,omitempty"`
}

// VendorFailure is the failed read of one place: a repo, or <account id>/<project id>.
type VendorFailure struct {
	Place string `json:"place"`
	Error string `json:"error"`
}

// VendorProjectLink ties a project identifier to the account of its tracker.
type VendorProjectLink struct {
	Identifier string    `json:"identifier"`
	Account    AccountID `json:"account"`
}

// Values of PairResult.Role.
const (
	DeviceRoleClient   = "client"
	DeviceRoleRunner   = "runner"
	DeviceRoleReporter = "reporter"
)

// CloudLoginResult is the data of the action cloud.login (account.json). It holds no token. Role is empty for an old relay.
type CloudLoginResult struct {
	URL    string `json:"url"`
	Device string `json:"device"`
	Role   string `json:"role,omitempty"`
}

// PairResult is the answer of POST /pair on the hub (account.json). The token shows only once.
type PairResult struct {
	Token     string `json:"token"`
	DeviceID  string `json:"deviceId"`
	Role      string `json:"role"`
	Account   string `json:"account"`
	HookRoute string `json:"hookRoute"`
}

// WhoAmI is the answer of GET /v1/whoami on the hub (account.json). An old relay sends only deviceId.
type WhoAmI struct {
	DeviceID  string `json:"deviceId"`
	Role      string `json:"role,omitempty"`
	Account   string `json:"account,omitempty"`
	HookRoute string `json:"hookRoute,omitempty"`
}

// CloudHandover is the sign-in that the app gives to the home daemon, PUT /v1/cloud/account (account.json).
type CloudHandover struct {
	Hub    string `json:"hub"`
	Device string `json:"device"`
	Token  string `json:"token"`
	On     bool   `json:"on"`
}

// LogValue leaves the token out.
func (h CloudHandover) LogValue() slog.Value {
	return slog.GroupValue(slog.String("hub", h.Hub), slog.String("device", h.Device), slog.Bool("on", h.On))
}

// CloudHandoverAnswer tells what the daemon did with the sign-in of the app.
type CloudHandoverAnswer struct {
	Taken     bool `json:"taken"`
	SignedOut bool `json:"signedOut"` // a person signed this device out on the daemon
}

// The vendor and account kinds. Contract: event-kinds.json.
const (
	KindVendorCall      = "vendor.call"
	KindVendorInstalled = "vendor.installed"
	KindVendorRemoved   = "vendor.removed"
	KindAccountChanged  = "account.changed"
	KindAccountRemoved  = "account.removed"
)

// VendorRefresh asks for a read now (vendor-data.json VendorRefresh). Wait is in seconds.
type VendorRefresh struct {
	Projects []ProjectRef `json:"projects,omitempty"`
	Repos    []string     `json:"repos,omitempty"`
	Wait     int          `json:"wait,omitempty"`
	Marks    []VendorMark `json:"marks,omitempty"`
	Hint     bool         `json:"hint,omitempty"`
}

// VendorRefreshAnswer is the answer to a VendorRefresh (vendor-data.json VendorRefreshAnswer).
type VendorRefreshAnswer struct {
	Done   bool            `json:"done"`
	Failed []VendorFailure `json:"failed"`
}
