package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// The live view of a session: GET /v1/sessions/{id}/stream. Contract: session-stream.json.

const attachTimeout = 10 * time.Second

// The limits of GET /v1/sessions/{id}/turns.
const (
	defaultTurnsLimit = 200
	maxTurnsLimit     = 1000
)

// TermSessions finds a session of the session book (session.Book).
type TermSessions interface {
	Get(id string) (session.DaemonSession, bool)
}

// TermMembers gives the other machines of the group (fleet.Roster).
type TermMembers interface {
	Self() fleet.GroupMember
	// MemberEndpoint gives the address of a member from the roster, and the credential of this daemon.
	MemberEndpoint(machine string) (base, token string, ok bool)
}

// Hold keeps a socket, so that a revoked device loses it (server.Server.Hold).
type Hold func(c Caller, conn *websocket.Conn) (release func())

// TermOptions are the parts of the live view of the sessions.
type TermOptions struct {
	Sessions TermSessions
	Open     runtime.Opener
	Hold     Hold
	Members  TermMembers // the machines of the relay; nil: none
	Log      *slog.Logger
	Now      func() time.Time
}

// TermRoutes serves GET /v1/sessions/{id}/stream and GET /v1/sessions/{id}/turns.
func TermRoutes(o TermOptions) []Route {
	t := termRoutes{o: o, leases: newSizeLeases(o.Now)}
	return []Route{
		{Pattern: "GET /v1/sessions/{id}/stream", Access: Member, Handle: t.stream},
		{Pattern: "GET /v1/sessions/{id}/turns", Access: Member, Handle: t.turns},
	}
}

type termRoutes struct {
	o      TermOptions
	leases *sizeLeases
}

// turns gives the turns after a seq, as one page. It reads the history and no live turns.
func (a termRoutes) turns(w http.ResponseWriter, r *http.Request) {
	if c, _ := CallerFrom(r.Context()); r.Header.Get("Origin") != "" && !c.IsWeb() {
		WriteError(w, http.StatusForbidden, "a web page cannot read the turns of a session")
		return
	}
	after, ok := intParam(w, r, "after", 0, 0, 1<<31-1)
	if !ok {
		return
	}
	limit, ok := intParam(w, r, "limit", defaultTurnsLimit, 1, maxTurnsLimit)
	if !ok {
		return
	}
	ses, found := a.o.Sessions.Get(r.PathValue("id"))
	if !found {
		WriteError(w, http.StatusNotFound, "no session")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	src, err := a.o.Open.Chat(ctx, ses)
	if errors.Is(err, runtime.ErrNoView) {
		WriteError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	history, _, err := src.Turns(ctx, after)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	page := session.SessionTurnsPage{Turns: []session.SessionTurn{}, More: len(history) > limit}
	page.Turns = append(page.Turns, history[:min(limit, len(history))]...)
	WriteJSON(w, http.StatusOK, page)
}

// intParam reads an integer query parameter in [lo, hi]. It writes 400 and gives false when the value is bad.
func intParam(w http.ResponseWriter, r *http.Request, name string, def, lo, hi int) (int, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		WriteError(w, http.StatusBadRequest, "bad "+name+": use an integer from "+strconv.Itoa(lo)+" to "+strconv.Itoa(hi))
		return 0, false
	}
	return n, true
}

func (a termRoutes) stream(w http.ResponseWriter, r *http.Request) {
	// The app sends no Origin. A web page always does: only the web app reaches a terminal. The server checked its Origin.
	caller, _ := CallerFrom(r.Context())
	if r.Header.Get("Origin") != "" && !caller.IsWeb() {
		WriteError(w, http.StatusForbidden, "a web page cannot open a session stream")
		return
	}
	if m := r.URL.Query().Get("machine"); a.o.Members != nil && m != "" && m != a.o.Members.Self().Machine {
		a.relay(w, r, m)
		return
	}
	ses, ok := a.o.Sessions.Get(r.PathValue("id"))
	if !ok {
		WriteError(w, http.StatusNotFound, "no session")
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	defer a.o.Hold(caller, conn)()
	conn.SetReadLimit(termReadLimit)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	attach, err := readAttach(ctx, conn)
	if err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, err.Error())
		return
	}
	v := newViewer(conn, ses.ID, a.leases, a.o.Now)
	v.readOnly = caller.ReadOnly()
	go v.readLoop(ctx)
	go pinger(ctx, conn, cancel)
	log := a.o.Log.With("session", ses.ID, "view", attach.View)

	switch attach.View {
	case session.ViewTerminal:
		src, err := a.o.Open.Terminal(ctx, ses)
		if err != nil {
			a.refuse(ctx, v, err)
			return
		}
		err = v.terminal(ctx, src, runtime.Viewport{Cols: attach.Cols, Rows: attach.Rows})
		log.DebugContext(ctx, "stream end", "err", err)
	case session.ViewChat:
		src, err := a.o.Open.Chat(ctx, ses)
		if err != nil {
			a.refuse(ctx, v, err)
			return
		}
		after := 0
		if attach.After != nil {
			after = *attach.After
		}
		err = v.chat(ctx, src, after)
		log.DebugContext(ctx, "stream end", "err", err)
	default:
		_ = conn.Close(websocket.StatusPolicyViolation, "unknown view")
	}
}

func (a termRoutes) refuse(ctx context.Context, v *viewer, err error) {
	code := "sourceFailed"
	if errors.Is(err, runtime.ErrNoView) {
		code = "unsupported"
	}
	v.fail(ctx, code, err.Error())
	_ = v.conn.Close(websocket.StatusNormalClosure, code)
}

func readAttach(ctx context.Context, conn *websocket.Conn) (session.StreamAttach, error) {
	rctx, done := context.WithTimeout(ctx, attachTimeout)
	defer done()
	typ, data, err := conn.Read(rctx)
	if err != nil {
		return session.StreamAttach{}, err
	}
	if typ != websocket.MessageText {
		return session.StreamAttach{}, errors.New("the first frame must be attach")
	}
	m, err := session.DecodeClientFrame(data)
	if err != nil {
		return session.StreamAttach{}, err
	}
	at, ok := m.(session.StreamAttach)
	if !ok {
		return session.StreamAttach{}, errors.New("the first frame must be attach")
	}
	return at, nil
}
