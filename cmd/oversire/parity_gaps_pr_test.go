package main

// Gaps of F-PR (OVERSIRE-652). The family sub-item deletes this file and adds its commands to pr_test.go.
func init() {
	gap("F-PR", "pr.list", "pr ls [--repo R]")
	gap("F-PR", "pr.get", "pr show N")
	gap("F-PR", "pr.approve", "pr approve N [--repo R] (agent right)")
	gap("F-PR", "pr.requestChanges", "pr request-changes N [--repo R] (agent right)")
	gap("F-PR", "pr.comment", "pr comment N [--repo R] (agent right)")
	gap("F-PR", "pr.merge", "pr merge N [--repo R] (agent right)")
	gap("F-PR", "pr.close", "pr close N [--repo R] (agent right)")
	gap("F-PR", "pr.deleteBranch", "pr delete-branch N [--repo R] (agent right)")
}
