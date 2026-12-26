package settings

// intake makes an intake item, agent also starts a session on it, item adds to an item, session types into a
// session of the home.
//
//contract:snap
type SnapTarget string

const (
	SnapToIntake  SnapTarget = "intake"
	SnapToAgent   SnapTarget = "agent"
	SnapToItem    SnapTarget = "item"
	SnapToSession SnapTarget = "session"
)
