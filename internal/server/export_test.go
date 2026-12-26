package server

const (
	MaxFiles     = maxFiles
	MaxFileBytes = maxFileBytes
)

// LogErrors writes the workspaces errors as a call of GET /v1/workspaces does.
func (a *Runtimes) LogErrors(errs map[string]string) { a.logErrors(errs) }
