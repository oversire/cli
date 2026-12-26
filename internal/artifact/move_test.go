package artifact_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

func TestPublishAndMoveAnswerStableLink(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Session: "h1", Harness: "claude"})
	rec, _ := e.svc.Book().ByName("ui-preview")
	// The artifact is on This Mac with an old copy: the next publish gives the stable link.
	rec.Target = "mac"
	if err := e.svc.Book().Put(rec); err != nil {
		t.Fatal(err)
	}
	ans, err := e.svc.Publish(context.Background(), "ui-preview", "agent x")
	if err != nil || ans.Next.Link != webBase+"/artifacts/"+rec.LinkToken || ans.Artifact.Copy == nil || ans.Artifact.Copy.URL != ans.Next.Link {
		t.Fatalf("%v publish %+v", err, ans)
	}
	// A move of a Claude artifact to This Mac answers the same link.
	other := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "flow", To: "claude:btd", Session: "h1", Harness: "claude"})
	res, err := e.svc.Move(context.Background(), artifact.ArtifactMove{ID: other.Artifact.ID, To: "mac"}, "")
	if err != nil || len(res.Moved) != 1 || res.Moved[0].Next.Link != other.Artifact.Local || res.Moved[0].Artifact.Copy.URL != other.Artifact.Local {
		t.Fatalf("%v move %+v", err, res)
	}
}

func TestMoveProjectToMac(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	for _, name := range []string{"flow", "report", "ui-preview"} {
		e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: name, To: "claude:btd", Session: "h1", Harness: "claude"})
	}
	// An artifact of another project stays out of the move.
	e.put(artifact.ArtifactPut{Tickets: []string{"OTHER-7"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "other-preview", To: "claude:btd", Session: "h1", Harness: "claude"})
	res, err := e.svc.Move(context.Background(), artifact.ArtifactMove{Project: "ACME", To: "mac"}, "")
	if err != nil || len(res.Moved) != 3 || len(res.Kept) != 0 {
		t.Fatalf("%v moved %d kept %d", err, len(res.Moved), len(res.Kept))
	}
	for _, ans := range res.Moved {
		if ans.Artifact.Target != "mac" || ans.Artifact.Copy.State != artifact.ArtifactPublished || ans.Artifact.Copy.URL != ans.Artifact.Local ||
			ans.Next.Next != "done" || ans.Next.Link != ans.Artifact.Local || ans.Version != 1 {
			t.Fatalf("answer %+v", ans)
		}
		rec, _ := e.svc.Book().ByName(ans.Artifact.Name)
		if rec.Target != "mac" || rec.Copies["mac"].State != artifact.ArtifactPublished {
			t.Fatalf("record %s: %+v", ans.Artifact.Name, rec)
		}
		// The old copies stay.
		if old, ok := rec.Copies["claude:btd"]; !ok || old.State != artifact.ArtifactWaiting {
			t.Fatalf("record %s lost its Claude copy: %+v", ans.Artifact.Name, rec.Copies)
		}
	}
	other, _ := e.svc.Book().ByName("other-preview")
	if other.Target != "claude:btd" {
		t.Fatalf("the other project moved: %+v", other)
	}
	// Each artifact gets the link of the new target on the ticket.
	links := e.app.links()
	if len(links) != 3 {
		t.Fatalf("links %d", len(links))
	}
	titles := map[string]bool{}
	for _, c := range links {
		var args struct {
			Key   string `json:"key"`
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(c.Args, &args); err != nil || args.Key != "ACME-142" || !strings.HasPrefix(args.URL, webBase+"/artifacts/") || !strings.HasSuffix(args.Title, " · This Mac") {
			t.Fatalf("link %+v %v", c, err)
		}
		titles[args.Title] = true
	}
	if len(titles) != 3 {
		t.Fatalf("titles %v", titles)
	}
	rows := e.events.of("artifact.moved")
	if len(rows) != 3 {
		t.Fatalf("moved rows %d", len(rows))
	}
	for _, r := range rows {
		if r.Item != "ACME-142" || r.ActorType != event.ActorHuman || r.Actor != "you" || r.Via != "cli" || r.Summary == "" ||
			!strings.Contains(r.Summary, "from claude:btd to mac") {
			t.Fatalf("row %+v", r)
		}
		var p map[string]any
		if err := json.Unmarshal(r.Payload, &p); err != nil || p["from"] != "claude:btd" || p["to"] != "mac" || p["version"] != float64(1) {
			t.Fatalf("payload %v %s", err, r.Payload)
		}
	}
}

func TestMoveToClaudeWaits(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	for _, name := range []string{"flow", "ui-preview"} {
		e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: name, To: "mac"})
	}
	res, err := e.svc.Move(context.Background(), artifact.ArtifactMove{Project: "ACME", To: "claude:btd"}, "")
	if err != nil || len(res.Moved) != 2 || len(res.Kept) != 0 {
		t.Fatalf("%v moved %d kept %d", err, len(res.Moved), len(res.Kept))
	}
	for _, ans := range res.Moved {
		if ans.Artifact.Target != "claude:btd" || ans.Artifact.Copy.State != artifact.ArtifactWaiting || ans.Next.Next != "waiting" {
			t.Fatalf("answer %+v", ans)
		}
		rec, _ := e.svc.Book().ByName(ans.Artifact.Name)
		if rec.Target != "claude:btd" || rec.Copies["claude:btd"].State != artifact.ArtifactWaiting || rec.Offer == nil || rec.Offer.Account != "btd" {
			t.Fatalf("record %s: %+v", ans.Artifact.Name, rec)
		}
	}
	// A waiting Claude copy has no link, so the ticket gets none from the move.
	if links := e.app.links(); len(links) != 2 {
		t.Fatalf("links %d", len(links))
	}
	// The next Claude session of the account gets both offers from pending.
	p := e.svc.Pending("h1")
	if len(p.Items) != 2 {
		t.Fatalf("pending %+v", p)
	}
	for _, n := range p.Items {
		if n.Next != "publish_with_mcp" || n.Account != "btd" || n.ID == "" {
			t.Fatalf("next %+v", n)
		}
	}
}

func TestMoveKeepsRefused(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": claudeHTML}), Name: "flow", To: "claude:btd", Session: "h1", Harness: "claude"})
	res, err := e.svc.Move(context.Background(), artifact.ArtifactMove{Project: "ACME", To: "mac"}, "")
	if err != nil || len(res.Moved) != 0 || len(res.Kept) != 1 {
		t.Fatalf("%v moved %d kept %d", err, len(res.Moved), len(res.Kept))
	}
	kept := res.Kept[0]
	if kept.Next.Next != "refused" || kept.Next.Reason != "This Mac cannot serve a page that uses claude.use." || kept.Artifact.Target != "claude:btd" {
		t.Fatalf("kept %+v", kept)
	}
	rec, _ := e.svc.Book().ByName("flow")
	if rec.Target != "claude:btd" || len(e.events.of("artifact.moved")) != 0 || len(e.app.links()) != 0 {
		t.Fatalf("record %+v moved %d links %d", rec, len(e.events.of("artifact.moved")), len(e.app.links()))
	}
}

func TestMoveOneArtifact(t *testing.T) {
	e := newEnv(t, 0)
	for _, name := range []string{"flow", "ui-preview"} {
		e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: name, To: "mac"})
	}
	res, err := e.svc.Move(context.Background(), artifact.ArtifactMove{ID: "ui-preview", To: "claude:btd"}, "")
	if err != nil || len(res.Moved) != 1 || res.Moved[0].Artifact.Name != "ui-preview" {
		t.Fatalf("%v %+v", err, res)
	}
	if rec, _ := e.svc.Book().ByName("flow"); rec.Target != "mac" || len(rec.Copies) != 1 {
		t.Fatalf("flow moved too: %+v", rec)
	}
	if rec, _ := e.svc.Book().ByName("ui-preview"); rec.Target != "claude:btd" || rec.Copies["mac"].State != artifact.ArtifactPublished {
		t.Fatalf("ui-preview: %+v", rec)
	}
}

func TestMoveArgs(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "mac"})
	cases := []struct {
		name string
		in   artifact.ArtifactMove
		kind app.Kind
		text string
	}{
		{"project and id", artifact.ArtifactMove{Project: "ACME", ID: "ui-preview", To: "mac"}, app.Invalid, ""},
		{"neither", artifact.ArtifactMove{To: "mac"}, app.Invalid, ""},
		{"bare claude", artifact.ArtifactMove{Project: "ACME", To: "claude"}, app.Invalid, "Give --to claude:<name>."},
		{"bad target", artifact.ArtifactMove{Project: "ACME", To: "cloud"}, app.Invalid, ""},
		{"unknown artifact", artifact.ArtifactMove{ID: "nope", To: "mac"}, app.NotFound, ""},
	}
	for _, c := range cases {
		_, err := e.svc.Move(context.Background(), c.in, "")
		if !c.kind.Of(err) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.text != "" && !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: %q does not contain %q", c.name, err, c.text)
		}
	}
	// A project with no artifacts gives an empty result, not an error.
	res, err := e.svc.Move(context.Background(), artifact.ArtifactMove{Project: "NOPE", To: "mac"}, "")
	if err != nil || len(res.Moved) != 0 || len(res.Kept) != 0 || res.Moved == nil || res.Kept == nil {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestPutAfterMoveFollowsNewTarget(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "mac"})
	if _, err := e.svc.Move(context.Background(), artifact.ArtifactMove{ID: "ui-preview", To: "claude:btd"}, ""); err != nil {
		t.Fatal(err)
	}
	// Rule 2: the target of the existing copy, so the put follows the move. The page changes, so the put makes v2.
	again := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>v2</p>"}), Name: "ui-preview"})
	if again.Artifact.Target != "claude:btd" || again.Artifact.Copy.State != artifact.ArtifactWaiting || again.Next.Next != "waiting" || again.Version != 2 {
		t.Fatalf("again %+v", again)
	}
}

func TestMoveDesignCanvasToClaudeRefused(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	dir := filepath.Join(e.root, "inbox", "acme-142.flow")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	designInbox(t, dir)
	if _, err := e.svc.Pull(context.Background(), artifact.ArtifactPull{Link: "https://claude.ai/artifact/S3tD", Tickets: []string{"ACME-142"}, Name: "flow", Dir: dir}); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.Move(context.Background(), artifact.ArtifactMove{ID: "flow", To: "claude:btd"}, "")
	if err != nil || len(res.Moved) != 0 || len(res.Kept) != 1 {
		t.Fatalf("%v moved %d kept %d", err, len(res.Moved), len(res.Kept))
	}
	kept := res.Kept[0]
	if kept.Next.Next != "refused" || kept.Next.Reason != "Claude has the Design canvas in its own format; this copy runs on This Mac." || kept.Artifact.Target != "mac" {
		t.Fatalf("kept %+v", kept)
	}
	rec, _ := e.svc.Book().ByName("flow")
	if rec.Target != "mac" || rec.Source != "https://claude.ai/artifact/S3tD" || len(rec.Copies) != 1 || len(e.events.of("artifact.moved")) != 0 {
		t.Fatalf("record %+v moved %d", rec, len(e.events.of("artifact.moved")))
	}
}
