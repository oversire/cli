// Package ask makes the summary of a session and answers questions about it.
package ask

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	summaryKind = "session-summary" // of ai-outputs
	summaryKept = 200
	aiWait      = 60 * time.Second // the limit of an action, which an AI task needs
	textLimit   = 24_000           // the most bytes of a session that the AI reads
	maxBody     = 64 << 10
)

// Book is the session book (session.Book).
type Book interface {
	Get(id string) (wire.DaemonSession, bool)
}

// Summaries makes the summary of a session and answers questions about it. The work is on the machine of the
// session, with its AI engine: the actions of the home call the routes of that machine.
type Summaries struct{ o SummaryOptions }

type SummaryOptions struct {
	Book    Book
	History func(context.Context, wire.DaemonSession, wire.HistoryBudget) (wire.SessionDigest, error)
	Chats   interface {
		Chat(context.Context, wire.DaemonSession) (runtime.TurnSource, error)
	}
	Screen func(context.Context, wire.DaemonSession) ([]string, error)
	AI     interface {
		Run(context.Context, wire.AITask) (wire.AIResult, error)
	}
	Out  *ai.Outputs
	Item func(wire.DaemonSession) (key, title string)
	// Group gives and calls the daemons of the group (group.Store).
	Group interface {
		server.Members
		Call(ctx context.Context, machine, method, path string, body, out any) error
	}
	Now func() time.Time
}

func NewSummaries(o SummaryOptions) *Summaries { return &Summaries{o} }

// Get gives the last summary of a session of this machine.
func (s *Summaries) Get(id string) (wire.SessionSummary, bool) {
	var out wire.SessionSummary
	_, ok := s.o.Out.Body(summaryKind, id, &out)
	return out, ok
}

// Make writes a new summary of a session of this machine and keeps it.
func (s *Summaries) Make(ctx context.Context, id string) (wire.SessionSummary, error) {
	var out wire.SessionSummary
	ses, text, err := s.read(ctx, id)
	if err != nil {
		return out, err
	}
	key, title := s.o.Item(ses)
	res, err := s.o.AI.Run(ctx, wire.AITask{Schema: 1, ID: "sessionSummary:" + id, Kind: "sessionSummary",
		Input: wire.AIInput{Text: text, Context: map[string]string{"key": key, "title": title}}})
	if err != nil {
		return out, err
	}
	raw, ok := ai.Object(res.Text)
	if !ok || json.Unmarshal(raw, &out) != nil || len(out.Done)+len(out.Files)+len(out.Decisions)+len(out.Questions) == 0 {
		return out, errors.New("The AI reply has no summary.")
	}
	for _, list := range []*[]string{&out.Done, &out.Files, &out.Decisions, &out.Questions} {
		if *list == nil {
			*list = []string{}
		}
	}
	out.At = s.o.Now().UTC().Truncate(time.Second)
	return out, s.o.Out.Put(summaryKind, id, fmt.Sprintf("%x", sha256.Sum256([]byte(text))), out, summaryKept)
}

// About answers a question about a session of this machine. It keeps nothing.
func (s *Summaries) About(ctx context.Context, id, question string) (string, error) {
	if strings.TrimSpace(question) == "" {
		return "", action.NotAllowed("Give a question.")
	}
	_, text, err := s.read(ctx, id)
	if err != nil {
		return "", err
	}
	res, err := s.o.AI.Run(ctx, wire.AITask{Schema: 1, ID: "question:" + id, Kind: "question",
		Input: wire.AIInput{Text: text, Context: map[string]string{"question": question}}})
	return res.Text, err
}

var errNoSession = errors.New("no session")

// read gives a session and its text: the history, else the turns, else the screen.
func (s *Summaries) read(ctx context.Context, id string) (wire.DaemonSession, string, error) {
	ses, ok := s.o.Book.Get(id)
	if !ok {
		return ses, "", errNoSession
	}
	text, err := SessionText(ctx, s.o.History, ses)
	if err != nil || text == "" {
		text = s.turns(ctx, ses)
	}
	if text == "" {
		if lines, err := s.o.Screen(ctx, ses); err == nil {
			text = strings.TrimSpace(strings.Join(lines, "\n"))
		}
	}
	if text == "" {
		return ses, "", action.NotAllowed("The session has no text yet.")
	}
	// The end of a long session tells the most.
	return ses, strings.ToValidUTF8(text[max(0, len(text)-textLimit):], ""), nil
}

// SessionText gives the history of a session as the text of an AI task, or "" for a session with no turn.
func SessionText(ctx context.Context, history func(context.Context, wire.DaemonSession, wire.HistoryBudget) (wire.SessionDigest, error),
	s wire.DaemonSession) (string, error) {
	earlier, full, chars := 100, wire.DefaultFull, textLimit
	digest, err := history(ctx, s, wire.HistoryBudget{Earlier: &earlier, Full: &full, MaxChars: &chars})
	if err != nil {
		return "", err
	}
	return transcript(digest), nil
}

// transcript gives the first lines of a history and as many of the last lines as fit.
func transcript(d wire.SessionDigest) string {
	var parts []string
	for _, t := range d.Earlier {
		parts = append(parts, "user: "+t.Prompt, "assistant: "+t.Closing)
	}
	for _, t := range d.Last {
		parts = append(parts, "user: "+t.Prompt, "assistant: "+t.Text)
	}
	all := strings.Join(parts, "\n")
	if len(all) <= textLimit {
		return all
	}
	lines := strings.Split(all, "\n")
	head := strings.Join(lines[:min(3, len(lines))], "\n")
	head = head[:min(len(head), textLimit/4)]
	size, from := len(head)+40, len(lines)
	for from > 3 && size+len(lines[from-1])+1 <= textLimit {
		from--
		size += len(lines[from]) + 1
	}
	text := head + "\n[… earlier lines left out …]\n" + strings.Join(lines[from:], "\n")
	return strings.ToValidUTF8(text, "")
}

func (s *Summaries) turns(ctx context.Context, ses wire.DaemonSession) string {
	ctx, cancel := context.WithCancel(ctx) // ends the live turns
	defer cancel()
	src, err := s.o.Chats.Chat(ctx, ses)
	if err != nil {
		return ""
	}
	turns, _, err := src.Turns(ctx, 0)
	if err != nil {
		return ""
	}
	var lines []string
	for _, t := range turns {
		if t.Text != "" {
			lines = append(lines, string(t.Role)+": "+t.Text)
		}
	}
	return strings.Join(lines, "\n")
}

type aboutRequest struct {
	Question string `json:"question"`
}

type aboutReply struct {
	Answer string `json:"answer"`
}

// Routes gives the routes of this machine. With ?machine=, a call goes to that member.
func (s *Summaries) Routes() []server.Route {
	route := func(pattern string, next http.HandlerFunc) server.Route {
		return server.Route{Pattern: pattern, Access: server.Member, Handle: server.OnMember(s.o.Group, aiWait, next)}
	}
	return []server.Route{
		route("GET /v1/sessions/{id}/summary", s.serveGet),
		route("POST /v1/sessions/{id}/summary", s.serveMake),
		route("POST /v1/sessions/{id}/about", s.serveAbout),
	}
}

// serveGet answers null for a session with no summary.
func (s *Summaries) serveGet(w http.ResponseWriter, r *http.Request) {
	var out *wire.SessionSummary
	if got, ok := s.Get(r.PathValue("id")); ok {
		out = &got
	}
	server.WriteJSON(w, http.StatusOK, out)
}

func (s *Summaries) serveMake(w http.ResponseWriter, r *http.Request) {
	out, err := s.Make(r.Context(), r.PathValue("id"))
	s.reply(w, out, err)
}

func (s *Summaries) serveAbout(w http.ResponseWriter, r *http.Request) {
	var in aboutRequest
	if !server.Decode(w, r, maxBody, "", &in) {
		return
	}
	answer, err := s.About(r.Context(), r.PathValue("id"), in.Question)
	s.reply(w, aboutReply{answer}, err)
}

// reply writes out, or the text of err: for example the reason that no AI engine is ready.
func (s *Summaries) reply(w http.ResponseWriter, out any, err error) {
	switch {
	case errors.Is(err, errNoSession):
		server.WriteError(w, http.StatusNotFound, "No session with this id on "+s.o.Group.Self().Machine+".")
	case err != nil:
		server.WriteError(w, http.StatusConflict, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, out)
	}
}

// Actions gives the entries of the table. They run on the home, and call the machine of the session.
func (s *Summaries) Actions() []action.Spec {
	args := []action.Arg{
		{Name: "id", Type: action.String, Help: "The session id from session.list.", Required: true},
		{Name: "machine", Type: action.String, Help: "The machine of the session. Default: this machine."},
	}
	return []action.Spec{
		{ID: "session.summary", Title: "Session summary", Kind: action.Read, Command: "session summary", Run: s.summary, Args: args,
			Help: "Reads the last AI summary of a session: done, files, decisions and open questions."},
		{ID: "session.summarize", Title: "Summarize session", Kind: action.Change, Command: "session summary", Run: s.summarize,
			Args: args, Help: "Writes a new AI summary of a session, with the AI engine of its machine."},
		{ID: "session.about", Title: "Ask about session", Kind: action.Change, Command: "session about", Run: s.about,
			Args: append(args[:2:2], action.Arg{Name: "question", Type: action.String, Help: "The question.", Required: true}),
			Help: "Answers a question about a session from its transcript. The agent of the session gets no text."},
	}
}

type sessionArgs struct{ ID, Machine, Question string }

// args reads the args of a call. The default machine is this machine.
func (s *Summaries) args(c action.Call) (in sessionArgs, err error) {
	err = c.Decode(&in)
	if in.Machine == "" {
		in.Machine = s.o.Group.Self().Machine
	}
	return in, err
}

// call runs a route of the session on its machine.
func (s *Summaries) call(ctx context.Context, in sessionArgs, method, rest string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, aiWait)
	defer cancel()
	err := s.o.Group.Call(ctx, in.Machine, method, "/v1/sessions/"+url.PathEscape(in.ID)+rest, body, out)
	remote, ok := errors.AsType[*fleet.RemoteError](err)
	switch {
	case ok && remote.Text != "":
		return action.NotAllowed("%s", remote.Text)
	case ok && (remote.Code == http.StatusNotFound || remote.Code == http.StatusMethodNotAllowed):
		return fmt.Errorf("Update oversire on %s.", in.Machine)
	}
	return err
}

func (s *Summaries) summary(ctx context.Context, c action.Call) (action.Answer, error) {
	in, err := s.args(c)
	if err != nil {
		return action.Answer{}, err
	}
	var out *wire.SessionSummary
	if err := s.call(ctx, in, http.MethodGet, "/summary", nil, &out); err != nil {
		return action.Answer{}, err
	}
	if out == nil {
		return action.Answer{Summary: "The session has no summary."}, nil
	}
	return action.Answer{Summary: "The summary is ready.", Data: out}, nil
}

func (s *Summaries) summarize(ctx context.Context, c action.Call) (action.Answer, error) {
	in, err := s.args(c)
	if err != nil {
		return action.Answer{}, err
	}
	var out wire.SessionSummary
	if err := s.call(ctx, in, http.MethodPost, "/summary", nil, &out); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "The summary is ready.", Data: out}, nil
}

func (s *Summaries) about(ctx context.Context, c action.Call) (action.Answer, error) {
	in, err := s.args(c)
	if err != nil {
		return action.Answer{}, err
	}
	var out aboutReply
	if err := s.call(ctx, in, http.MethodPost, "/about", aboutRequest{in.Question}, &out); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: out.Answer, Data: out}, nil
}
