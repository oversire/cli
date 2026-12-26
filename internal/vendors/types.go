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

//contract:refs
type AccountID struct {
	Provider string `json:"provider" contract:"ref=ProviderID"`
	ID       string `json:"id" contract:"minLength=1"`
}

//contract:refs
type PersonRef struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Login string `json:"login,omitempty"`
}

//contract:refs
type RepoRef struct {
	Account AccountID `json:"account"`
	// org/repo or group/sub/project
	Path string `json:"path"`
	URL  string `json:"url" contract:"format=uri"`
}

// One person, joined from trackers, code hosts and machines. Empty lists stay out.
//
//contract:refs
type PersonDetail struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Login string `json:"login,omitempty"`
	Email string `json:"email,omitempty"`
	// The accounts that know the person: <provider>:<account>.
	Sources []string `json:"sources,omitempty"`
	// The machines of the person, by name.
	Machines []string `json:"machines,omitempty"`
}

//contract:refs
type ProjectRef struct {
	Account AccountID `json:"account"`
	ID      string    `json:"id"`
	// A label, for example OVERSIRE. Not part of the identity.
	Key string `json:"key,omitempty"`
}

//contract:refs
type ItemRef struct {
	Project ProjectRef `json:"project"`
	ID      string     `json:"id"`
	Key     string     `json:"key"`
	URL     string     `json:"url" contract:"format=uri"`
}

// StoreKey is "<account id>/<id>", the same as ProjectRef.storeKey in the app.
func (p ProjectRef) StoreKey() string { return p.Account.ID + "/" + p.ID }

// SettingsProject gives the project as the settings functions read it.
func (p ProjectRef) SettingsProject(identifier string) settings.Project {
	return settings.Project{Account: p.Account.ID, ID: p.ID, Identifier: identifier}
}

// ItemAreasID is the store id of the item records (ItemAreas.id(of:) in the app).
func (r ItemRef) ItemAreasID() string { return r.Project.StoreKey() + "/" + r.ID }

// Go-only: ProviderEvent is a hint that a subject changed (provider-event.json).
//
//contract:provider-event root
type ProviderEvent struct {
	// Delivery id. The merge step drops repeats.
	ID       string    `json:"id" contract:"minLength=1"`
	Schema   int       `json:"schema" contract:"const=1"`
	Provider string    `json:"provider" contract:"ref=refs.ProviderID"`
	Account  AccountID `json:"account"`
	// Open set: item, comment, intake, change, run, job, push, session.
	Kind string `json:"kind"`
	// created, updated, completed, deleted, and vendor words.
	Action  string           `json:"action"`
	Subject event.SubjectRef `json:"subject"`
	At      time.Time        `json:"at" contract:"format=date-time"`
	Summary *EventSummary    `json:"summary,omitempty"`
}

// Enough for a notice without a fetch.
//
//contract:provider-event
type EventSummary struct {
	Title      string `json:"title,omitempty"`
	Status     string `json:"status,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	Actor      string `json:"actor,omitempty"`
}

// The answer of GET /v1/events?after=<seq>, on the cloud hub and on a daemon. The app reads it as CloudEventsPage.
//
//contract:daemon
type EventsPage struct {
	Events []ProviderEvent `json:"events" contract:"items.ref=provider-event.root"`
	// The newest seq.
	Head int64 `json:"head" contract:"minimum=0"`
	// The after value of the next call.
	Next int64 `json:"next" contract:"minimum=0"`
	More bool  `json:"more"`
	// The log lost events after the after value. The reader does a full read.
	Truncated bool `json:"truncated"`
}

// Names the actor of a change that the app or an agent made.
//
//contract:vendor-data
type VendorMark struct {
	Kind string `json:"kind" contract:"enum=item|epic|run"`
	ID   string `json:"id" contract:"minLength=1"`
	// Only a run.
	Attempt int `json:"attempt,omitempty" contract:"minimum=1"`
	// The status option id that the app wrote. The poll then gives no state row.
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

// Same as Swift RateBudget.
// Go-only: the quota of a login at a vendor.
//
//contract:ci CIBudget
type Budget struct {
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"resetAt"`
}

// The args of the action vendor.run. The app runs the vendor CLI of an account with the token of its Keychain
// (OVERSIRE-567). Give exactly one of project and account. project is a project key and the app takes its tracker
// account. account is <provider>:<id> or <id>. args is the command of the vendor CLI with its flags, command
// first. cwd is the working folder. The app serves vendor.list, vendor.run and vendor.skill only from the CLI
// (this Mac or a paired cli device), never from a member call. A paired CLI sends no cwd. The app ignores cwd for
// a call with client.
//
//contract:app-call
//contract:raw {"oneOf": [{"required": ["project"]}, {"required": ["account"]}]}
type VendorRunArgs struct {
	Project string   `json:"project,omitempty" contract:"minLength=1"`
	Account string   `json:"account,omitempty" contract:"minLength=1"`
	Args    []string `json:"args" contract:"minItems=1"`
	Cwd     string   `json:"cwd,omitempty" contract:"minLength=1"`
}

// The data of a vendor.run result. A vendor exit that is not 0 still gives status ok. truncated: the app cut
// stdout or stderr. timedOut: the app stopped the process (status failed, with this data).
//
//contract:app-call
type VendorRunOutput struct {
	// The vendor CLI, for example plane-cli.
	Vendor string `json:"vendor" contract:"minLength=1"`
	// <provider>:<id>.
	Account   string `json:"account" contract:"minLength=1"`
	Exit      int    `json:"exit"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
	TimedOut  bool   `json:"timedOut,omitempty"`
	Ms        int64  `json:"ms" contract:"minimum=0"`
}

// One row of the data of vendor.list (an array). path is the binary that vendor.run runs. path is absent when the
// vendor CLI is not installed. No state: an app before this change.
//
//contract:app-call
type VendorCLIRow struct {
	Provider string `json:"provider" contract:"minLength=1"`
	// The display name of the provider.
	Vendor string `json:"vendor" contract:"minLength=1"`
	Binary string `json:"binary" contract:"minLength=1"`
	Path   string `json:"path,omitempty" contract:"minLength=1"`
	// The version that the binary gives for --version.
	Version string `json:"version,omitempty" contract:"minLength=1"`
	// The lowest version that vendor.run runs.
	MinVersion string   `json:"minVersion,omitempty" contract:"minLength=1"`
	Source     string   `json:"source,omitempty" contract:"enum=oversire|path type=string"`
	State      string   `json:"state,omitempty" contract:"enum=ok|old|missing type=string"`
	Accounts   []string `json:"accounts"`
	Projects   []string `json:"projects"`
	// The version of the OverSire copy in ~/.config/oversire/vendors, also when the PATH copy wins.
	OwnVersion string `json:"ownVersion,omitempty" contract:"minLength=1"`
	// An install or a remove that runs now.
	Job string `json:"job,omitempty" contract:"enum=installing|removing type=string"`
}

// The data of the action vendor.catalog: each vendor that OverSire has.
//
//contract:app-call
type VendorCatalog struct {
	Vendors []VendorKind `json:"vendors"`
}

// One vendor. A page draws the account form from its fields.
//
//contract:app-call
type VendorKind struct {
	Provider string        `json:"provider" contract:"minLength=1"`
	Layer    string        `json:"layer" contract:"enum=tracker|codeHost|ci type=string"`
	Name     string        `json:"name" contract:"minLength=1"`
	Fields   []VendorField `json:"fields"`
	// As VendorAccountRow.auth.
	Auth []string `json:"auth"`
}

// One value of an account form. A field of the kind secret goes in the arg token.
//
//contract:app-call
type VendorField struct {
	Key      string   `json:"key" contract:"minLength=1"`
	Label    string   `json:"label"`
	Kind     string   `json:"kind" contract:"enum=text|secret|url|choice type=string"` // text, secret, url or choice
	Choices  []string `json:"choices,omitempty"`
	Optional bool     `json:"optional,omitempty"`
	Help     string   `json:"help,omitempty"`
}

// One row of the data of vendorAccount.list (an array) and the data of vendorAccount.check and vendorAccount.add.
// id is <provider>:<id>. values holds the fields that are not secret. secret is set, missing, gh (the gh login) or
// none (a vendor that is a part of the daemon). state is ok, failed, checking or notChecked. No field holds a
// token.
//
//contract:app-call
type VendorAccountRow struct {
	ID          string `json:"id" contract:"minLength=1"`
	Provider    string `json:"provider" contract:"minLength=1"`
	DisplayName string `json:"displayName" contract:"minLength=1"`
	// tracker, codeHost or ci. Empty when the provider is not registered.
	Layer  string            `json:"layer"`
	Values map[string]string `json:"values"`
	// token, cli:<name>, localApp, cloudApp or builtin.
	Auth   []string `json:"auth"`
	Secret string   `json:"secret" contract:"enum=set|missing|gh|none type=string"`
	State  string   `json:"state" contract:"enum=ok|failed|checking|notChecked type=string"`
	// The person that the last check found.
	User string `json:"user,omitempty"`
	// The reason of a failed check.
	Error    string   `json:"error,omitempty"`
	Projects []string `json:"projects"`
	// The live feed state of an account that has one: live, connecting, retrying, stopped or off.
	Live string `json:"live,omitempty"`
}

// The args of the action vendorAccount.add. values holds the fields that are not secret, for example workspace or
// server. token is a secret. Only a person on the home machine runs vendorAccount.add, never an agent. replace
// changes an account that exists. replacing is <provider>:<id> of the account that a form changes. A change with
// no token keeps the stored one.
// Go-only: token goes on stdin of the command and never in a log.
//
//contract:app-call
type VendorAccountAddArgs struct {
	Provider  string            `json:"provider" contract:"minLength=1"`
	Values    map[string]string `json:"values"`
	Token     string            `json:"token,omitempty" contract:"minLength=1 writeOnly"`
	Replace   bool              `json:"replace,omitempty"`
	Replacing string            `json:"replacing,omitempty" contract:"minLength=1"`
}

// The args of the actions vendor.install and vendor.remove (OVERSIRE-582). vendor is a provider id, for example
// plane. The app serves them only from the local CLI, never from a member call.
//
//contract:app-call
type VendorActionArgs struct {
	Vendor string `json:"vendor" contract:"minLength=1"`
}

// The data of a vendor.install or vendor.remove result. installed: a first install. updated: a new version
// replaced the OverSire copy (previous). unchanged: the newest version is installed already, or remove found no
// OverSire copy. removed: the OverSire copy is gone. path is the OverSire copy after the change. release is the
// source of the archive.
//
//contract:app-call
type VendorChange struct {
	// The provider id.
	Vendor   string `json:"vendor" contract:"minLength=1"`
	Binary   string `json:"binary" contract:"minLength=1"`
	Action   string `json:"action" contract:"enum=installed|updated|unchanged|removed type=string"`
	Version  string `json:"version,omitempty" contract:"minLength=1"`
	Previous string `json:"previous,omitempty" contract:"minLength=1"`
	Path     string `json:"path,omitempty" contract:"minLength=1"`
	Release  string `json:"release,omitempty" contract:"enum=trebi-catalog|github-release type=string"`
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

// The args of the action vendor.skill. vendor is a provider id: plane, bigtimer or github. The app serves
// vendor.skill only from the local CLI, never from a member call. It is a read and writes no event.
//
//contract:app-call
type VendorSkillArgs struct {
	Vendor string `json:"vendor" contract:"minLength=1"`
}

// The data of a vendor.skill result. markdown is an OverSire header, then the skill text of the vendor CLI
// (reference skill), a pointer to its help (help), or the install text (notInstalled). path is absent when the
// vendor CLI is not installed.
//
//contract:app-call
type VendorSkillOutput struct {
	// The provider id.
	Vendor    string `json:"vendor" contract:"minLength=1"`
	Binary    string `json:"binary" contract:"minLength=1"`
	Path      string `json:"path,omitempty" contract:"minLength=1"`
	Reference string `json:"reference" contract:"enum=skill|help|notInstalled type=string"`
	Markdown  string `json:"markdown"`
}

// The poll state of one account.
//
//contract:vendor-data
type VendorAccountState struct {
	Account AccountID `json:"account"`
	// Each feed of the account had a first read.
	Ready    bool       `json:"ready"`
	PolledAt *time.Time `json:"polledAt,omitempty"`
	// The vendor allows no call before this time.
	BlockedUntil *time.Time `json:"blockedUntil,omitempty"`
	Error        string     `json:"error,omitempty"`
	// Only an account with a live feed.
	Live string `json:"live,omitempty" contract:"enum=off|connecting|live|retrying|stopped"`
}

// Who reads the vendor data, and if it is complete.
//
//contract:vendor-data
type VendorDataState struct {
	Ready   bool   `json:"ready"`
	Polling bool   `json:"polling"`
	Reader  string `json:"reader" contract:"enum=daemon|app|none"`
	// What has no data.
	Missing  []string             `json:"missing"`
	Accounts []VendorAccountState `json:"accounts"`
}

// Go-only: VendorFailure is the failed read of one place: a repo, or <account id>/<project id>.
type VendorFailure struct {
	// A repo, or <account id>/<project id>.
	Place string `json:"place"`
	Error string `json:"error"`
}

// The tracker account of a project identifier.
//
//contract:daemon
type VendorProjectLink struct {
	Identifier string    `json:"identifier" contract:"minLength=1"`
	Account    AccountID `json:"account"`
}

// Values of PairResult.Role.
const (
	DeviceRoleClient   = "client"
	DeviceRoleRunner   = "runner"
	DeviceRoleReporter = "reporter"
)

// What a login of this Mac to OverSire Cloud gives (the action cloud.login). It holds no token. The role is absent
// when an old relay has no whoami.
//
//contract:account
type CloudLoginResult struct {
	URL    string `json:"url" contract:"minLength=1"`
	Device string `json:"device"`
	Role   string `json:"role,omitempty" contract:"ref=DeviceRole"`
}

// The answer to POST /pair {code, name}. The token shows only once. The app keeps it in the Keychain.
//
//contract:account
type PairResult struct {
	Token     string `json:"token" contract:"pattern=^[0-9a-f]{64}$"`
	DeviceID  string `json:"deviceId" contract:"pattern=^[0-9A-F]{16}$"`
	Role      string `json:"role" contract:"ref=DeviceRole"`
	Account   string `json:"account" contract:"minLength=1"`
	HookRoute string `json:"hookRoute" contract:"ref=HookRoute"`
}

// The answer to GET /v1/whoami. An old relay sends only deviceId. An old device token has a null account until the
// single-tenant migration.
//
//contract:account
type WhoAmI struct {
	DeviceID  string `json:"deviceId" contract:"minLength=1"`
	Role      string `json:"role,omitempty" contract:"ref=DeviceRole"`
	Account   string `json:"account,omitempty" contract:"type=string|null"`
	HookRoute string `json:"hookRoute,omitempty" contract:"ref=HookRoute anyOfNull"`
}

// The sign-in that the app gives to the home daemon (PUT /v1/cloud/account). The token is a secret: no log and no
// answer holds it.
//
//contract:account
type CloudHandover struct {
	Hub    string `json:"hub" contract:"minLength=1"`
	Device string `json:"device" contract:"minLength=1"`
	Token  string `json:"token" contract:"minLength=1"`
	On     bool   `json:"on"`
}

// LogValue leaves the token out.
func (h CloudHandover) LogValue() slog.Value {
	return slog.GroupValue(slog.String("hub", h.Hub), slog.String("device", h.Device), slog.Bool("on", h.On))
}

// The answer to PUT /v1/cloud/account. taken: the daemon keeps the sign-in now. signedOut: a person signed this
// device out on the daemon, so the app turns its live updates off.
//
//contract:account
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

// A request for a read now.
//
//contract:vendor-data
type VendorRefresh struct {
	Projects []ProjectRef `json:"projects,omitempty"`
	Repos    []string     `json:"repos,omitempty"`
	// The most seconds that the answer waits for the reads.
	Wait  int          `json:"wait,omitempty" contract:"minimum=0 maximum=60"`
	Marks []VendorMark `json:"marks,omitempty"`
	// Read soon and answer at once.
	Hint bool `json:"hint,omitempty"`
}

// Go-only: VendorRefreshAnswer is the answer to a VendorRefresh (vendor-data.json VendorRefreshAnswer).
//
//contract:vendor-data
type VendorRefreshAnswer struct {
	// Each read ended.
	Done   bool            `json:"done"`
	Failed []VendorFailure `json:"failed"`
}
