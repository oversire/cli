package notices

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"

	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/wire"
)

// Button is one button of a notice or of a popover row, with what the daemon does for a press. Only daemon code
// gives ID, Label, Route and the Call: text of an agent or a vendor never does.
type Button struct {
	ID, Label   string
	Route       string // the client opens this page
	Run         *Call  // or the client posts the press route, and the daemon runs this
	Input       string // not empty: the button asks for a text, with this placeholder
	Destructive bool
	Answers     bool // answers a question: a "Read and answer" browser can press it
	HomeOnly    bool // only a client on the home machine gets it
}

// Act gives a button that the daemon runs: method and path are a route of the daemon.
func Act(label, method, path string, body map[string]any) Button {
	return call(label, &Call{Method: method, Path: path, Body: body})
}

// Call is a POST or a PUT of the daemon. TextKey is the key of Body, or of its args, that gets the typed text.
type Call struct {
	Method, Path string
	Body         map[string]any
	TextKey      string
}

func post(path string, body map[string]any) *Call {
	return &Call{Method: http.MethodPost, Path: path, Body: body}
}

// action is a call of the action table.
func action(id string, args map[string]any) *Call {
	return post("/v1/actions/"+id, map[string]any{"args": args})
}

// route is a button that opens a page.
func route(label, page string) Button { return Button{ID: slug(label), Label: label, Route: page} }

// call is a button that the daemon runs.
func call(label string, c *Call) Button { return Button{ID: slug(label), Label: label, Run: c} }

// reply is a button that sends a typed text in c.
func reply(c *Call, key, placeholder string) Button {
	c.TextKey = key
	return Button{ID: "reply", Label: "Reply", Run: c, Input: placeholder}
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(label string) string {
	return strings.Trim(notSlug.ReplaceAllString(strings.ToLower(label), "-"), "-")
}

var notID = regexp.MustCompile(`[^A-Za-z0-9._:-]`)

// ID gives a notice id from parts that can have each character. An id that changes gets a short hash, so two
// names do not give one id.
func ID(raw string) string {
	id := notID.ReplaceAllString(raw, "-")
	if id == raw {
		return id
	}
	sum := sha256.Sum256([]byte(raw))
	return id + "-" + hex.EncodeToString(sum[:4])
}

// View gives the buttons that the caller gets for the notice or the row id. A "Read and answer" browser gets
// only the buttons that open a page or answer a question.
func View(c notify.Viewer, id string, buttons []Button) []wire.NoticeButton {
	out := []wire.NoticeButton{}
	for _, b := range buttons {
		if b.Run != nil && (c.ReadOnly && !b.Answers || b.HomeOnly && !c.Loopback) {
			continue
		}
		v := wire.NoticeButton{ID: b.ID, Label: b.Label, Route: b.Route, Destructive: b.Destructive}
		if b.Run != nil {
			v.Call = &wire.NoticeCall{Method: http.MethodPost, Path: "/v1/notices/" + id + "/press", Body: wire.NoticePress{Button: b.ID}}
		}
		if b.Input != "" {
			v.Input = &wire.NoticeInput{Field: "text", Placeholder: b.Input}
		}
		out = append(out, v)
	}
	return out
}
