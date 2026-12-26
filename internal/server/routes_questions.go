package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/questions"
)

const (
	maxAnswerBody = 1 << 20
	// codeTerminal: the read of the screen or the send of a key failed.
	codeTerminal = "terminal_failed"
)

// QuestionRoutes gives the question routes of the local-hub API.
func QuestionRoutes(c *questions.Channel) []Route {
	q := questionRoutes{c}
	return []Route{
		{Pattern: "GET /v1/questions", Access: Member, Handle: q.list},
		{Pattern: "POST /v1/questions/{id}/answer", Access: Member, Handle: q.answer},
		{Pattern: "GET /v1/questions/{id}/given", Access: Member, Handle: q.given},
		{Pattern: "POST /v1/questions/{id}/dismiss", Access: Member, Handle: q.dismiss},
	}
}

type questionRoutes struct{ channel *questions.Channel }

// list gives the open questions that are not dismissed. With all=1 it gives Recent.
func (q questionRoutes) list(w http.ResponseWriter, r *http.Request) {
	views := q.channel.Recent()
	if r.URL.Query().Get("all") == "1" {
		WriteJSON(w, http.StatusOK, struct {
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
	WriteJSON(w, http.StatusOK, page)
}

func (q questionRoutes) dismiss(w http.ResponseWriter, r *http.Request) {
	if !q.channel.Dismiss(r.PathValue("id")) {
		WriteError(w, http.StatusNotFound, "no open question "+r.PathValue("id"))
		return
	}
	WriteJSON(w, http.StatusOK, struct{}{})
}

func (q questionRoutes) answer(w http.ResponseWriter, r *http.Request) {
	var a session.QuestionAnswer
	err := ReadJSON(r, maxAnswerBody, &a)
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, session.DaemonAnswerResult{Result: session.AnswerError, Code: "bad_request", Message: err.Error()})
		return
	}
	res, err := q.channel.Answer(r.Context(), r.PathValue("id"), a)
	switch {
	case errors.Is(err, questions.ErrBadAnswer):
		WriteJSON(w, http.StatusBadRequest, session.DaemonAnswerResult{Result: session.AnswerError, Code: "bad_answer", Message: err.Error()})
	case err != nil:
		WriteJSON(w, http.StatusBadGateway, session.DaemonAnswerResult{Result: session.AnswerError, Code: codeTerminal, Message: err.Error()})
	default:
		WriteJSON(w, http.StatusOK, res)
	}
}

func (q questionRoutes) given(w http.ResponseWriter, r *http.Request) {
	a, err := q.channel.Given(r.Context(), r.PathValue("id"))
	if err != nil {
		WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, struct {
		Answer *session.QuestionAnswer `json:"answer"`
	}{a})
}

type questionActions struct{ board *questions.Board }

// QuestionActions gives the question entries of the action table.
func QuestionActions(b *questions.Board) []Action {
	a := questionActions{b}
	id := ActionArg{Name: "id", Type: ArgString, Help: "The question id from question.list.", Required: true}
	return []Action{
		{ID: "question.list", Title: "Questions", Kind: ActionRead, Command: "question ls", Run: a.list,
			Help: "Lists the agent questions of all machines that wait for an answer, with their items and options. " +
				"Answer with question.answer. `all` true adds the answered ones. Returns {questions}.",
			Args: []ActionArg{{Name: "all", Type: ArgBool, Help: "Also the answered and closed questions."}}},
		{ID: "question.answer", Title: "Answer question", Kind: ActionChange, Command: "question answer", Run: a.answer,
			Help: "Answers an open agent question on the machine of its session. `answers` maps each question item id to an " +
				"option label, a list of labels, or free text. With one item, `answer` is enough.",
			Args: []ActionArg{id, {Name: "answers", Type: ArgObject, Help: "Item id → label, labels or text."},
				{Name: "answer", Type: ArgString, Help: "The answer of a question with one item."},
				{Name: "note", Type: ArgString, Help: "A note for the agent."}}},
		{ID: "question.dismiss", Title: "Dismiss question", Kind: ActionChange, Command: "question dismiss", Run: a.dismiss,
			Help: "Hides an open question in OverSire. The agent still waits.", Args: []ActionArg{id}},
	}
}

func (a questionActions) list(ctx context.Context, c Call) (Answer, error) {
	var in struct{ All bool }
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	rows := a.board.Rows(ctx, in.All)
	summary := fmt.Sprintf("%d questions.", len(rows))
	if len(rows) == 1 {
		summary = "1 question."
	}
	return Answer{Summary: summary, Data: app.ClipData(map[string]any{"questions": rows}, app.ReadLimit)}, nil
}

func (a questionActions) answer(ctx context.Context, c Call) (Answer, error) {
	var in struct {
		ID, Note string
		Answers  map[string]any
		Answer   any
	}
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	res, err := a.board.Answer(ctx, in.ID, in.Note, in.Answers, in.Answer)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	summary := "The answer is sent."
	switch res.Result {
	case session.AnswerAlreadyAnswered:
		summary = "Another client answered this question already."
	case session.AnswerGone:
		summary = "The question is gone. The agent does not wait for it."
	}
	return Answer{Summary: summary, Data: res}, nil
}

func (a questionActions) dismiss(ctx context.Context, c Call) (Answer, error) {
	var in struct{ ID string }
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	if in.ID == "" {
		return Answer{}, NotAllowed("Give the question id.")
	}
	return Answer{Summary: "The question is hidden."}, a.board.Dismiss(ctx, in.ID)
}
