package main

import (
	"testing"

	"github.com/oversire/cli/server"
)

// Each entry of the rights lists of a browser names a route or an action of the daemon. goLiterals skips
// server/webrights.go, so a list does not prove itself.
func TestWebRightsRoutesExist(t *testing.T) {
	code := goLiterals(t)
	for _, entry := range server.WebRightsRoutes() {
		if !code[entry] {
			t.Errorf("%q names no route and no action", entry)
		}
	}
}
