package main

// Gaps of F-Q (OVERSIRE-652). The family sub-item deletes this file and adds its commands to queue_test.go.
func init() {
	gap("F-Q", "queue.list", "queue ls [--project P]")
	gap("F-Q", "queue.add", "queue add KEY")
	gap("F-Q", "queue.remove", "queue rm KEY")
	gap("F-Q", "queue.move", "queue move KEY [--by N]")
	gap("F-Q", "queue.start", "queue start KEY [--root DIR] (humanOnly)")
	gap("F-Q", "queue.setSlots", "queue slots P N (humanOnly)")
	gap("F-Q", "plan.accept", "plan accept ID [--drop N,...]")
	gap("F-Q", "plan.dismiss", "plan dismiss ID")
}
