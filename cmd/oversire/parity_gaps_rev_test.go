package main

// Gaps of F-REV (OVERSIRE-652). The family sub-item deletes this file and adds its commands to review_human_test.go.
func init() {
	gap("F-REV", "GET /v1/reviews/{key}", "review show KEY [--kind code|plan] [--json]")
	gap("F-REV", "GET /v1/reviews/{key}/diff", "review diff KEY [--repo R]")
	gap("F-REV", "POST /v1/reviews/{key}/comments", "review comment KEY --file F --line N --body-file F")
	gap("F-REV", "PATCH /v1/reviews/{key}/comments/{id}", "review comment edit KEY ID")
	gap("F-REV", "DELETE /v1/reviews/{key}/comments/{id}", "review comment rm KEY ID")
	gap("F-REV", "POST /v1/reviews/{key}/submit", "review submit KEY --verdict approve|changes [--body-file F]")
	gap("F-REV", "POST /v1/reviews/{key}/fix", "review fix KEY")
}
