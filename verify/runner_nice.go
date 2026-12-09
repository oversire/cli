//go:build !darwin && !windows

package verify

// lowPriority runs the command with a lower CPU priority.
func lowPriority(argv []string) []string {
	return append([]string{"nice", "-n", "10"}, argv...)
}
