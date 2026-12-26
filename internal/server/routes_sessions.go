package server

import (
	"context"
	"net/http"

	"github.com/oversire/cli/internal/session"
)

// SessionAccounts holds the Claude account of each harness session (session.Accounts).
type SessionAccounts interface {
	Record(ctx context.Context, harnessSession, account string) (session.SessionAccount, error)
	Get(harnessSession string) (session.SessionAccount, error)
}

const maxSessionAccountBody = 4 << 10

// SessionAccountRoutes gives the routes of the session accounts. Both read and write the records of this Mac, so
// they are loopback only.
func SessionAccountRoutes(accounts SessionAccounts) []Route {
	a := sessionAccountRoutes{accounts}
	return []Route{
		{Pattern: "PUT /v1/session-accounts/{session}", Access: LoopbackOnly, Handle: a.put},
		{Pattern: "GET /v1/session-accounts/{session}", Access: LoopbackOnly, Handle: a.get},
	}
}

type sessionAccountRoutes struct{ accounts SessionAccounts }

func (a sessionAccountRoutes) put(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Account string `json:"account"`
	}
	if !Decode(w, r, maxSessionAccountBody, "session account", &in) {
		return
	}
	rec, err := a.accounts.Record(r.Context(), r.PathValue("session"), in.Account)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, rec)
}

func (a sessionAccountRoutes) get(w http.ResponseWriter, r *http.Request) {
	rec, err := a.accounts.Get(r.PathValue("session"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, rec)
}

// SessionAsker sends the question of an ask to a session and gives the reply of its turn (ask.Asker).
type SessionAsker interface {
	Ask(ctx context.Context, id string, a session.SessionAsk) session.SessionAskReply
}

const maxAskBody = 64 << 10

// SessionAskRoutes gives the route of a question to a session.
func SessionAskRoutes(asker SessionAsker) []Route {
	h := askRoute{asker}
	return []Route{{Pattern: "POST /v1/sessions/{id}/ask", Access: Member, Handle: h.post}}
}

type askRoute struct{ asker SessionAsker }

func (h askRoute) post(w http.ResponseWriter, r *http.Request) {
	var a session.SessionAsk
	err := ReadJSON(r, maxAskBody, &a)
	if err == nil {
		err = a.Check()
	}
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, session.SessionAskReply{Error: session.AskBadRequest, Message: err.Error()})
		return
	}
	reply := h.asker.Ask(r.Context(), r.PathValue("id"), a)
	WriteJSON(w, askStatus(reply.Error), reply)
}

// askStatus is the HTTP status of a reply with the error e. A reply with a turn end has no error.
func askStatus(e string) int {
	switch e {
	case session.AskNoSession:
		return http.StatusNotFound
	case session.AskBusy, session.AskUnsupported:
		return http.StatusConflict
	case session.AskSendFailed:
		return http.StatusBadGateway
	case session.AskGone:
		return http.StatusGone
	case session.AskTimeout:
		return http.StatusGatewayTimeout
	}
	return http.StatusOK
}
