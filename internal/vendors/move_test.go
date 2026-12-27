package vendors_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/vendors"
)

func newDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// stored gives the documents of each kind of the module.
func stored(t *testing.T, db *store.DB) (out string) {
	t.Helper()
	for _, kind := range []string{"vendors.accounts", "vendors.cloud", "vendors.cursors"} {
		list, err := db.Docs(kind).All(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range list {
			out += kind + " " + d.ID + " " + string(d.Body) + "\n"
		}
	}
	return out
}

func TestMoveState(t *testing.T) {
	const (
		accounts = `{"accounts":{"plane:acme":{"account":{"provider":"plane","id":"acme"},"values":{"workspace":"acme"},"origin":"daemon","hasToken":true}}}`
		signIn   = `{"v":1,"hub":"https://cloud.test","device":"A","on":true}`
		cursors  = `{"github/o/r":"7","plane/acme":"2026-01-02"}`
	)
	type state struct {
		accounts, device, repo, tracker string
		startFails                      bool
	}
	full := state{accounts: "plane:acme acme true", device: "A", repo: "7", tracker: "2026-01-02"}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  state
	}{
		{"no old file", nil, state{}},
		{"the old files", map[string]string{"vendor-accounts.json": accounts, "cloud.json": signIn, "poll-cursors.json": cursors}, full},
		{"a bad cursor file", map[string]string{"poll-cursors.json": `{"github/o/r":"7","x":1}`}, state{}},
		{"a cursor file that does not read", map[string]string{"poll-cursors.json/x": ""}, state{}},
		{"a bad account list", map[string]string{"vendor-accounts.json": "{"}, state{startFails: true}},
		{"a bad sign-in", map[string]string{"cloud.json": "{"}, state{startFails: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, db, ctx := t.TempDir(), newDB(t), context.Background()
			write := func(files map[string]string) {
				for name, body := range files {
					file := filepath.Join(data, filepath.FromSlash(name))
					if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			read := func() (got state) {
				if err := vendors.MoveState(ctx, data, db); err != nil {
					t.Fatal(err)
				}
				book, errBook := vendors.NewAccounts(ctx, vendors.Options{DB: db})
				cloud, errCloud := vendors.NewCloud(ctx, vendors.CloudOptions{DB: db,
					Status: func() vendors.CloudLive { return vendors.CloudLive{} }})
				if errBook != nil || errCloud != nil {
					return state{startFails: true}
				}
				for _, r := range book.Stored() {
					got.accounts += r.Name() + " " + r.Values["workspace"] + " " + map[bool]string{true: "true"}[r.HasToken]
				}
				status, _ := cloud.Status()
				c := vendors.OpenCursors(ctx, db)
				got.device, got.repo, got.tracker = status.Device, string(c.Get("github/o/r")), string(c.Get("plane/acme"))
				return got
			}
			write(tc.files)
			if got := read(); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			// A second start copies nothing: the old files stay, and a change of them has no effect.
			if tc.name != "the old files" {
				return
			}
			before := stored(t, db)
			write(map[string]string{"vendor-accounts.json": `{}`, "cloud.json": `{}`, "poll-cursors.json": `{"github/o/r":"8"}`})
			if got := read(); got != tc.want || stored(t, db) != before {
				t.Errorf("after a second start: %+v\n%s", got, stored(t, db))
			}
		})
	}
}
