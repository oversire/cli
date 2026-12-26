package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/flow/snap"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

func init() {
	coverRoute("POST /v1/snaps/shots", "snap add")
	coverRoute("GET /v1/snaps", "snap ls")
	coverRoute("GET /v1/snaps/{id}", "snap show")
	coverRoute("GET /v1/snaps/{id}/shots/{shot}/image", "snap export")
	coverRoute("PUT /v1/snaps/{id}", "snap set")
	coverRoute("DELETE /v1/snaps/{id}", "snap rm")
	coverRoute("POST /v1/snaps/{id}/send", "snap send")
}

func TestSnap(t *testing.T) {
	c, out, _ := testCLI(t, "")
	dir := t.TempDir()
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := mirror.Open(filepath.Join(dir, "mirror.db"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	at := time.Date(2026, 12, 25, 10, 15, 0, 0, time.UTC)
	book := snap.NewBook(snap.Options{Dir: filepath.Join(dir, "snaps"), Machine: "mbp", Settings: set,
		Rows: func(context.Context, string, wire.EventDraft) {}, Now: func() time.Time { return at }, Board: work.NewBoard(work.Options{Docs: docs.New(docs.Config{Store: m}), Settings: set})})
	mux := http.NewServeMux()
	for _, r := range webserver.SnapRoutes(book, "mbp", func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), webserver.Caller{Loopback: true})))
		})
	}
	fakeDaemon(t, c, mux)
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewNRGBA(image.Rect(0, 0, 40, 30))); err != nil {
		t.Fatal(err)
	}
	shot := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(shot, img.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	id := "2026-12-25-101500"
	edit := filepath.Join(dir, "set.json")
	for _, step := range []struct {
		args, want string
	}{
		{"snap ls", "No basket."},
		{"snap add " + shot, "to basket " + id + "."},
		{"snap ls", id},
		{"snap show " + id, "### Shot 1 · snap-1.png"},
		{"snap export " + id + " " + filepath.Join(dir, "out"), "snap-1.png"},
		{"snap set " + id + " --file " + edit, "Saved " + id},
		{"snap show " + id + " --json", `"note": "The total is wrong."`},
		{"snap rm " + id, "Removed " + id + "."},
	} {
		if strings.HasPrefix(step.args, "snap set") {
			k, err := book.One(id)
			if err != nil {
				t.Fatal(err)
			}
			body := `{"revision":1,"project":"","shots":[{"id":"` + k.Shots[0].ID + `","note":"The total is wrong.","marks":[]}]}`
			if err := os.WriteFile(edit, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out.Reset()
		if err := c.dispatch(t.Context(), strings.Fields(step.args)); err != nil {
			t.Fatal(step.args, err)
		}
		if !strings.Contains(out.String(), step.want) {
			t.Errorf("%s: %s", step.args, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "snap-1.png")); err != nil {
		t.Error(err)
	}
}
