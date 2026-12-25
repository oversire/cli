package wire

import (
	"log/slog"
	"time"
)

// VendorRunArgs is the args of the app call vendor.run (app-call.json VendorRunArgs). Set Project or Account.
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

// VendorAccountAddArgs is the args of the app call vendorAccount.add (app-call.json VendorAccountAddArgs).
// Token is a secret: it goes on stdin of the command and never in a log.
type VendorAccountAddArgs struct {
	Provider  string            `json:"provider"`
	Values    map[string]string `json:"values"`
	Token     string            `json:"token,omitempty"`
	Replace   bool              `json:"replace,omitempty"`
	Replacing string            `json:"replacing,omitempty"`
}

// VendorActionArgs is the args of the app calls vendor.install and vendor.remove (app-call.json VendorActionArgs).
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

// VendorSkillArgs is the args of the app call vendor.skill (app-call.json VendorSkillArgs).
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

// VendorAccountsSync is the body of PUT /v1/vendor-accounts (daemon.json VendorAccountsSync).
// Nil Projects keeps the stored links.
type VendorAccountsSync struct {
	Accounts []VendorAccountSecret `json:"accounts"`
	Projects *[]VendorProjectLink  `json:"projects,omitempty"`
}

// VendorAccountSecret is one account of the app with its token. The token is a secret.
type VendorAccountSecret struct {
	Account AccountID         `json:"account"`
	Values  map[string]string `json:"values"`
	Token   string            `json:"token,omitempty"`
}

// LogValue leaves the token out.
func (v VendorAccountSecret) LogValue() slog.Value {
	return slog.GroupValue(slog.String("account", v.Account.Provider+":"+v.Account.ID), slog.Any("values", v.Values))
}

// String leaves the token out.
func (v VendorAccountSecret) String() string { return v.LogValue().String() }

// VendorProjectLink ties a project identifier to the account of its tracker.
type VendorProjectLink struct {
	Identifier string    `json:"identifier"`
	Account    AccountID `json:"account"`
}

// VendorAccountsSyncResult is the answer of PUT /v1/vendor-accounts. Accounts is the number that the daemon keeps.
type VendorAccountsSyncResult struct {
	Accounts int                    `json:"accounts"`
	Refused  []VendorAccountRefusal `json:"refused"`
}

// VendorAccountRefusal is a row that the daemon did not take. Reason is needsToken or noTokenAllowed.
type VendorAccountRefusal struct {
	Account AccountID `json:"account"`
	Reason  string    `json:"reason"`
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

// VendorDataState tells who reads the vendor data (vendor-data.json VendorDataState).
// Reader is daemon, app or none.
type VendorDataState struct {
	Ready    bool                 `json:"ready"`
	Polling  bool                 `json:"polling"`
	Reader   string               `json:"reader"`
	Missing  []string             `json:"missing"`
	Accounts []VendorAccountState `json:"accounts"`
}

// VendorMark names the actor of a change that the app or an agent made (vendor-data.json VendorMark).
// Kind is item, epic or run.
type VendorMark struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	Attempt   int       `json:"attempt,omitempty"`
	Status    string    `json:"status,omitempty"`
	ActorType ActorType `json:"actorType"`
	Actor     string    `json:"actor,omitempty"`
	Via       string    `json:"via,omitempty"`
}

// VendorRefresh asks for a read now (vendor-data.json VendorRefresh). Wait is in seconds.
type VendorRefresh struct {
	Projects []ProjectRef `json:"projects,omitempty"`
	Repos    []string     `json:"repos,omitempty"`
	Wait     int          `json:"wait,omitempty"`
	Marks    []VendorMark `json:"marks,omitempty"`
	Hint     bool         `json:"hint,omitempty"`
}

// VendorFailure is the failed read of one place: a repo, or <account id>/<project id>.
type VendorFailure struct {
	Place string `json:"place"`
	Error string `json:"error"`
}

// VendorRefreshAnswer is the answer to a VendorRefresh (vendor-data.json VendorRefreshAnswer).
type VendorRefreshAnswer struct {
	Done   bool            `json:"done"`
	Failed []VendorFailure `json:"failed"`
}
