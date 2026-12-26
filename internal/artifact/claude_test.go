package artifact_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

// fakeAccounts is the account lookup of a test: the explicit account of each session.
type fakeAccounts map[string]string

func (f fakeAccounts) Account(session string) (string, string, bool) {
	account, ok := f[session]
	return account, "cli", ok
}

// reportBundle is a Tier B report: the portable build renders it as one static index.html.
func reportBundle(t *testing.T) string {
	t.Helper()
	return bundle(t, map[string]string{
		"trebi.json":     `{"type":"doc","entry":"report.md","report":{}}`,
		"report.md":      "# Cars in {{.city}}\n{{range .cars}}- {{.name}}\n{{end}}\n",
		"report.md.tmpl": "# Cars in {{.city}}\n{{range .cars}}- {{.name}}\n{{end}}\n",
		"schema.json":    `{"type":"object","required":["city","cars"],"properties":{"city":{"type":"string"},"cars":{"type":"array","items":{"type":"object","required":["name","price"],"properties":{"name":{"type":"string"},"price":{"type":"number"},"year":{"type":"integer"}}}}}}`,
		"data.json":      `{"city":"Curitiba","cars":[{"name":"Civic","price":89500.5,"year":2020}]}`,
	})
}

func TestCheckVerdicts(t *testing.T) {
	lookup := fakeAccounts{"h1": "btd", "h2": "personal"}
	cases := []struct {
		name, want, session string
		lookup              artifact.AccountLookup
		verdict             artifact.Verdict
		account             string
	}{
		{"match", "btd", "h1", lookup, artifact.VerdictMatch, "btd"},
		{"mismatch", "btd", "h2", lookup, artifact.VerdictMismatch, "personal"},
		{"unknown", "btd", "h9", lookup, artifact.VerdictUnknown, ""},
		{"no lookup", "btd", "h1", nil, artifact.VerdictUnknown, ""},
		{"no session", "btd", "", lookup, artifact.VerdictNoSession, ""},
	}
	for _, c := range cases {
		verdict, account := artifact.Check(c.want, c.session, c.lookup)
		if verdict != c.verdict || account != c.account {
			t.Errorf("%s: verdict %v account %q", c.name, verdict, account)
		}
	}
}

func TestPutClaudeMatchOffers(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	if err := e.svc.SetTargets(artifact.ArtifactTargets{Projects: map[string]string{"ACME": "claude:btd"}}); err != nil {
		t.Fatal(err)
	}
	dir := bundle(t, map[string]string{"index.html": plainHTML, "app.js": "console.log(1)"})
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: dir, Name: "ui-preview", Session: "h1", Harness: "claude"})
	n := ans.Next
	if n.Next != "publish_with_mcp" || n.Account != "btd" || n.Tool != "publish_files" || n.Unchecked {
		t.Fatalf("next %+v", n)
	}
	if len(n.Files) != 2 || n.Files[0].As != "app.js" || n.Files[1].As != "index.html" {
		t.Fatalf("files %+v", n.Files)
	}
	want := filepath.Join(e.root, "store", ans.Artifact.ID, "1")
	if n.Files[0].Path != filepath.Join(want, "app.js") || n.Files[1].Path != filepath.Join(want, "index.html") {
		t.Fatalf("paths %+v", n.Files)
	}
	if n.Then != "oversire artifact link "+ans.Artifact.ID+" --claude <slug> --version 1" || n.Stored != "v1" || n.ID != ans.Artifact.ID || n.Name != "ui-preview" {
		t.Fatalf("next %+v", n)
	}
	if ans.Artifact.Target != "claude:btd" || ans.Artifact.Copy.State != artifact.ArtifactWaiting || ans.Artifact.Copy.Version != 1 ||
		ans.Artifact.Copy.Reason != "Waiting for the agent to publish with the claude-artifacts MCP." || ans.Artifact.Copy.Static {
		t.Fatalf("row %+v", ans.Artifact)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if rec.Offer == nil || rec.Offer.Account != "btd" || len(rec.Offer.Files) != 2 || rec.Offer.Slug != "" {
		t.Fatalf("offer %+v", rec.Offer)
	}
	if len(e.app.links()) != 0 {
		t.Fatal("a waiting copy wrote the tracker link")
	}
	rows := e.events.of("artifact.waiting")
	if len(rows) != 1 || rows[0].ActorType != event.ActorSystem || rows[0].Via != "daemon" ||
		rows[0].Summary != "Waiting ui-preview v1 of ACME-142 for claude:btd: waiting for the agent to publish with the claude-artifacts MCP." ||
		!strings.Contains(string(rows[0].Payload), `"account":"btd"`) || !strings.Contains(string(rows[0].Payload), `"reason":"Waiting for the agent`) {
		t.Fatalf("waiting %+v %s", rows, rows[0].Payload)
	}
	if len(e.events.of("artifact.published")) != 0 || len(e.events.of("artifact.refused")) != 0 {
		t.Fatal("a waiting copy wrote a published or refused row")
	}
}

func TestPutClaudeMismatchWaits(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h2": "personal"})
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Session: "h2", Harness: "claude"})
	n := ans.Next
	if n.Next != "wrong_account" || n.Session != "personal" || n.Project != "btd" || n.Stored != "v1" || n.ID == "" || n.Name != "ui-preview" {
		t.Fatalf("next %+v", n)
	}
	if n.Reason != "The Claude session runs the account personal, not btd, the account of the project. Publish from a session of btd." {
		t.Fatalf("reason %q", n.Reason)
	}
	if ans.Artifact.Copy.State != artifact.ArtifactWaiting || ans.Artifact.Copy.Reason != "Waiting for Claude · BTD" || ans.Artifact.Copy.Unchecked {
		t.Fatalf("copy %+v", ans.Artifact.Copy)
	}
	rows := e.events.of("artifact.waiting")
	if len(rows) != 1 || !strings.Contains(rows[0].Summary, "Waiting ui-preview v1 of ACME-142 for claude:btd: waiting for Claude · BTD") {
		t.Fatalf("waiting %+v", rows)
	}
}

func TestPutClaudeUnknownSessionUnchecked(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{})
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Session: "h9"})
	n := ans.Next
	if n.Next != "publish_with_mcp" || !n.Unchecked || n.Account != "" || len(n.Files) != 1 {
		t.Fatalf("next %+v", n)
	}
	if ans.Artifact.Copy.State != artifact.ArtifactWaiting || !ans.Artifact.Copy.Unchecked ||
		ans.Artifact.Copy.Reason != "Waiting for the agent to publish with the claude-artifacts MCP (account not checked)." {
		t.Fatalf("copy %+v", ans.Artifact.Copy)
	}
}

// TestPutClaudeNoSessionWaits: a put with no Claude session waits for the next Claude session. The
// caller of the link is not a Claude session: it links the artifact and changes nothing else.
func TestPutClaudeNoSessionWaits(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	e.bookSession("cli:oc1", agentdef.RuntimeCLI, "opencode", "oc1", session.PhaseWorking, "", 0)
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Harness: "codex",
		Caller: &session.MergeCaller{HarnessSession: "oc1", Harness: "opencode"}})
	n := ans.Next
	if n.Next != "waiting" || n.Reason != "No Claude session runs this put. Run oversire artifact pending in a Claude session." || n.Stored != "v1" || len(n.Files) != 0 {
		t.Fatalf("next %+v", n)
	}
	if !ans.SessionLink.Linked() || ans.SessionLink.Link.Session.ID != "cli:oc1" {
		t.Fatalf("note %+v", ans.SessionLink)
	}
	if ans.Artifact.Copy.State != artifact.ArtifactWaiting || ans.Artifact.Copy.Reason != "No Claude session runs this put." {
		t.Fatalf("copy %+v", ans.Artifact.Copy)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if rec.Offer == nil || len(rec.Offer.Files) != 1 {
		t.Fatalf("the offer keeps the files for pending: %+v", rec.Offer)
	}
	// The next Claude session gets the offer.
	p := e.svc.Pending("h1")
	if len(p.Items) != 1 || p.Items[0].Next != "publish_with_mcp" || p.Items[0].Unchecked || len(p.Items[0].Files) != 1 {
		t.Fatalf("pending %+v", p)
	}
}

func TestPutClaudeTierBUsesBuildPortable(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: reportBundle(t), Name: "plan", To: "claude:btd", Session: "h1"})
	if ans.Artifact.Tier != "B" || !ans.Artifact.Copy.Static {
		t.Fatalf("row %+v", ans.Artifact)
	}
	files := ans.Next.Files
	out := filepath.Join(e.root, "portable", ans.Artifact.ID, "v1")
	if len(files) != 1 || files[0].As != "index.html" || files[0].Path != filepath.Join(out, "index.html") {
		t.Fatalf("files %+v", files)
	}
	body, err := os.ReadFile(files[0].Path)
	if err != nil || !strings.Contains(string(body), "Curitiba") || !strings.Contains(string(body), "Civic") {
		t.Fatalf("index.html %v %q", err, body)
	}
	if _, err := os.Stat(filepath.Join(e.root, "store", ans.Artifact.ID, "1", "data.json")); err != nil {
		t.Fatalf("the stored version lost its files: %v", err)
	}
	ans, err = e.svc.Link(context.Background(), "plan", artifact.ArtifactLink{Claude: "77ab", Version: 1, Session: "h1"}, "")
	if err != nil || ans.Artifact.Copy.State != artifact.ArtifactPublished || !ans.Artifact.Copy.Static || !ans.Artifact.Copy.Private {
		t.Fatalf("%v %+v", err, ans.Artifact.Copy)
	}
	// A publish again builds the same version again: the first build must not be in the way.
	ans, err = e.svc.Publish(context.Background(), "plan", "")
	if err != nil || ans.Next.Next != "waiting" || ans.Artifact.Copy.State != artifact.ArtifactWaiting || !ans.Artifact.Copy.Static {
		t.Fatalf("%v %+v", err, ans.Next)
	}
	p := e.svc.Pending("h1")
	if len(p.Items) != 1 || p.Items[0].Next != "publish_with_mcp" || len(p.Items[0].Files) != 1 || p.Items[0].Slug != "77ab" || p.Items[0].BaseVersion != "v1" {
		t.Fatalf("pending %+v", p.Items)
	}
}

func TestPutClaudeUsesDefinedAccount(t *testing.T) {
	e := newEnv(t, 0)
	book := session.NewBook("mbp", "", nil, time.Now)
	harnessSession, account, harness := "h1", "claude:btd", "claude"
	book.Apply(session.Patch{ID: "s1", HarnessSession: &harnessSession, DefinedAccount: &account, Harness: &harness})
	path := filepath.Join(t.TempDir(), "session-accounts.json")
	e.svc.SetAccounts(session.NewAccounts(path, book, time.Now))
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude", Session: "h1"})
	if ans.Artifact.Target != "claude:btd" || ans.Next.Next != "publish_with_mcp" || ans.Next.Account != "btd" || ans.Next.Unchecked {
		t.Fatalf("%+v", ans)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a defined account wrote an explicit record: %v", err)
	}
}

func TestPutClaudeTierCTrebiRefused(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": trebiHTML}), Name: "flow", To: "claude:btd", Session: "h1"})
	if ans.Next.Next != "refused" || !strings.Contains(ans.Next.Reason, "trebi.use") {
		t.Fatalf("next %+v", ans.Next)
	}
	rec, _ := e.svc.Book().ByName("flow")
	if ans.Artifact.Copy.State != artifact.ArtifactRefused || ans.Artifact.Copy.Target != "claude:btd" || len(rec.Versions) != 1 || rec.Offer != nil {
		t.Fatalf("copy %+v record %+v", ans.Artifact.Copy, rec)
	}
	if len(e.events.of("artifact.refused")) != 1 || len(e.events.of("artifact.waiting")) != 0 {
		t.Fatal("the refusal wrote the wrong rows")
	}
}

func TestPutClaudeEntryBecomesIndex(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	dir := bundle(t, map[string]string{"trebi.json": `{"type":"app","entry":"page.html"}`, "page.html": plainHTML, "app.js": "x"})
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: dir, Name: "ui-preview", To: "claude:btd", Session: "h1"})
	files := ans.Next.Files
	if len(files) != 3 || files[0].As != "app.js" || files[1].As != "index.html" || !strings.HasSuffix(filepath.ToSlash(files[1].Path), "/page.html") || files[2].As != "trebi.json" {
		t.Fatalf("files %+v", files)
	}
}

func TestLinkPublishesAndKeepsSlug(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Session: "h1"})
	ans, err := e.svc.Link(context.Background(), "ui-preview", artifact.ArtifactLink{Claude: "9f2c", Version: 1, Session: "h1"}, "claude s1")
	if err != nil || ans.Next.Next != "done" || ans.Next.Link != "https://claude.ai/artifact/9f2c" {
		t.Fatalf("%v %+v", err, ans)
	}
	if ans.Artifact.Copy.State != artifact.ArtifactPublished || !ans.Artifact.Copy.Private || ans.Artifact.Copy.URL != "https://claude.ai/artifact/9f2c" || ans.Artifact.Copy.Unchecked {
		t.Fatalf("copy %+v", ans.Artifact.Copy)
	}
	links := e.app.links()
	if len(links) != 1 || links[0].Agent != "claude s1" || !strings.Contains(string(links[0].Args), `"title":"Artifact ui-preview · Claude · btd"`) {
		t.Fatalf("links %+v %s", links, links[0].Args)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if rec.Tracker["ACME-142"]["claude:btd"] != "https://claude.ai/artifact/9f2c" || rec.Offer.Slug != "9f2c" || rec.Offer.BaseVersion != "v1" {
		t.Fatalf("record tracker %+v offer %+v", rec.Tracker, rec.Offer)
	}
	if rows := e.events.of("artifact.published"); len(rows) != 1 || rows[0].Session != "h1" || !strings.Contains(rows[0].Summary, "Published ui-preview v1 of ACME-142 to claude:btd") {
		t.Fatalf("published %+v", rows)
	}
	row, err := e.svc.Shared("ui-preview", "")
	if err != nil || row.Copy.Private {
		t.Fatalf("%v %+v", err, row.Copy)
	}
	two := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML + "<p>v2</p>"}), Name: "ui-preview", Session: "h1"})
	if two.Version != 2 || two.Next.Slug != "9f2c" || two.Next.BaseVersion != "v1" || !strings.Contains(two.Next.Then, "--claude 9f2c --version 2") {
		t.Fatalf("next %+v", two.Next)
	}
	ans, err = e.svc.Link(context.Background(), "ui-preview", artifact.ArtifactLink{Claude: "https://claude.ai/public/artifacts/9f2c", Version: 2, Session: "h1"}, "")
	if err != nil || ans.Artifact.Copy.State != artifact.ArtifactPublished || ans.Artifact.Copy.Private || ans.Artifact.Copy.Version != 2 ||
		ans.Artifact.Copy.URL != "https://claude.ai/public/artifacts/9f2c" {
		t.Fatalf("%v %+v", err, ans.Artifact.Copy)
	}
	rec, _ = e.svc.Book().ByName("ui-preview")
	if rec.Offer.Slug != "9f2c" || rec.Offer.BaseVersion != "v2" || rec.Tracker["ACME-142"]["claude:btd"] != "https://claude.ai/public/artifacts/9f2c" {
		t.Fatalf("offer %+v tracker %+v", rec.Offer, rec.Tracker)
	}
	if len(e.app.links()) != 2 {
		t.Fatalf("links %d", len(e.app.links()))
	}
	if p := e.svc.Pending("h1"); len(p.Items) != 0 {
		t.Fatalf("a published copy is still pending: %+v", p)
	}
}

func TestLinkNewPageIsPrivate(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Session: "h1"})
	ans, err := e.svc.Link(context.Background(), "ui-preview", artifact.ArtifactLink{Claude: "9f2c", Version: 1, Session: "h1"}, "")
	if err != nil || !ans.Artifact.Copy.Private {
		t.Fatalf("%v %+v", err, ans.Artifact.Copy)
	}
}

func TestLinkMismatchChangesNothing(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h2": "personal"})
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Session: "h2"})
	ans, err := e.svc.Link(context.Background(), "ui-preview", artifact.ArtifactLink{Claude: "9f2c", Version: 1, Session: "h2"}, "claude s2")
	if err != nil || ans.Next.Next != "wrong_account" || ans.Next.Session != "personal" || ans.Version != 1 {
		t.Fatalf("%v %+v", err, ans)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if rec.Copies["claude:btd"].State != artifact.ArtifactWaiting || rec.Offer.Slug != "" || rec.Tracker["ACME-142"]["claude:btd"] != "" {
		t.Fatalf("the mismatch changed the record: %+v %+v", rec.Copies, rec.Offer)
	}
	if len(e.app.links()) != 0 || len(e.events.of("artifact.published")) != 0 {
		t.Fatal("the mismatch wrote a link or a published row")
	}
}

func TestLinkWithoutOfferConflicts(t *testing.T) {
	e := newEnv(t, 0)
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "mac"})
	_, err := e.svc.Link(context.Background(), "ui-preview", artifact.ArtifactLink{Claude: "9f2c", Version: 1}, "")
	if !app.Conflict.Of(err) || !strings.Contains(err.Error(), "No offer waits for ui-preview. Run oversire artifact put first.") {
		t.Fatalf("err %v", err)
	}
	if _, err := e.svc.Link(context.Background(), "nope", artifact.ArtifactLink{Claude: "9f2c", Version: 1}, ""); !app.NotFound.Of(err) {
		t.Fatalf("unknown artifact: %v", err)
	}
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "flow", To: "claude:btd", Session: "h1"})
	for name, in := range map[string]artifact.ArtifactLink{
		"version 0":  {Claude: "9f2c", Version: 0},
		"other":      {Claude: "9f2c", Version: 2},
		"no slug":    {Version: 1},
		"blank slug": {Claude: "  ", Version: 1},
	} {
		if _, err := e.svc.Link(context.Background(), "flow", in, ""); !app.Invalid.Of(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPendingListsMatchesFirst(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	for _, a := range []struct{ name, to string }{{"ui-preview", "claude:btd"}, {"flow", "claude:btd"}, {"notes", "claude:personal"}} {
		e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: a.name, To: a.to})
	}
	p := e.svc.Pending("h1")
	if len(p.Items) != 3 {
		t.Fatalf("items %+v", p.Items)
	}
	for i, want := range []string{"flow", "ui-preview", "notes"} {
		if p.Items[i].Name != want || p.Items[i].ID == "" {
			t.Errorf("item %d: %+v", i, p.Items[i])
		}
	}
	if p.Items[0].Next != "publish_with_mcp" || p.Items[1].Next != "publish_with_mcp" || p.Items[2].Next != "wrong_account" || p.Items[2].Session != "btd" {
		t.Fatalf("nexts %+v", p.Items)
	}
	if p := e.svc.Pending(""); len(p.Items) != 3 || p.Items[0].Next != "waiting" {
		t.Fatalf("no session: %+v", p)
	}
	if p := e.svc.Pending("h9"); len(p.Items) != 3 || !p.Items[0].Unchecked {
		t.Fatalf("unknown session: %+v", p)
	}
}

func TestSharedRefusesAgent(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Session: "h1"})
	if _, err := e.svc.Shared("ui-preview", "claude s1"); !errors.Is(err, artifact.ErrAgentShare) {
		t.Fatalf("an agent shared the page: %v", err)
	}
	if _, err := e.svc.Shared("ui-preview", ""); !app.Conflict.Of(err) {
		t.Fatalf("a waiting copy shared: %v", err)
	}
	if _, err := e.svc.Shared("nope", ""); !app.NotFound.Of(err) {
		t.Fatalf("unknown artifact: %v", err)
	}
	if _, err := e.svc.Link(context.Background(), "ui-preview", artifact.ArtifactLink{Claude: "9f2c", Version: 1, Session: "h1"}, ""); err != nil {
		t.Fatal(err)
	}
	row, err := e.svc.Shared("ui-preview", "")
	if err != nil || row.Copy.Private || row.Copy.State != artifact.ArtifactPublished {
		t.Fatalf("%v %+v", err, row.Copy)
	}
	rows := e.events.of("artifact.shared")
	if len(rows) != 1 || rows[0].ActorType != event.ActorHuman || rows[0].Actor != "you" || rows[0].Via != "cli" ||
		rows[0].Summary != "Shared ui-preview v1 of ACME-142 on claude:btd." || !strings.Contains(string(rows[0].Payload), `"target":"claude:btd"`) {
		t.Fatalf("shared %+v %s", rows, rows[0].Payload)
	}
	// Through the route: an agent gets 403, before any change.
	mux := http.NewServeMux()
	for _, rt := range webserver.NewArtifactRoutes(e.svc).Routes() {
		mux.Handle(rt.Pattern, rt.Handle)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/artifacts/"+row.ID+"/shared", nil)
	r.Header.Set(webserver.AgentHeader, "claude s1")
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "A person confirms the share in claude.ai.") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestBareClaudeTargetNeedsAnAccount(t *testing.T) {
	e := newEnv(t, 0)
	ans := e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude"})
	if ans.Next.Next != "refused" || ans.Next.Reason != "Give --to claude:<name>. The project has no Claude account and OverSire does not know the account of this session." {
		t.Fatalf("next %+v", ans.Next)
	}
	rec, _ := e.svc.Book().ByName("ui-preview")
	if len(rec.Versions) != 1 || rec.Copies["claude"].State != artifact.ArtifactRefused {
		t.Fatalf("record %+v", rec)
	}
	if err := e.svc.SetTargets(artifact.ArtifactTargets{Projects: map[string]string{"ACME": "claude:btd"}}); err != nil {
		t.Fatal(err)
	}
	ans = e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude"})
	if ans.Artifact.Target != "claude:btd" || ans.Next.Next != "waiting" {
		t.Fatalf("project account: %+v", ans)
	}
	// The project account wins over the account of the session: the session answers wrong_account.
	e.svc.SetAccounts(fakeAccounts{"h1": "personal"})
	ans = e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude", Session: "h1"})
	if ans.Artifact.Target != "claude:btd" || ans.Next.Next != "wrong_account" || ans.Next.Session != "personal" {
		t.Fatalf("project and session: %+v", ans)
	}
	// With no project account, the account of the session names the target.
	if err := e.svc.SetTargets(artifact.ArtifactTargets{}); err != nil {
		t.Fatal(err)
	}
	ans = e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude", Session: "h1"})
	if ans.Artifact.Target != "claude:personal" || ans.Next.Next != "publish_with_mcp" || ans.Next.Account != "personal" {
		t.Fatalf("session account: %+v", ans)
	}
}

func TestPublishClaudeOffersAgain(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.SetAccounts(fakeAccounts{"h1": "btd"})
	e.put(artifact.ArtifactPut{Tickets: []string{"ACME-142"}, Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "claude:btd", Session: "h1"})
	if _, err := e.svc.Link(context.Background(), "ui-preview", artifact.ArtifactLink{Claude: "9f2c", Version: 1, Session: "h1"}, ""); err != nil {
		t.Fatal(err)
	}
	ans, err := e.svc.Publish(context.Background(), "ui-preview", "")
	if err != nil || ans.Next.Next != "waiting" || ans.Artifact.Copy.State != artifact.ArtifactWaiting || ans.Artifact.Copy.Version != 1 {
		t.Fatalf("%v %+v", err, ans)
	}
	rows := e.events.of("artifact.waiting")
	if len(rows) != 2 || !strings.Contains(rows[1].Summary, "Waiting ui-preview v1 of ACME-142 for claude:btd: no Claude session runs this put") {
		t.Fatalf("waiting %+v", rows)
	}
	if len(e.events.of("artifact.published")) != 1 {
		t.Fatal("the new offer wrote a published row")
	}
}
