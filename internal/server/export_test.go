package server

const (
	MaxFiles     = maxFiles
	MaxFileBytes = maxFileBytes
	LagReset     = lagReset
	LeaseIdle    = leaseIdle
)

var TurnFrames = turnFrames

// LogErrors writes the workspaces errors as a call of GET /v1/workspaces does.
func (a *Runtimes) LogErrors(errs map[string]string) { a.logErrors(errs) }
