//go:build windows

package verify

import "os/exec"

// setup does nothing: a cancel kills the process, not its children.
func setup(cmd *exec.Cmd) {}

func exitCode(ee *exec.ExitError) int { return ee.ExitCode() }

// lookPath uses the PATH of the daemon. Windows has no PATH lookup for another env.
func lookPath(name, _ string) (string, error) { return exec.LookPath(name) }

// lowPriority: Windows has no low priority wrapper.
func lowPriority(argv []string) []string { return argv }
