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
	VendorMark           = vendors.VendorMark
	VendorRefresh        = vendors.VendorRefresh
	VendorRefreshAnswer  = vendors.VendorRefreshAnswer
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
