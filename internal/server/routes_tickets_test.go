package server_test

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A new home copies the rows and the files of the old home. The old home refuses writes until it releases them.
func TestHomeTakesTickets(t *testing.T) {
	old, _, _ := builtintest.Store(t)
	taken, _, _ := builtintest.Store(t)
	from, to := server.NewTicketHome(old), server.NewTicketHome(taken)
	var broken atomic.Bool
	mux := http.NewServeMux()
	for _, route := range from.Routes() {
		mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("sha") != "" && broken.Load() {
				http.Error(w, "no", http.StatusInternalServerError)
				return
			}
			route.Handle(w, r.WithContext(server.WithCaller(r.Context(), server.Caller{Kind: "daemon"})))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if records, offline, err := to.TakeHome(t.Context(), srv.URL, ""); err != nil || offline || records != 0 {
		t.Fatalf("a home with no tickets: %d %v %v", records, offline, err)
	}
	from.Release()
	sha, _, err := old.PutBytes(t.Context(), strings.NewReader("a screenshot"))
	must(t, err)
	projects, err := old.Apply(t.Context(), tracker.Batch{Ops: []tracker.Op{
		tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "ABC", Name: "ABC"}},
	}})
	must(t, err)
	_, err = old.Apply(t.Context(), tracker.Batch{Ops: []tracker.Op{
		tracker.CreateItem{Project: projects[0].ID, As: "i", ItemDraft: tracker.ItemDraft{Title: "one"}},
		tracker.AddComment{Item: "@i", Body: "note"},
		tracker.AddFile{Item: "@i", Name: "a.png", SHA256: sha},
	}})
	must(t, err)

	// A copy that fails leaves the old home frozen until the release.
	broken.Store(true)
	if _, _, err := to.TakeHome(t.Context(), srv.URL, ""); err == nil {
		t.Fatal("a copy with no file passed")
	}
	from.Release()
	_, err = old.EnsureUser(t.Context(), "flarco")
	must(t, err)

	broken.Store(false)
	records, offline, err := to.TakeHome(t.Context(), srv.URL, "")
	if err != nil || offline || records == 0 {
		t.Fatal(records, offline, err)
	}
	want, err := old.Export(t.Context(), io.Discard)
	must(t, err)
	got, err := taken.Export(t.Context(), io.Discard)
	must(t, err)
	if !maps.Equal(got, want) || got["items"] != 1 || got["comments"] != 1 || got["files"] != 1 {
		t.Errorf("counts %v, want %v", got, want)
	}
	hashes, err := taken.Hashes(t.Context())
	if err != nil || len(hashes) != 1 {
		t.Fatalf("%q %v", hashes, err)
	}
	if data, err := os.ReadFile(taken.Path(hashes[0])); err != nil || string(data) != "a screenshot" {
		t.Errorf("file %q %v", data, err)
	}
	_, err = old.EnsureUser(t.Context(), "flarco")
	if !errors.Is(err, tracker.ErrFrozen) || err.Error() != "The home moves now. Try again in a minute." {
		t.Errorf("a write of the old home: %v", err)
	}
}
