package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
)

const agentReason = "An agent cannot write on another machine."

// relay joins the socket of the caller to the stream of the session on machine. The member sees the daemon,
// not the caller, so the rights of the caller apply here. It keeps no data: the acks go to the member, so the
// member stops at maxInFlight.
func (a termRoutes) relay(w http.ResponseWriter, req *http.Request, machine string) {
	base, token, ok := a.o.Members.MemberEndpoint(machine)
	if !ok {
		WriteError(w, http.StatusNotFound, "No machine "+machine+" in the group.")
		return
	}
	dctx, done := context.WithTimeout(req.Context(), attachTimeout)
	defer done()
	member, res, err := websocket.Dial(dctx, base+"/v1/sessions/"+url.PathEscape(req.PathValue("id"))+"/stream",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		relayRefused(w, res, machine)
		return
	}
	defer func() { _ = member.CloseNow() }()
	member.SetReadLimit(-1) // a snapshot has the scrollback
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	caller, _ := CallerFrom(req.Context())
	defer a.o.Hold(caller, conn)()
	conn.SetReadLimit(termReadLimit)

	reason := "" // why the caller cannot write
	switch {
	case caller.ReadOnly():
		reason = readOnlyReason
	case req.Header.Get(app.AgentHeader) != "":
		reason = agentReason
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go pinger(ctx, conn, cancel)
	go func() {
		defer cancel()
		toMember(ctx, conn, member, reason)
	}()
	toViewer(ctx, member, conn, reason)
}

// relayRefused gives the refusal of the member to the caller.
func relayRefused(w http.ResponseWriter, res *http.Response, machine string) {
	if res == nil {
		WriteError(w, http.StatusBadGateway, machine+" does not answer.")
		return
	}
	var body struct{ Error string }
	raw, _ := io.ReadAll(res.Body)
	switch {
	case json.Unmarshal(raw, &body) == nil && body.Error != "":
		WriteError(w, res.StatusCode, body.Error)
	case res.StatusCode == http.StatusNotFound:
		WriteError(w, http.StatusConflict, "Update oversire on "+machine+".")
	default:
		WriteError(w, http.StatusBadGateway, machine+" refused the stream: "+strings.TrimSpace(string(raw)))
	}
}

// toMember passes the frames of the viewer. With a reason, only attach and ack pass.
func toMember(ctx context.Context, conn, member *websocket.Conn, reason string) {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		to := member
		if reason != "" && !readsOnly(typ, data) {
			to, typ = conn, websocket.MessageText
			if data, err = session.Encode(session.StreamError{Code: "notWritable", Message: reason}); err != nil {
				return
			}
		}
		if relayWrite(ctx, to, typ, data) != nil {
			return
		}
	}
}

func readsOnly(typ websocket.MessageType, data []byte) bool {
	if typ != websocket.MessageText {
		return false
	}
	m, err := session.DecodeClientFrame(data)
	if err != nil {
		return false
	}
	switch m.(type) {
	case session.StreamAttach, session.StreamAck:
		return true
	}
	return false
}

// toViewer passes the frames and the close of the member. With a reason, the viewer learns that it cannot write.
func toViewer(ctx context.Context, member, conn *websocket.Conn, reason string) {
	for {
		typ, data, err := member.Read(ctx)
		if err != nil {
			if ce, ok := errors.AsType[websocket.CloseError](err); ok {
				_ = conn.Close(ce.Code, ce.Reason)
			}
			return
		}
		if reason != "" && typ == websocket.MessageText {
			data = withoutWrite(data, reason)
		}
		if relayWrite(ctx, conn, typ, data) != nil {
			return
		}
	}
}

// withoutWrite gives an attached frame with no write rights. Each other frame stays.
func withoutWrite(data []byte, reason string) []byte {
	m, err := session.DecodeDaemonFrame(data)
	at, ok := m.(session.StreamAttached)
	if err != nil || !ok {
		return data
	}
	at.Writable, at.Resizable, at.Reason = false, false, reason
	if b, err := session.Encode(at); err == nil {
		return b
	}
	return data
}

func relayWrite(ctx context.Context, conn *websocket.Conn, typ websocket.MessageType, data []byte) error {
	wctx, done := context.WithTimeout(ctx, writeTimeout)
	defer done()
	return conn.Write(wctx, typ, data)
}
