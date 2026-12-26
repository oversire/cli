package app_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
)

type made struct{}

func (made) Kind() string { return "ticket.made" }

// forever is long work that ends with ctx.
func forever(ended *bool) app.Job {
	return app.Job{Name: "long", Run: func(ctx context.Context) error {
		<-ctx.Done()
		*ended = true
		return ctx.Err()
	}}
}

func TestRun(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name string
		job  app.Job
		want string
	}{
		{name: "the end of ctx ends all"},
		{name: "long work with an error stops the others", want: "app: m bad: boom",
			job: app.Job{Name: "bad", Run: func(context.Context) error {
				time.Sleep(90 * time.Minute)
				return boom
			}}},
		{name: "a panic is an error", want: "app: m bad: panic: oh",
			job: app.Job{Name: "bad", Run: func(context.Context) error {
				time.Sleep(90 * time.Minute)
				panic("oh")
			}}},
		{name: "long work can end", job: app.Job{Name: "short", Run: func(context.Context) error { return nil }}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "core.db")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				db, err := store.Open(ctx, path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				log, err := event.New(ctx, db)
				if err != nil {
					t.Fatal(err)
				}

				var traces []string
				var consumed []string
				var ended bool
				timed := app.Job{Name: "timed", Every: time.Hour, Run: func(ctx context.Context) error {
					traces = append(traces, obs.Trace(ctx))
					switch len(traces) {
					case 1:
						return boom
					case 2:
						panic("boom")
					}
					return nil
				}}
				jobs := []app.Job{timed, forever(&ended)}
				if c.job.Run != nil {
					jobs = append(jobs, c.job)
				}
				m := app.Module{Name: "m", Schema: []store.Step{{Name: "t", SQL: "CREATE TABLE t (x)"}}, Jobs: jobs,
					React: []event.Consumer{{Name: "c", Handle: func(ctx context.Context, tx *store.Tx, r event.Row) error {
						consumed = append(consumed, r.ID)
						_, err := tx.ExecContext(ctx, "INSERT INTO t VALUES (1)") // the table of the schema
						return err
					}}}}
				done := make(chan error)
				go func() { done <- app.Run(ctx, db, log, m, app.Module{Name: "event"}) }()
				synctest.Wait()
				err = db.Tx(ctx, func(tx *store.Tx) error { return event.Emit(tx, made{}, event.Subject{ID: "t:1"}) })
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if strings.Join(consumed, " ") != "t:1" {
					t.Fatalf("consumed %q", consumed)
				}

				// The timed job runs again after an error and after a panic, each time with a new trace.
				time.Sleep(2 * time.Hour)
				synctest.Wait()
				if c.want == "" {
					if len(traces) != 3 || traces[0] == "" || traces[0] == traces[1] {
						t.Fatalf("runs %q", traces)
					}
					cancel()
				}
				err = <-done
				if (err == nil) != (c.want == "") || (err != nil && err.Error() != c.want) || !ended {
					t.Fatalf("%v, long work ended %v", err, ended)
				}
				if c.want != "" && len(traces) != 2 {
					t.Fatalf("the timed job ran %d times", len(traces))
				}
			})
		})
	}
}

func TestRefusal(t *testing.T) {
	err := fmt.Errorf("x: %w", app.Refuse(app.Unavailable, "no %s", "way"))
	for k, name := range map[app.Kind]string{
		app.NotFound: "notFound", app.Conflict: "conflict", app.Invalid: "invalid", app.Unavailable: "unavailable", 0: "RefusalKind(0)",
	} {
		if k.String() != name || k.Of(err) != (k == app.Unavailable) {
			t.Errorf("%s: %q, of %v", name, k, k.Of(err))
		}
	}
	if err.Error() != "x: no way" {
		t.Errorf("text %q", err)
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"v0.2.0", "0.1.0", true},
		{"v0.1.10", "0.1.9", true},
		{"v1.0.0", "0.9.9", true},
		{"v0.1.0", "0.1.0", false},
		{"v0.1.0", "0.2.0", false},
		{"v0.1.0", "0.1.0-rc1", true},
		{"v0.1.0-rc2", "0.1.0-rc1", true},
		{"v0.1.0-rc1", "0.1.0", false},
		{"v0.2.0", "dev", false},
		{"nonsense", "0.1.0", false},
	}
	for _, c := range cases {
		if got := app.Newer(c.latest, c.current); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.latest, c.current, got)
		}
	}
}
