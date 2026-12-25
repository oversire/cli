package term

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const agentReason = "An agent cannot write on another machine."

// Relay passes the stream of a session on another machine of the group to a viewer. It keeps no data: the
// acks go to the member, so the member stops at MaxInFlight.
type Relay struct {
	members server.Members
	hold    Hold
}

// NewRelay dials the members with the credential of this daemon.
func NewRelay(members server.Members, hold Hold) *Relay { return &Relay{members: members, hold: hold} }

// Stream joins the socket of the caller to the stream of the session on machine. The member sees the daemon,
// not the caller, so the rights of the caller apply here.
func (r *Relay) Stream(w http.ResponseWriter, req *http.Request, machine string) {
	base, token, ok := r.members.MemberEndpoint(machine)
	if !ok {
		server.WriteError(w, http.StatusNotFound, "No machine "+machine+" in the group.")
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
	defer member.CloseNow()
	member.SetReadLimit(-1) // a snapshot has the scrollback
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	caller, _ := server.CallerFrom(req.Context())
	defer r.hold(caller, conn)()
	conn.SetReadLimit(readLimit)

	reason := "" // why the caller cannot write
	switch {
	case caller.ReadOnly():
		reason = readOnlyReason
	case req.Header.Get(server.AgentHeader) != "":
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
		server.WriteError(w, http.StatusBadGateway, machine+" does not answer.")
		return
	}
	var body struct{ Error string }
	raw, _ := io.ReadAll(res.Body)
	switch {
	case json.Unmarshal(raw, &body) == nil && body.Error != "":
		server.WriteError(w, res.StatusCode, body.Error)
	case res.StatusCode == http.StatusNotFound:
		server.WriteError(w, http.StatusConflict, "Update oversire on "+machine+".")
	default:
		server.WriteError(w, http.StatusBadGateway, machine+" refused the stream: "+strings.TrimSpace(string(raw)))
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
			if data, err = wire.Encode(wire.StreamError{Code: "notWritable", Message: reason}); err != nil {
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
	m, err := wire.DecodeClientFrame(data)
	if err != nil {
		return false
	}
	switch m.(type) {
	case wire.StreamAttach, wire.StreamAck:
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
	m, err := wire.DecodeDaemonFrame(data)
	at, ok := m.(wire.StreamAttached)
	if err != nil || !ok {
		return data
	}
	at.Writable, at.Resizable, at.Reason = false, false, reason
	if b, err := wire.Encode(at); err == nil {
		return b
	}
	return data
}

func relayWrite(ctx context.Context, conn *websocket.Conn, typ websocket.MessageType, data []byte) error {
	wctx, done := context.WithTimeout(ctx, writeTimeout)
	defer done()
	return conn.Write(wctx, typ, data)
}
