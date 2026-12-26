package settings

// SnapTarget is where a basket goes.
type SnapTarget string

const (
	SnapToIntake  SnapTarget = "intake"
	SnapToAgent   SnapTarget = "agent"
	SnapToItem    SnapTarget = "item"
	SnapToSession SnapTarget = "session"
)
