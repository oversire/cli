package main

// Gaps of F-MISC (OVERSIRE-652). The family sub-item deletes this file and adds its commands to item_test.go.
func init() {
	gap("F-MISC", "GET /v1/health", "daemon status (shows the health of each source)")
	gap("F-MISC", "item.setEpic", "item epic KEY <EPIC|none>")
	gap("F-MISC", "groom.undo", "groom undo P")
	gap("F-MISC", "intake.triageAll", "intake triage-all P")
	gap("F-MISC", "intake.delete", "intake delete KEY (humanOnly)")
	gap("F-MISC", "item.favorite", "item favorite KEY [--off]")
	gap("F-MISC", "item.markRead", "item read KEY (humanOnly)")
	gap("F-MISC", "people.get", "people show ID")
	gap("F-MISC", "project.updateSettings", "project settings P [--name N] [--description-file F] [--lead ID|none] [--default-assignee ID|none] [--patch-file F]")
	gap("F-MISC", "work.context", "item context KEY")
	gap("F-MISC", "insights.summary", "insights [--json]")
	gap("F-MISC", "cloud.status", "cloud status [--json]")
}
