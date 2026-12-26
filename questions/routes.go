package questions

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/server"
)

// CodeTerminal: the read of the screen or the send of a key failed.
const CodeTerminal = "terminal_failed"

// Routes gives the question routes of the local-hub API.
func (c *Channel) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/questions", Access: server.Member, Handle: c.serveList},
		{Pattern: "POST /v1/questions/{id}/answer", Access: server.Member, Handle: c.serveAnswer},
		{Pattern: "GET /v1/questions/{id}/given", Access: server.Member, Handle: c.serveGiven},
		{Pattern: "POST /v1/questions/{id}/dismiss", Access: server.Member, Handle: c.serveDismiss},
	}
}

// serveList gives the open questions that are not dismissed. With all=1 it gives Recent.
func (c *Channel) serveList(w http.ResponseWriter, r *http.Request) {
	views := c.Recent()
	if r.URL.Query().Get("all") == "1" {
		server.WriteJSON(w, http.StatusOK, struct {
			Questions []session.QuestionView `json:"questions"`
		}{views})
		return
	}
	page := session.DaemonQuestionsPage{Questions: []session.DaemonQuestion{}}
	for _, v := range views {
		if !v.Dismissed && (v.State == session.QuestionOpen || v.State == session.QuestionSending) {
			page.Questions = append(page.Questions, v.DaemonQuestion)
		}
	}
	server.WriteJSON(w, http.StatusOK, page)
}

func (c *Channel) serveDismiss(w http.ResponseWriter, r *http.Request) {
	if !c.Dismiss(r.PathValue("id")) {
		server.WriteError(w, http.StatusNotFound, "no open question "+r.PathValue("id"))
		return
	}
	server.WriteJSON(w, http.StatusOK, struct{}{})
}

func (c *Channel) serveAnswer(w http.ResponseWriter, r *http.Request) {
	var a session.QuestionAnswer
	err := server.ReadJSON(r, 1<<20, &a)
	if err != nil {
		server.WriteJSON(w, http.StatusBadRequest, session.DaemonAnswerResult{Result: session.AnswerError, Code: "bad_request", Message: err.Error()})
		return
	}
	res, err := c.Answer(r.Context(), r.PathValue("id"), a)
	switch {
	case errors.Is(err, ErrBadAnswer):
		server.WriteJSON(w, http.StatusBadRequest, session.DaemonAnswerResult{Result: session.AnswerError, Code: "bad_answer", Message: err.Error()})
	case err != nil:
		server.WriteJSON(w, http.StatusBadGateway, session.DaemonAnswerResult{Result: session.AnswerError, Code: CodeTerminal, Message: err.Error()})
	default:
		server.WriteJSON(w, http.StatusOK, res)
	}
}

func (c *Channel) serveGiven(w http.ResponseWriter, r *http.Request) {
	a, err := c.Given(r.Context(), r.PathValue("id"))
	if err != nil {
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, struct {
		Answer *session.QuestionAnswer `json:"answer"`
	}{a})
}
