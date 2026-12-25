package review

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestLinks(t *testing.T) {
	t.Parallel()
	_, r, _ := codeRig(t)
	var info *wire.ArborInfo
	loop, tailnet := serveDeps(t, r.Engine, RouteDeps{Arbor: func() *wire.ArborInfo { return info }})
	app := []string{"Authorization", "Bearer good"}
	const local, remote = "http://127.0.0.1:7691", "http://mbp.ts.net:7691"
	running := &wire.ArborInfo{State: wire.ArborRunning, Loopback: local + "/", Tailnet: remote}

	for _, c := range []struct {
		name          string
		info          *wire.ArborInfo
		tailnet       bool
		base, refusal string
	}{
		{"loopback", running, false, local, ""},
		{"tailnet", running, true, remote, ""},
		{"old daemon", nil, false, "", "Update oversire on mbp to use Arbor."},
		{"off", &wire.ArborInfo{State: wire.ArborOff}, false, "", "Arbor is off on mbp."},
		{"failed", &wire.ArborInfo{State: wire.ArborFailed}, false, "", "Arbor does not run on mbp."},
		{"unsupported", &wire.ArborInfo{State: wire.ArborUnsupported}, false, "", "Arbor is not supported on mbp."},
		{"too old", &wire.ArborInfo{State: wire.ArborOld}, false, "", "Arbor on mbp is too old. Run arbor server restart there."},
		{"no loopback", &wire.ArborInfo{State: wire.ArborStarting}, false, "", "Arbor does not run on mbp."},
		{"no tailnet", &wire.ArborInfo{State: wire.ArborRunning, Loopback: local}, true, "", "Arbor on mbp does not serve the tailnet."},
	} {
		info = c.info
		url, header := loop, []string(nil)
		if c.tailnet {
			url, header = tailnet, app
		}
		code, body := send(t, "GET", url+"/v1/reviews/app-1/links", "", header...)
		got := decodeAs[wire.ReviewLinks](t, body)
		if code != 200 || got.Refusal != c.refusal {
			t.Fatal(c.name, code, body)
		}
		if c.refusal != "" {
			if len(got.Changes)+len(got.Files)+len(got.Landed) != 0 {
				t.Fatal(c.name, body)
			}
			continue
		}
		if len(got.Changes) != 1 || !strings.HasPrefix(got.Changes[0].URL, c.base+"/") || !strings.Contains(got.Changes[0].URL, "/-/changes?base=checkout") ||
			len(got.Files) != 2 || !strings.HasPrefix(got.Files[0].URL, c.base+"/") || !strings.Contains(got.Files[0].URL, "/-/diff/") {
			t.Fatal(c.name, body)
		}
	}

	// A folded review has the links of each part. A merged part has its landed range.
	fold := NewFoldRig(t, "APP-4", "APP-5")
	if res, err := fold.Merge(context.Background(), "APP-5", wire.MergeRequest{}); err != nil || !res.Merged {
		t.Fatal(res, err)
	}
	info = running
	loop, _ = serveDeps(t, fold, RouteDeps{Arbor: func() *wire.ArborInfo { return info }})
	code, body := send(t, "GET", loop+"/v1/reviews/APP-4/links?fold=1", "")
	got := decodeAs[wire.ReviewLinks](t, body)
	var parts, files []string
	for _, l := range got.Changes {
		parts = append(parts, l.Part)
	}
	for _, f := range got.Files {
		files = append(files, f.Item+" "+f.Path)
	}
	if code != 200 || !slices.Equal(parts, []string{"", "APP-5", "APP-4"}) || !slices.Equal(files, []string{"APP-5 app-5.go", "APP-4 app-4.go"}) ||
		len(got.Landed) != 1 || got.Landed[0].Item != "APP-5" || !strings.Contains(got.Landed[0].URL, "/-/compare/") {
		t.Fatal(code, body)
	}
}
