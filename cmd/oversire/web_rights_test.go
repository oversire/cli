package main

import (
	"testing"

	webserver "github.com/oversire/cli/internal/server"
)

// Each entry of the rights lists of a browser names a route or an action of the daemon. goLiterals skips
// internal/server/webrights.go, so a list does not prove itself.
func TestWebRightsRoutesExist(t *testing.T) {
	code := goLiterals(t)
	for _, entry := range webserver.WebRightsRoutes() {
		if !code[entry] {
			t.Errorf("%q names no route and no action", entry)
		}
	}
}
