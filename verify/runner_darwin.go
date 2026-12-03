//go:build darwin

package verify

import "os"

const taskpolicy = "/usr/sbin/taskpolicy"

// background runs the command at background priority: low CPU and I/O priority and a throttled disk.
func background(argv []string) []string {
	if _, err := os.Stat(taskpolicy); err != nil {
		return argv
	}
	return append([]string{taskpolicy, "-b", "--"}, argv...)
}
