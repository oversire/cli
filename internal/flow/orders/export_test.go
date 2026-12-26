package orders

// AllowList is the content of allow.json, for the tests of the list.
type AllowList = allowList

// Journal gives the journal of the runner.
func (r *Runner) Journal() Journal { return r.journal }
