//go:build !darwin && !linux

package proc

// Children gives no children on this system.
func Children(int) ([]Child, error) { return nil, nil }
