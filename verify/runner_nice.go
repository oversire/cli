//go:build !darwin && !windows

package verify

// background runs the command with a lower CPU priority.
func background(argv []string) []string {
	return append([]string{"nice", "-n", "10"}, argv...)
}
