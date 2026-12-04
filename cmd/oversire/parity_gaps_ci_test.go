package main

// Gaps of F-CI (OVERSIRE-652). The family sub-item deletes this file and adds its commands to ci_test.go.
func init() {
	gap("F-CI", "GET /v1/ci/stats", "ci stats [--repo R] [--days N] [--json]")
	gap("F-CI", "PUT /v1/test-maps", "testmap set")
	gap("F-CI", "GET /v1/test-maps/history", "testmap history")
	gap("F-CI", "GET /v1/test-maps/revision", "testmap show --revision N")
	gap("F-CI", "GET /v1/test-maps/outline", "testmap outline")
	gap("F-CI", "POST /v1/test-maps/restore", "testmap restore")
	gap("F-CI", "POST /v1/test-maps/proposal", "testmap propose")
	gap("F-CI", "POST /v1/test-maps/decide", "testmap decide")
	gap("F-CI", "GET /v1/verify/stats", "verify stats [--json]")
	gap("F-CI", "run.ignore", "ci ignore RUN [--off]")
	gap("F-CI", "finding.fix", "verify findings fix ID [--mode item|session] [--project P] (humanOnly)")
}
