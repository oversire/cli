package wire

import "github.com/oversire/cli/internal/vendors"

// The vendor types of app-call.json and vendor-data.json that internal/vendors holds.
type (
	VendorRunArgs        = vendors.VendorRunArgs
	VendorRunOutput      = vendors.VendorRunOutput
	VendorCLIRow         = vendors.VendorCLIRow
	VendorCatalog        = vendors.VendorCatalog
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
	VendorDataState      = vendors.VendorDataState
)
