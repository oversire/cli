package proc

// reaped is always true: Windows has no zombie processes.
func reaped(int) bool { return true }
