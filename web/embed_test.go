package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/oversire/cli/internal/server"
)

// The release sets OVERSIRE_REQUIRE_UI, so a binary with no web app cannot ship.
func TestUIBuilt(t *testing.T) {
	if _, err := fs.Stat(Dist(), "index.html"); err != nil {
		if os.Getenv("OVERSIRE_REQUIRE_UI") == "1" {
			t.Fatal("web/dist has no build:", err)
		}
		t.Skip("no web build")
	}
	origin := func(*http.Request) string { return "http://example.com" }
	w := httptest.NewRecorder()
	server.NewWebApp(Dist(), origin).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ui/", nil))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
}
