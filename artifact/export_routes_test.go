package artifact

import (
	"net/url"
	"strings"
	"testing"

	art "github.com/oversire/cli/internal/artifact"
)

// TestExportVersionQuery: exportVersion reads each field of the query.
func TestExportVersionQuery(t *testing.T) {
	in, err := exportVersion(urlValues("format=png", "v=3", "board=a/b.html", "paper=a4"))
	if err != nil || in.Format != art.ArtifactExportPNG || in.Version != 3 || in.Board != "a/b.html" || in.Paper != "a4" || in.Draft {
		t.Fatalf("%+v %v", in, err)
	}
	if in, err = exportVersion(urlValues("format=pdf", "draft=true")); err != nil || !in.Draft || in.Version != 0 {
		t.Fatalf("%+v %v", in, err)
	}
	if _, err = exportVersion(urlValues("format=pdf", "draft=maybe")); err == nil {
		t.Fatal("a bad draft value passed")
	}
}

// urlValues builds a query from its parts: urlValues("format=png", "v=3").
func urlValues(kv ...string) url.Values {
	q, err := url.ParseQuery(strings.Join(kv, "&"))
	if err != nil {
		panic(err)
	}
	return q
}
