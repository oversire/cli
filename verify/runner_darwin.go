//go:build darwin

package verify

import "os"

const taskpolicy = "/usr/sbin/taskpolicy"

// lowPriority runs the command with the utility QoS clamp. The children get it too.
// Utility stays below the default level but can use the performance cores. Background (-b) can not.
func lowPriority(argv []string) []string {
	if _, err := os.Stat(taskpolicy); err != nil {
		return argv
	}
	return append([]string{taskpolicy, "-c", "utility", "--"}, argv...)
}
