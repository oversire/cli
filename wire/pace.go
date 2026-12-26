package wire

import "github.com/oversire/cli/internal/flow/pace"

// The pace types are in internal/flow/pace.
type (
	PaceLevel          = pace.PaceLevel
	PaceReserve        = pace.PaceReserve
	PaceApplies        = pace.PaceApplies
	PaceWork           = pace.PaceWork
	PaceAtReserveMode  = pace.PaceAtReserveMode
	PaceWake           = pace.PaceWake
	PaceAccountSetting = pace.PaceAccountSetting
	PaceSettings       = pace.PaceSettings
	PaceWindow         = pace.PaceWindow
	PaceState          = pace.PaceState
	PacePage           = pace.PacePage
	PaceHold           = pace.PaceHold
	PaceContinue       = pace.PaceContinue
	PaceWakeAnswer     = pace.PaceWakeAnswer
	PaceGateRequest    = pace.PaceGateRequest
	PaceRegistration   = pace.PaceRegistration
	PaceGateAnswer     = pace.PaceGateAnswer
)

const (
	PaceOnPace    = pace.PaceOnPace
	PaceAhead     = pace.PaceAhead
	PaceAtReserve = pace.PaceAtReserve
	PaceOff       = pace.PaceOff
	PaceUnread    = pace.PaceUnread
	PaceFailed    = pace.PaceFailed

	PaceWorkRun       = pace.PaceWorkRun
	PaceWorkAutopilot = pace.PaceWorkAutopilot
	PaceWorkDelegated = pace.PaceWorkDelegated

	PaceAtReservePark = pace.PaceAtReservePark
	PaceAtReserveHold = pace.PaceAtReserveHold
	PaceWakePace      = pace.PaceWakePace
	PaceWakeReset     = pace.PaceWakeReset

	PaceOverrideOff    = pace.PaceOverrideOff
	PaceOverrideCustom = pace.PaceOverrideCustom
	MaxPaceAccounts    = pace.MaxPaceAccounts

	PaceGo          = pace.PaceGo
	PacePark        = pace.PacePark
	PaceWait        = pace.PaceWait
	WakeByConductor = pace.WakeByConductor
	WakeByDaemon    = pace.WakeByDaemon
)

func DefaultPaceSettings() PaceSettings { return pace.DefaultPaceSettings() }
