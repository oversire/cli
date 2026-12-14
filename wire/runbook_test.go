package wire

import (
	"reflect"
	"testing"
)

func TestRunbookFixtures(t *testing.T) {
	roundTrip[Runbook](t, "runbook")
	roundTrip[RunbookStart](t, "runbook-start")
	roundTrip[RunbookRun](t, "runbook-run")
	roundTrip[StepDone](t, "step-done")
	roundTrip[StepPatch](t, "step-patch")
}

func TestRunbookLookup(t *testing.T) {
	var r RunbookRun
	if err := Decode(fixtures(t, "runbook-run")["paused-round-limit.json"], &r); err != nil {
		t.Fatal(err)
	}
	if !r.State.Open() || r.Runbook.Step("review-plan").Review.Fix != "plan-fixes" || r.Runbook.Index("implement") != 3 || r.Runbook.Step("x") != nil {
		t.Fatalf("%+v", r)
	}
}

// Each field of AgentLaunch lands in the request. A new field fails this test until Apply copies it.
func TestAgentLaunchApplyCopiesAll(t *testing.T) {
	var a AgentLaunch
	av := reflect.ValueOf(&a).Elem()
	for i := range av.NumField() {
		f := av.Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString("v-" + av.Type().Field(i).Name)
		case reflect.Map:
			m := reflect.MakeMap(f.Type())
			key := reflect.ValueOf("K")
			val := reflect.New(f.Type().Elem()).Elem()
			if val.Kind() == reflect.String {
				val.SetString("v")
			} else {
				val.Field(0).SetString("agent")
			}
			m.SetMapIndex(key, val)
			f.Set(m)
		default:
			t.Fatalf("field %s has the kind %s: extend this test", av.Type().Field(i).Name, f.Kind())
		}
	}
	var r LaunchRequest
	a.Apply(&r)
	rv := reflect.ValueOf(r)
	for i := range av.NumField() {
		name := av.Type().Field(i).Name
		if name == "CLI" {
			name = "Agent"
		}
		got := rv.FieldByName(name)
		if !got.IsValid() || got.IsZero() || !reflect.DeepEqual(got.Interface(), av.Field(i).Interface()) {
			t.Errorf("AgentLaunch.%s is not in LaunchRequest.%s", av.Type().Field(i).Name, name)
		}
	}
}
