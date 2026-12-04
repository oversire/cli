package main

// Gaps of F-MAC (OVERSIRE-652). The family sub-item deletes this file and adds its commands to machine_test.go.
func init() {
	gap("F-MAC", "GET /v1/group/peers", "group peers [--json]")
	gap("F-MAC", "POST /v1/group/ask", "group ask <host>")
	gap("F-MAC", "machine.sessions", "machine sessions M")
	gap("F-MAC", "session.read", "machine read M SESSION [--lines N]")
	gap("F-MAC", "order.get", "machine order M ID")
	gap("F-MAC", "session.ask", "machine ask M SESSION \"<text>\" (humanOnly)")
	gap("F-MAC", "order.start", "machine start M KEY --repo PATH [--agent A] (humanOnly)")
	gap("F-MAC", "question.answerRemote", "question answer ID --machine M ...")
}
