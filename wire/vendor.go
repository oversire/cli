package wire

import "github.com/oversire/cli/internal/vendors"

// The vendor types of app-call.json and vendor-data.json that internal/vendors holds.
type (
	VendorRunArgs        = vendors.VendorRunArgs
	VendorRunOutput      = vendors.VendorRunOutput
	VendorCLIRow         = vendors.VendorCLIRow
	VendorCatalog        = vendors.VendorCatalog
	VendorKind           = vendors.VendorKind
	VendorField          = vendors.VendorField
	VendorAccountRow     = vendors.VendorAccountRow
	VendorAccountAddArgs = vendors.VendorAccountAddArgs
	VendorActionArgs     = vendors.VendorActionArgs
	VendorChange         = vendors.VendorChange
	VendorSkillArgs      = vendors.VendorSkillArgs
	VendorSkillOutput    = vendors.VendorSkillOutput
	VendorAccountState   = vendors.VendorAccountState
	VendorFailure        = vendors.VendorFailure
	VendorProjectLink    = vendors.VendorProjectLink
)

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

// VendorRefreshAnswer is the answer to a VendorRefresh (vendor-data.json VendorRefreshAnswer).
type VendorRefreshAnswer struct {
	Done   bool            `json:"done"`
	Failed []VendorFailure `json:"failed"`
}
