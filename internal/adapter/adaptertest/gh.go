package adaptertest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// GH answers "gh api -i -X METHOD path" from a, with the output and the exit code of gh.
// The URL of a request is the path.
func GH(a *Answers) GHRunner { return GHRunner{a} }

// GHRunner is the Runner of GH.
type GHRunner struct{ answers *Answers }

func (g GHRunner) Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	fail := func() ([]byte, []byte, error) {
		return nil, []byte("gh: no answer for " + strings.Join(args, " ")), ExitError(1)
	}
	if exe != "gh" || len(args) < 5 || args[0] != "api" || args[1] != "-i" || args[2] != "-X" {
		return fail()
	}
	var body io.Reader
	if stdin != nil {
		body = bytes.NewReader(stdin)
	}
	req, err := http.NewRequestWithContext(ctx, args[3], args[4], body)
	if err != nil {
		return nil, nil, err
	}
	for i := 5; i+1 < len(args); i++ {
		if key, value, ok := strings.Cut(args[i+1], ": "); ok && args[i] == "-H" {
			req.Header.Add(key, value)
		}
	}
	resp, err := g.answers.Do(req)
	if err != nil {
		return fail()
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	fmt.Fprintf(&out, "HTTP/2.0 %d %s\n", resp.StatusCode, http.StatusText(resp.StatusCode))
	_ = resp.Header.Write(&out)
	out.WriteString("\r\n")
	_, _ = io.Copy(&out, resp.Body)
	if resp.StatusCode >= 300 {
		return out.Bytes(), fmt.Appendf(nil, "gh: HTTP %d", resp.StatusCode), ExitError(1)
	}
	return out.Bytes(), nil, nil
}
