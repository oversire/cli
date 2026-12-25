package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestCollection(t *testing.T) {
	def := func(model string) wire.AgentDef {
		return wire.AgentDef{Name: "a", Model: model, Env: []wire.AgentEnvVar{}, UpdatedAt: start}
	}
	open := func(t *testing.T) (*OpLog, Collection[wire.AgentDef]) {
		l := openLog(t)
		return l, NewCollection[wire.AgentDef](l, wire.CollectionAgents, func() string { return "dev" })
	}
	model := func(t *testing.T, c Collection[wire.AgentDef], want string) {
		t.Helper()
		all, err := c.All()
		d, ok, gerr := c.Get("a")
		if err != nil || gerr != nil || !ok || d.Model != want || all["a"].Model != want {
			t.Fatalf("got %+v %v %v %+v %v, want the model %q", d, ok, gerr, all, err, want)
		}
	}
	gone := func(t *testing.T, c Collection[wire.AgentDef]) {
		t.Helper()
		all, err := c.All()
		if _, ok, gerr := c.Get("a"); ok || len(all) != 0 || err != nil || gerr != nil {
			t.Fatalf("got %v %+v %v %v, want no record", ok, all, err, gerr)
		}
	}
	for name, run := range map[string]func(t *testing.T){
		"put and delete and put": func(t *testing.T) {
			_, c := open(t)
			gone(t, c)
			if err := c.Put("a", def("m1")); err != nil {
				t.Fatal(err)
			}
			model(t, c, "m1")
			if err := c.Delete("a"); err != nil {
				t.Fatal(err)
			}
			gone(t, c)
			if err := c.Put("a", def("m2")); err != nil {
				t.Fatal(err)
			}
			model(t, c, "m2")
		},
		"a newer clock of an app": func(t *testing.T) {
			l, c := open(t)
			rec, _ := json.Marshal(def("app"))
			mustApply(t, l, wire.StoreOp{Schema: 2, Collection: wire.CollectionAgents, ID: "a", Op: wire.StorePut, Record: rec,
				HLC: hlc(start.UnixMilli()+5000, 3, "app"), Device: "app"})
			model(t, c, "app")
			if err := c.Put("a", def("daemon")); err != nil {
				t.Fatal(err)
			}
			model(t, c, "daemon")
		},
		"a record that breaks the contract": func(t *testing.T) {
			_, c := open(t)
			d := def("m")
			d.Name = ""
			var bad *InvalidError
			if err := c.Put("a", d); !errors.As(err, &bad) || !strings.HasPrefix(bad.Text, ".name: ") {
				t.Fatalf("got %v", err)
			}
			gone(t, c)
		},
		"a record that is too large": func(t *testing.T) {
			_, c := open(t)
			d := def("m")
			d.UpdatedBy = strings.Repeat("x", maxRecordBytes)
			var bad *InvalidError
			if err := c.Put("a", d); !errors.As(err, &bad) || bad.Text != "op: record too large" {
				t.Fatalf("got %v", err)
			}
		},
		"a record with escaped slashes counts them as one": func(t *testing.T) {
			raw := `{"text":"` + strings.Repeat(`\/`, maxRecordBytes*2/3) + `"}`
			mustApply(t, openLog(t), wire.StoreOp{Schema: 2, Collection: "notes", ID: "a", Op: wire.StorePut,
				Record: json.RawMessage(raw), HLC: hlc(1000, 0, "app"), Device: "app"})
		},
		"a record that does not decode": func(t *testing.T) {
			l := openLog(t)
			mustApply(t, l, wire.StoreOp{Schema: 2, Collection: "notes", ID: "a", Op: wire.StorePut, Record: json.RawMessage(`{"text":5}`),
				HLC: hlc(1000, 0, "app"), Device: "app"})
			c := NewCollection[struct{ Text string }](l, "notes", func() string { return "dev" })
			if all, err := c.All(); len(all) != 0 || err != nil {
				t.Fatalf("all = %+v %v", all, err)
			}
			if _, ok, err := c.Get("a"); !ok || err == nil {
				t.Fatalf("get = %v %v", ok, err)
			}
		},
	} {
		t.Run(name, run)
	}
}
