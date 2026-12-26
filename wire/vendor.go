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
