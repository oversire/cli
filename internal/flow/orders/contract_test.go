package orders_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
)

func TestWorkOrderFixtures(t *testing.T) {
	for name, data := range contracttest.Fixtures(t, "work-order") {
		var o orders.WorkOrder
		if err := app.Decode(data, &o); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		contracttest.SameJSON(t, name, data, out)
	}
}

func TestRunnerMessageFixtures(t *testing.T) {
	for name, data := range contracttest.Fixtures(t, "runner-message") {
		m, err := orders.DecodeMessage(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok := m.(session.Unknown); ok {
			t.Fatalf("%s: unknown type", name)
		}
		out, err := session.Encode(m)
		if err != nil {
			t.Fatal(err)
		}
		contracttest.SameJSON(t, name, data, out)
	}
}

func TestRunnerSessionFixtures(t *testing.T) {
	for name, data := range contracttest.Fixtures(t, "runner-session") {
		var s session.RunnerSession
		if err := app.Decode(data, &s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s.ID != s.Session.ID {
			t.Errorf("%s: id %s is not the session id %s", name, s.ID, s.Session.ID)
		}
		out, _ := json.Marshal(s)
		contracttest.SameJSON(t, name, data, out)
	}
}

func TestSendPermissionFixture(t *testing.T) {
	var o orders.WorkOrder
	if err := app.Decode(contracttest.Fixtures(t, "work-order")["send-permission.json"], &o); err != nil {
		t.Fatal(err)
	}
	p, ok := o.Payload.(session.SendPayload)
	if !ok || p.Text != "" || p.Permission == nil || *p.Permission != (session.PermissionAnswer{ID: "p-1", Allow: true}) {
		t.Fatalf("%#v", o.Payload)
	}
}

func TestSendAnswerFixtures(t *testing.T) {
	var o orders.WorkOrder
	if err := app.Decode(contracttest.Fixtures(t, "work-order")["send-answer-multi.json"], &o); err != nil {
		t.Fatal(err)
	}
	p, ok := o.Payload.(session.SendPayload)
	if !ok || p.Text != "" || p.Answer == nil || p.Answer.ID != "toolu_01XyZ" || len(p.Answer.Items) != 2 ||
		!reflect.DeepEqual(p.Answer.Items[0].Choices, []string{"Unit", "Contract"}) || p.Answer.Items[1].Other != "retryRule" {
		t.Fatalf("%#v", o.Payload)
	}
	var s session.RunnerSession
	if err := app.Decode(contracttest.Fixtures(t, "runner-session")["question-multi.json"], &s); err != nil {
		t.Fatal(err)
	}
	q := s.Question
	if q == nil || s.State != session.SessionWaitingInput || q.Round != 2 || q.Items[0].Kind != session.QuestionMulti || !q.Items[0].AllowsOther ||
		q.Items[1].Kind != session.QuestionFree || len(q.Items[1].Options) != 0 {
		t.Fatalf("%#v", s)
	}
}

func TestSessionMessageFixture(t *testing.T) {
	m, err := orders.DecodeMessage(contracttest.Fixtures(t, "runner-message")["session.json"])
	if err != nil {
		t.Fatal(err)
	}
	s, ok := m.(orders.Session)
	if !ok || s.Session.State != session.SessionWaitingPermission || s.Session.Permission.Tool != "Bash" || s.Session.State.Ended() {
		t.Fatalf("%#v", m)
	}
}

func TestUnknownFieldsFail(t *testing.T) {
	cases := map[string]string{
		"order field":   `{"id":"o","runner":"r","runtime":"orca","op":"sessionStop","payload":{"session":{"workspace":{"account":{"provider":"orca","id":"local"},"id":"w"},"id":"s"}},"suggestion":"s","createdAt":"2026-10-01T09:10:00Z","expiresAt":"2026-10-01T21:10:00Z","state":"sent","shell":"rm -rf /"}`,
		"payload field": `{"id":"o","runner":"r","runtime":"orca","op":"sessionStop","payload":{"session":{"workspace":{"account":{"provider":"orca","id":"local"},"id":"w"},"id":"s"},"cmd":"x"},"suggestion":"s","createdAt":"2026-10-01T09:10:00Z","expiresAt":"2026-10-01T21:10:00Z","state":"sent"}`,
		"nested ref":    `{"id":"o","runner":"r","runtime":"orca","op":"sessionStop","payload":{"session":{"workspace":{"account":{"provider":"orca","id":"local","x":1},"id":"w"},"id":"s"}},"suggestion":"s","createdAt":"2026-10-01T09:10:00Z","expiresAt":"2026-10-01T21:10:00Z","state":"sent"}`,
		"unknown op":    `{"id":"o","runner":"r","runtime":"orca","op":"shell","payload":{},"suggestion":"s","createdAt":"2026-10-01T09:10:00Z","expiresAt":"2026-10-01T21:10:00Z","state":"sent"}`,
	}
	for name, data := range cases {
		var o orders.WorkOrder
		if err := app.Decode([]byte(data), &o); err == nil {
			t.Errorf("%s: decode passed", name)
		}
	}
	if _, err := orders.DecodeMessage([]byte(`{"type":"welcome","device":"d","contract":1,"extra":true}`)); err == nil {
		t.Error("welcome with an extra field passed")
	}
	if _, err := orders.DecodeMessage([]byte(`{"type":"session","session":{"id":"s","runner":"r","session":{"workspace":{"account":{"provider":"oversire","id":"local"},"id":"w"},"id":"s"},"order":"o","agent":"fake","repo":"/r","state":"done","startedAt":"2026-10-01T09:10:00Z","updatedAt":"2026-10-01T09:10:00Z","pid":4}}`)); err == nil {
		t.Error("session with an extra field passed")
	}
	var r session.LaunchRequest
	if err := app.Decode([]byte(`{"repo":"/w","agent":"claude","prompt":"go","shell":"x"}`), &r); err == nil {
		t.Error("launch request with an extra field passed")
	}
}

func TestUnknownTypeIsIgnored(t *testing.T) {
	m, err := orders.DecodeMessage([]byte(`{"type":"store","head":12}`))
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := m.(session.Unknown); !ok || u.Type() != "store" {
		t.Fatalf("got %#v", m)
	}
	if _, err := orders.DecodeMessage([]byte(`{"head":12}`)); err == nil || !strings.Contains(err.Error(), "no type") {
		t.Fatalf("got %v", err)
	}
}

func TestHistoryFixture(t *testing.T) {
	var o orders.WorkOrder
	if err := app.Decode(contracttest.Fixtures(t, "work-order")["history-done.json"], &o); err != nil {
		t.Fatal(err)
	}
	p, ok := o.Payload.(session.HistoryPayload)
	if e, f, c := p.Budget.Values(); !ok || e != 12 || f != 3 || c != 4000 {
		t.Fatalf("%#v", o.Payload)
	}
	if d := o.Result.Digest; d == nil || d.Source != session.DigestFromRunner || len(d.Last) != 3 || d.Earlier == nil {
		t.Fatalf("%#v", o.Result)
	}
}
