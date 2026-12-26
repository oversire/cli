package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/notify/notices"
)

const maxPressBody = 64 << 10

// Do runs a request on the routes of this daemon as a person, who asks for the caller by (Server.Do of the daemon).
type Do func(ctx context.Context, by Caller, method, path string, body []byte) (int, []byte)

type noticeRoutes struct {
	desk *notices.Desk
	do   Do
}

// NoticeRoutes gives the notice routes. do runs the call of a button, and wrap sends the call of a member to the home.
func NoticeRoutes(desk *notices.Desk, do Do, wrap func(http.HandlerFunc) http.HandlerFunc) []Route {
	n := noticeRoutes{desk, do}
	return []Route{
		{Pattern: "GET /v1/notices", Access: Member, Handle: wrap(n.list)},
		{Pattern: "POST /v1/notices/{id}/press", Access: Member,
			Handle: wrap(RefuseDaemonUnlessForwarded("A daemon does not press a notice button.", n.press))},
		{Pattern: "POST /v1/notices/test", Access: Member, Handle: wrap(n.test)},
	}
}

func (n noticeRoutes) list(w http.ResponseWriter, r *http.Request) {
	c, _ := CallerFrom(r.Context())
	WriteJSON(w, http.StatusOK, n.desk.Page(c.Viewer()))
}

// callAnswer is the answer of the call of a button that the daemon refused. The press gets the same one.
type callAnswer struct {
	status int
	text   string
}

func (e *callAnswer) Error() string { return e.text }

func (n noticeRoutes) press(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get(app.AgentHeader)) != "" {
		WriteError(w, http.StatusForbidden, "A person presses a notice button.")
		return
	}
	var p notices.NoticePress
	if !Decode(w, r, maxPressBody, "notice: ", &p) {
		return
	}
	by, _ := CallerFrom(r.Context())
	run := func(ctx context.Context, method, path string, body []byte) error {
		status, out := n.do(ctx, by, method, path, body)
		if status < http.StatusMultipleChoices {
			return nil
		}
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(out, &e) // an answer with no error text gets the text of its status
		return &callAnswer{status, cmp.Or(e.Error, http.StatusText(status))}
	}
	err := n.desk.Press(r.Context(), by.Viewer(), run, r.PathValue("id"), p)
	var answer *callAnswer
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.As(err, &answer):
		WriteError(w, answer.status, answer.text)
	case errors.Is(err, notices.ErrReadOnly):
		WriteError(w, http.StatusForbidden, err.Error())
	default:
		Fail(w, err)
	}
}

func (n noticeRoutes) test(w http.ResponseWriter, _ *http.Request) {
	if !n.desk.Test() {
		WriteError(w, http.StatusServiceUnavailable, "No client can show a notice now. `oversire notice ls` shows the notice.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Viewer gives the rights of the caller for the buttons of a notice.
func (c Caller) Viewer() notify.Viewer {
	return notify.Viewer{ReadOnly: c.ReadOnly(), Loopback: c.Loopback}
}

// screenServer is the part of the daemon server that knows the clients.
type screenServer interface {
	Screens() []Screen
	SendScreen(id uint64, msg any) bool
	OnScreen(fn func(Screen))
}

// NotifyClients gives the clients of the server to the notify modules.
type NotifyClients struct{ srv screenServer }

func NewNotifyClients(srv screenServer) NotifyClients { return NotifyClients{srv} }

func (c NotifyClients) Screens() []notify.Screen {
	var out []notify.Screen
	for _, s := range c.srv.Screens() {
		out = append(out, s.notify())
	}
	return out
}

func (c NotifyClients) SendScreen(id uint64, msg any) bool { return c.srv.SendScreen(id, msg) }

// OnScreen adds fn, which runs after a client sent its state. fn must not block.
func (c NotifyClients) OnScreen(fn func(notify.Screen)) {
	c.srv.OnScreen(func(s Screen) { fn(s.notify()) })
}

func (s Screen) notify() notify.Screen {
	return notify.Screen{ID: s.ID, Notices: s.Notices, Stream: s.Stream, Viewer: s.Caller.Viewer()}
}
