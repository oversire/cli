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

const maxAccountBody = 4 << 10

// SessionAccountRoutes gives the routes of the session accounts. Both read and write the records of this Mac, so
// they are loopback only.
func SessionAccountRoutes(accounts SessionAccounts) []Route {
	a := accountRoutes{accounts}
	return []Route{
		{Pattern: "PUT /v1/session-accounts/{session}", Access: LoopbackOnly, Handle: a.put},
		{Pattern: "GET /v1/session-accounts/{session}", Access: LoopbackOnly, Handle: a.get},
	}
}

type accountRoutes struct{ accounts SessionAccounts }

func (a accountRoutes) put(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Account string `json:"account"`
	}
	if !Decode(w, r, maxAccountBody, "session account", &in) {
		return
	}
	rec, err := a.accounts.Record(r.Context(), r.PathValue("session"), in.Account)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, rec)
}

func (a accountRoutes) get(w http.ResponseWriter, r *http.Request) {
	rec, err := a.accounts.Get(r.PathValue("session"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, rec)
}
