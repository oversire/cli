package questions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
)

// The time limits of the calls to a daemon. A form is typed page by page.
const (
	listWait   = 5 * time.Second
	answerWait = 45 * time.Second
)

// The methods and the status codes of HTTP that the calls use. Only the edges import net/http.
const (
	methodGet  = "GET"
	methodPost = "POST"

	statusForbidden = 403
	statusNotFound  = 404
)

// Board gives the questions of all machines of the group, and answers and hides them.
type Board struct {
	group    *fleet.Roster
	keyOf    func(session.DaemonSession) string
	sessions func(context.Context) []session.DaemonSession
}

// NewBoard needs the sessions of the group, each with its machine, and the item of a session.
func NewBoard(g *fleet.Roster, keyOf func(session.DaemonSession) string, sessions func(context.Context) []session.DaemonSession) *Board {
	return &Board{group: g, keyOf: keyOf, sessions: sessions}
}

// Actions gives the entries of the table.
func (b *Board) Actions() []action.Spec {
	id := action.Arg{Name: "id", Type: action.String, Help: "The question id from question.list.", Required: true}
	return []action.Spec{
		{ID: "question.list", Title: "Questions", Kind: action.Read, Command: "question ls", Run: b.list,
			Help: "Lists the agent questions of all machines that wait for an answer, with their items and options. " +
				"Answer with question.answer. `all` true adds the answered ones. Returns {questions}.",
			Args: []action.Arg{{Name: "all", Type: action.Bool, Help: "Also the answered and closed questions."}}},
		{ID: "question.answer", Title: "Answer question", Kind: action.Change, Command: "question answer", Run: b.answer,
			Help: "Answers an open agent question on the machine of its session. `answers` maps each question item id to an " +
				"option label, a list of labels, or free text. With one item, `answer` is enough.",
			Args: []action.Arg{id, {Name: "answers", Type: action.Object, Help: "Item id → label, labels or text."},
				{Name: "answer", Type: action.String, Help: "The answer of a question with one item."},
				{Name: "note", Type: action.String, Help: "A note for the agent."}}},
		{ID: "question.dismiss", Title: "Dismiss question", Kind: action.Change, Command: "question dismiss", Run: b.dismiss,
			Help: "Hides an open question in OverSire. The agent still waits.", Args: []action.Arg{id}},
	}
}

// found is a question on a machine of the group.
type found struct {
	machine string
	q       session.QuestionView
}

func (f found) id() string { return "daemon:" + f.machine + ":" + f.q.ID }

// read asks each machine at the same time. An offline machine gives no question and an error.
func (b *Board) read(ctx context.Context, machines []string) ([]found, error) {
	lists, errs := make([][]session.QuestionView, len(machines)), make([]error, len(machines))
	var wg sync.WaitGroup
	for i, m := range machines {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, listWait)
			defer cancel()
			var page struct{ Questions []session.QuestionView }
			errs[i] = b.group.Call(ctx, m, methodGet, "/v1/questions?all=1", nil, &page)
			lists[i] = page.Questions
		})
	}
	wg.Wait()
	var out []found
	for i, list := range lists {
		for _, q := range list {
			// An old daemon gives only its open questions, with no state.
			q.State = cmp.Or(q.State, session.QuestionOpen)
			out = append(out, found{machine: machines[i], q: q})
		}
	}
	return out, errors.Join(errs...)
}

func (b *Board) machines() []string {
	var out []string
	for _, m := range b.group.Members() {
		out = append(out, m.Machine)
	}
	if len(out) == 0 {
		out = []string{b.group.Self().Machine}
	}
	return out
}

// find gives the question with the id of question.list, or with the id that its daemon gave. It gives nil when no
// machine has it, and an error when the machine of the id does not answer.
func (b *Board) find(ctx context.Context, id string) (*found, error) {
	machines, raw, named := b.machines(), id, false
	if rest, ok := strings.CutPrefix(id, "daemon:"); ok {
		var m string
		if m, raw, named = strings.Cut(rest, ":"); named {
			machines = []string{m}
		}
	}
	list, err := b.read(ctx, machines)
	for _, f := range list {
		if f.q.ID == raw {
			return &f, nil
		}
	}
	if named && err != nil {
		return nil, fmt.Errorf("%s does not answer.", machines[0])
	}
	return nil, nil
}

func (b *Board) list(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ All bool }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	rows := b.rows(ctx, in.All)
	summary := fmt.Sprintf("%d questions.", len(rows))
	if len(rows) == 1 {
		summary = "1 question."
	}
	return action.Answer{Summary: summary, Data: action.Clip(map[string]any{"questions": rows}, action.ReadLimit)}, nil
}

// Of gives the open questions of the item key, for work.context.
func (b *Board) Of(ctx context.Context, key string) (out []session.QuestionFact) {
	for _, row := range b.rows(ctx, false) {
		if row.Key == nil || !strings.EqualFold(*row.Key, key) {
			continue
		}
		texts := make([]string, len(row.Items))
		for n, i := range row.Items {
			texts[n] = i.Text
		}
		out = append(out, session.QuestionFact{ID: row.ID, Text: strings.Join(texts, " / "), Items: len(row.Items), Via: row.Via,
			AskedAt: row.AskedAt.Format(time.RFC3339)})
	}
	return out
}

// rows gives the questions that are not hidden, oldest first. all adds the closed ones.
func (b *Board) rows(ctx context.Context, all bool) []session.QuestionRow {
	list, _ := b.read(ctx, b.machines())
	list = slices.DeleteFunc(list, func(f found) bool { return f.q.Dismissed || !all && f.q.State != session.QuestionOpen })
	slices.SortFunc(list, func(x, y found) int { return byAge(x.q.DaemonQuestion, y.q.DaemonQuestion) })
	keys := map[string]string{}
	if len(list) > 0 {
		for _, s := range b.sessions(ctx) {
			keys[s.Machine+"\n"+s.ID] = b.keyOf(s)
		}
	}
	rows := []session.QuestionRow{}
	for _, f := range list {
		q := f.q
		row := session.QuestionRow{ID: f.id(), Machine: f.machine, Session: q.Session, Harness: q.Harness, State: q.State, Via: q.Via,
			Answerable: q.Answerable, AskedAt: q.AskedAt.UTC().Truncate(time.Second), ExpiresAt: q.ExpiresAt, KeepGoing: q.KeepGoing,
			Items: []session.QuestionRowItem{}}
		if !q.Answerable {
			row.Via = session.ViaWaiting
		}
		if k := keys[f.machine+"\n"+q.Session]; k != "" {
			row.Key = &k
		}
		for _, it := range q.Items {
			labels, details := []string{}, []string{}
			for _, o := range it.Options {
				labels, details = append(labels, o.Label), append(details, o.Detail)
			}
			if !slices.ContainsFunc(details, func(d string) bool { return d != "" }) {
				details = nil
			}
			row.Items = append(row.Items, session.QuestionRowItem{ID: it.ID, Text: it.Text, Kind: it.Kind, Options: labels,
				AllowsOther: it.AllowsOther, Header: it.Header, Why: it.Why, Details: details})
		}
		rows = append(rows, row)
	}
	return rows
}

// given makes the answer of the item q from a label, a list of labels or a text.
func given(q session.DaemonQuestionItem, v any) (session.QuestionAnswerItem, error) {
	var texts []string
	switch v := v.(type) {
	case string:
		texts = []string{v}
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				texts = append(texts, s)
			}
		}
	}
	item := session.QuestionAnswerItem{ID: q.ID, Choices: []string{}}
	var other []string
	for _, t := range texts {
		if i := slices.IndexFunc(q.Options, func(o session.QuestionOption) bool { return strings.EqualFold(o.Label, t) }); i >= 0 {
			item.Choices = append(item.Choices, q.Options[i].Label)
		} else {
			other = append(other, t)
		}
	}
	item.Other = strings.Join(other, "\n")
	switch {
	case len(item.Choices) == 0 && strings.TrimSpace(item.Other) == "":
		return item, action.NotAllowed("Give an answer for item %s: %s", q.ID, q.Text)
	case len(other) > 0 && !q.AllowsOther && q.Kind != session.QuestionFree:
		labels := make([]string, len(q.Options))
		for i, o := range q.Options {
			labels[i] = o.Label
		}
		return item, action.NotAllowed("Item %s takes only: %s.", q.ID, strings.Join(labels, ", "))
	case len(texts) > 1 && (q.Kind == session.QuestionSingle || q.Kind == session.QuestionApprove):
		return item, action.NotAllowed("Item %s takes one option.", q.ID)
	}
	return item, nil
}

func (b *Board) answer(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		ID, Note string
		Answers  map[string]any
		Answer   any
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	f, err := b.find(ctx, in.ID)
	switch {
	case err != nil:
		return action.Answer{}, err
	case f == nil:
		return action.Answer{}, action.NotAllowed("No open question %s.", in.ID)
	case !f.q.Answerable:
		return action.Answer{}, action.NotAllowed("This question takes no answer here. Open the session.")
	}
	a := session.QuestionAnswer{ID: f.q.ID, Note: in.Note}
	for _, q := range f.q.Items {
		v, ok := in.Answers[q.ID]
		if !ok && len(f.q.Items) == 1 {
			v = in.Answer
		}
		item, err := given(q, v)
		if err != nil {
			return action.Answer{}, err
		}
		a.Items = append(a.Items, item)
	}
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	var res session.DaemonAnswerResult
	err = b.group.Call(ctx, f.machine, methodPost, "/v1/questions/"+url.PathEscape(f.q.ID)+"/answer", a, &res)
	if remote, ok := errors.AsType[*fleet.RemoteError](err); ok && json.Unmarshal(remote.Body, &res) == nil && res.Message != "" {
		err = errors.New(res.Message)
	}
	if err == nil && res.Result == session.AnswerError {
		err = errors.New(res.Message)
	}
	if err != nil {
		return action.Answer{}, fmt.Errorf("The answer did not reach the session: %s", err)
	}
	summary := "The answer is sent."
	switch res.Result {
	case session.AnswerAlreadyAnswered:
		summary = "Another client answered this question already."
	case session.AnswerGone:
		summary = "The question is gone. The agent does not wait for it."
	}
	return action.Answer{Summary: summary, Data: res}, nil
}

func (b *Board) dismiss(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ ID string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.ID == "" {
		return action.Answer{}, action.NotAllowed("Give the question id.")
	}
	hidden := action.Answer{Summary: "The question is hidden."}
	f, err := b.find(ctx, in.ID)
	if err != nil || f == nil {
		return hidden, err
	}
	ctx, cancel := context.WithTimeout(ctx, listWait)
	defer cancel()
	err = b.group.Call(ctx, f.machine, methodPost, "/v1/questions/"+url.PathEscape(f.q.ID)+"/dismiss", struct{}{}, nil)
	if remote, ok := errors.AsType[*fleet.RemoteError](err); ok {
		switch {
		// The question closed. A daemon that knows the route gives a text.
		case remote.Code == statusNotFound && remote.Text != "":
			err = nil
		case remote.Code == statusNotFound || remote.Code == statusForbidden:
			err = fmt.Errorf("The OverSire daemon on %s is too old for this. Run oversire update there.", f.machine)
		}
	}
	return hidden, err
}
