package artifact

import (
	"errors"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestTrebiPutFailureKeepsBundle(t *testing.T) {
	e := newEnv(t, 0)
	r := &fakeRunner{errs: []error{errors.New("exit status 1")}, stderr: []string{"trebi: the daemon is down"}}
	e.svc.trebi = NewTrebi(r, trebiLook(true))
	ans := e.put(wire.ArtifactPut{Key: "ACME-142", Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "trebi"})
	if ans.Next.Next != "refused" || ans.Artifact.Copy.State != wire.ArtifactFailed || ans.Artifact.Copy.Reason != "trebi: the daemon is down" {
		t.Fatalf("answer %+v", ans)
	}
	if ans.Version != 1 || ans.Artifact.Latest != 1 {
		t.Fatalf("the version is gone: %+v", ans)
	}
	rec, _ := e.svc.book.Get("ACME-142", "ui-preview")
	if len(rec.Versions) != 1 || rec.Copies["trebi"].State != wire.ArtifactFailed {
		t.Fatalf("record %+v", rec)
	}
}

func TestPutTrebiWritesLink(t *testing.T) {
	e := newEnv(t, 0)
	r := &fakeRunner{out: []string{trebiSave, `{"url":"https://trebi.test/a/acme-142-ui-preview","host_url":"https://trebi.test/h/acme-142-ui-preview"}`}}
	e.svc.trebi = NewTrebi(r, trebiLook(true))
	ans := e.put(wire.ArtifactPut{Key: "ACME-142", Dir: bundle(t, map[string]string{"index.html": plainHTML}), Name: "ui-preview", To: "trebi", Agent: "claude s1"})
	if ans.Next.Next != "done" || ans.Next.Link != "https://trebi.test/a/acme-142-ui-preview" || ans.Artifact.Copy.State != wire.ArtifactPublished {
		t.Fatalf("answer %+v", ans)
	}
	if len(r.calls) != 2 || r.calls[0][3] != "acme-142-ui-preview" {
		t.Fatalf("calls %v", r.calls)
	}
	links := e.app.links()
	if len(links) != 1 || !strings.Contains(string(links[0].Args), `"title":"Artifact ui-preview · Trebi"`) {
		t.Fatalf("links %+v", links)
	}
	rec, _ := e.svc.book.Get("ACME-142", "ui-preview")
	if rec.Trebi == nil || rec.Trebi.ID != "acme-142-ui-preview" || rec.Trebi.Version != 3 {
		t.Fatalf("trebi %+v", rec.Trebi)
	}
}

func TestPutTrebiRefusesClaudeUse(t *testing.T) {
	e := newEnv(t, 0)
	r := &fakeRunner{}
	e.svc.trebi = NewTrebi(r, trebiLook(true))
	ans := e.put(wire.ArtifactPut{Key: "ACME-142", Dir: bundle(t, map[string]string{"index.html": claudeHTML}), Name: "ui-preview", To: "trebi"})
	if ans.Next.Next != "refused" || !strings.Contains(ans.Next.Reason, "claude.use") {
		t.Fatalf("next %+v", ans.Next)
	}
	if len(r.calls) != 0 {
		t.Fatalf("trebi ran: %v", r.calls)
	}
}

func TestTargetsReportTrebi(t *testing.T) {
	e := newEnv(t, 0)
	e.svc.trebi = NewTrebi(&fakeRunner{}, trebiLook(false))
	if e.svc.Targets().Trebi {
		t.Fatal("trebi is installed")
	}
	e.svc.trebi = NewTrebi(&fakeRunner{}, trebiLook(true))
	if !e.svc.Targets().Trebi {
		t.Fatal("trebi is not installed")
	}
}
