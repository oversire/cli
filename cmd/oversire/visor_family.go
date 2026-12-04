package main

// visorHelp is the part of the main usage text for visor. main() runs the command (visor.go), also on Windows.
const visorHelp = `  oversire visor ls | session | workdir | project | harness | status
                                                       show and control the agent sessions of the daemon
`

func init() {
	addFamily(family{name: "visor", order: 200, usage: visorHelp})
}
