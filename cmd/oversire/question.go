package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/wire"
)

const questionUsage = `usage:
  oversire question ls [--all] [--json]
  oversire question show <id> [--machine M] [--json]
  oversire question answer <id> ("<text>" | --choice LABEL...) [--item I] [--note N] [--app] [--json]
  oversire question answer <id> ("<text>" | --choice LABEL...) --machine M --item I [--note N] [--json]
  oversire question dismiss <id>
  oversire question hold <id> [--machine M] [--json]
ls shows the open questions of the daemon on this machine. --all asks all machines of the group and adds the
answered questions.
show prints the answer that the user gave to a question in the terminal.
answer takes a text or one or more --choice labels for the one item of the question. A text that is an option label
picks that option. --item names the item when the question has more than one item. --app finds the machine of the
question, so it also answers a question of another machine. --machine M answers a question on machine M of the group and needs --item. Add --harness H and --session ID to name the agent that runs the command.
dismiss hides an open question in OverSire. The agent still waits.
hold stops Keep going for this one question. The question waits for you.
The dismiss command and the --all and --app flags need the home daemon, not the app.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

func questionUsageErr(err error) error {
	if err == nil {
		return &exitError{2, errors.New(questionUsage)}
	}
	return &exitError{2, fmt.Errorf("%w\n%s", err, questionUsage)}
}

// question runs `oversire question <ls|show|answer|dismiss>`.
func (c *cli) question(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(questionUsage)}
	}
	switch args[0] {
	case "ls":
		return c.questionLs(ctx, args[1:])
	case "show":
		return c.questionShow(ctx, args[1:])
	case "answer":
		return c.questionAnswer(ctx, args[1:])
	case "dismiss":
		return c.questionDismiss(ctx, args[1:])
	case "hold":
		return c.questionHold(ctx, args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown question command %q\n%s", args[0], questionUsage)}
}

// machineQuery passes a call to another machine of the group. The daemon takes its own name as no machine.
func machineQuery(machine string) string {
	if machine == "" {
		return ""
	}
	return "?" + url.Values{"machine": {machine}}.Encode()
}

// questionText is the first line of the first item of a question.
func questionText(q wire.DaemonQuestion) string {
	if len(q.Items) == 0 {
		return ""
	}
	return oneLineText(q.Items[0].Text)
}

func (c *cli) questionLs(ctx context.Context, args []string) error {
	f := c.newAppFlags("question ls")
	all := f.fs.Bool("all", false, "all machines, also the answered questions")
	pos, err := f.parse(args)
	if err != nil {
		return questionUsageErr(err)
	}
	if len(pos) > 0 {
		return questionUsageErr(nil)
	}
	if *all {
		return c.runAction(ctx, f, "question.list", map[string]any{"all": true}, c.printQuestionRows)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	var page wire.DaemonQuestionsPage
	if err := s.call(ctx, http.MethodGet, "/v1/questions", nil, &page); err != nil {
		return err
	}
	if *f.json {
		return c.printJSON(page)
	}
	if len(page.Questions) == 0 {
		fmt.Fprintln(c.out, "No open questions.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSESSION\tHARNESS\tVIA\tANSWER HERE\tASKED\tQUESTION")
	for _, q := range page.Questions {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%t\t%s\t%s\n", q.ID, q.Session, q.Harness, q.Via, q.Answerable, q.AskedAt.Local().Format(time.DateTime), questionText(wire.DaemonQuestion(q)))
	}
	return tw.Flush()
}

// printQuestionRows prints the questions of the app action question.list.
func (c *cli) printQuestionRows(data json.RawMessage) error {
	var d struct {
		Questions []struct {
			ID, Key, State, Via string
			Answerable          bool
			AskedAt             time.Time
			Items               []struct{ Text string }
		}
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(d.Questions) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tITEM\tSTATE\tVIA\tANSWER HERE\tASKED\tQUESTION")
	for _, q := range d.Questions {
		text := ""
		if len(q.Items) > 0 {
			text = oneLineText(q.Items[0].Text)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%t\t%s\t%s\n", q.ID, dash(q.Key), q.State, q.Via, q.Answerable, q.AskedAt.Local().Format(time.DateTime), text)
	}
	return tw.Flush()
}

func (c *cli) questionShow(ctx context.Context, args []string) error {
	fs := sessionFlags("show")
	asJSON := fs.Bool("json", false, "print the raw answer as JSON")
	machine := fs.String("machine", "", "the machine of the question; the default is this machine")
	pos, err := workerParse(fs, args)
	if err != nil {
		return questionUsageErr(err)
	}
	if len(pos) != 1 {
		return questionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	var got struct {
		Answer *wire.QuestionAnswer `json:"answer"`
	}
	if err := s.call(ctx, http.MethodGet, "/v1/questions/"+url.PathEscape(pos[0])+"/given"+machineQuery(*machine), nil, &got); err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(got)
	}
	if got.Answer == nil {
		fmt.Fprintln(c.out, "No answer is given yet.")
		return nil
	}
	for _, it := range got.Answer.Items {
		fmt.Fprintf(c.out, "%s: %s\n", it.ID, strings.Join(append(slices.Clone(it.Choices), it.Other), ", "))
	}
	if got.Answer.Note != "" {
		fmt.Fprintf(c.out, "Note: %s\n", got.Answer.Note)
	}
	return nil
}

func (c *cli) questionAnswer(ctx context.Context, args []string) error {
	f := c.newAppFlags("question answer")
	item := f.fs.String("item", "", "the id of the item to answer; needed when the question has more than one item")
	note := f.fs.String("note", "", "a note for the agent")
	viaApp := f.fs.Bool("app", false, "answer through the app, also for a question of another machine")
	machine := f.fs.String("machine", "", "answer a question on this machine of the group; needs --item")
	var choices stringList
	f.fs.Var(&choices, "choice", "an option label of the item; repeat it for more")
	pos, err := f.parse(args)
	if err != nil {
		return questionUsageErr(err)
	}
	text := ""
	if len(pos) == 2 {
		text = pos[1]
	}
	if len(pos) < 1 || len(pos) > 2 || (strings.TrimSpace(text) == "") == (len(choices) == 0) {
		return questionUsageErr(errors.New("give the id and an answer: a text or a --choice"))
	}
	id := pos[0]
	if *machine != "" {
		var v any = text
		if len(choices) > 0 {
			v = []string(choices)
		}
		return c.questionAnswerRemote(ctx, f, *machine, id, *item, v, *note)
	}
	if *viaApp {
		a := map[string]any{"id": id}
		var v any = text
		if len(choices) > 0 {
			v = []string(choices)
		}
		if *item != "" {
			a["answers"] = map[string]any{*item: v}
		} else {
			a["answer"] = v
		}
		if *note != "" {
			a["note"] = *note
		}
		return c.runAction(ctx, f, "question.answer", a, nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	var page wire.DaemonQuestionsPage
	if err := s.call(ctx, http.MethodGet, "/v1/questions", nil, &page); err != nil {
		return err
	}
	i := slices.IndexFunc(page.Questions, func(q wire.DaemonQuestion) bool { return q.ID == id })
	if i < 0 {
		return fmt.Errorf("There is no open question %s on this machine. Use --app for a question of another machine.", id)
	}
	q := page.Questions[i]
	var it *wire.DaemonQuestionItem
	for j := range q.Items {
		if (*item == "" && len(q.Items) == 1) || q.Items[j].ID == *item {
			it = &q.Items[j]
		}
	}
	if it == nil {
		ids := make([]string, len(q.Items))
		for j, x := range q.Items {
			ids[j] = x.ID
		}
		return questionUsageErr(fmt.Errorf("the question has the items %s: give one with --item", strings.Join(ids, ", ")))
	}
	ans := wire.QuestionAnswerItem{ID: it.ID, Choices: []string(choices), Other: text}
	if ans.Choices == nil {
		ans.Choices = []string{}
	}
	if text != "" && slices.ContainsFunc(it.Options, func(o wire.QuestionOption) bool { return o.Label == text }) {
		ans.Choices, ans.Other = []string{text}, ""
	}
	var res wire.DaemonAnswerResult
	err = s.call(ctx, http.MethodPost, "/v1/questions/"+url.PathEscape(id)+"/answer",
		wire.QuestionAnswer{ID: id, Items: []wire.QuestionAnswerItem{ans}, Note: *note}, &res)
	if err != nil {
		return err
	}
	if *f.json {
		return c.printJSON(res)
	}
	switch res.Result {
	case wire.AnswerSent:
		fmt.Fprintln(c.out, "The answer is sent.")
	case wire.AnswerAlreadyAnswered:
		fmt.Fprintln(c.out, "Another client answered this question already.")
	case wire.AnswerGone:
		fmt.Fprintln(c.out, "The question is gone. The agent does not wait for it.")
	default:
		return fmt.Errorf("%s: %s", res.Code, res.Message)
	}
	return nil
}

func (c *cli) questionDismiss(ctx context.Context, args []string) error {
	f := c.newAppFlags("question dismiss")
	pos, err := f.parse(args)
	if err != nil {
		return questionUsageErr(err)
	}
	if len(pos) != 1 {
		return questionUsageErr(nil)
	}
	return c.runAction(ctx, f, "question.dismiss", map[string]any{"id": pos[0]}, nil)
}

// questionHold stops Keep going for one question.
func (c *cli) questionHold(ctx context.Context, args []string) error {
	fs := sessionFlags("hold")
	asJSON := fs.Bool("json", false, "print the raw plan as JSON")
	machine := fs.String("machine", "", "the machine of the question; the default is this machine")
	pos, err := workerParse(fs, args)
	if err != nil {
		return questionUsageErr(err)
	}
	if len(pos) != 1 {
		return questionUsageErr(nil)
	}
	s, err := c.sessionClient()
	if err != nil {
		return err
	}
	var plan wire.KeepGoingPlan
	if err := s.call(ctx, http.MethodPost, "/v1/questions/"+url.PathEscape(pos[0])+"/hold"+machineQuery(*machine), struct{}{}, &plan); err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(plan)
	}
	fmt.Fprintln(c.out, "Keep going stops for this question. It waits for you.")
	return nil
}

// questionHelp is the part of the main usage text for question.
const questionHelp = `  oversire question ls [--all] [--json]                list the open agent questions (--all: all machines, also the answered ones)
  oversire question show <id> [--machine M] [--json]   show the answer that was given to a question
  oversire question answer <id> ("<text>" | --choice LABEL...) [--item I] [--note N] [--app] [--json]
                                                       answer an open question of an agent
  oversire question answer <id> ("<text>" | --choice LABEL...) --machine M --item I [--note N]
                                                       answer a question on another machine of the group
  oversire question dismiss <id>                       hide an open question in OverSire (the agent still waits)
  oversire question hold <id> [--machine M] [--json]   stop Keep going for one question (it waits for you)
`

func init() {
	addFamily(family{name: "question", order: 305, usage: questionHelp, run: (*cli).question})
}
