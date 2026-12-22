package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

// feedbackBatches are the answers of the daemon: one queued batch and one that a waiter got.
const (
	feedbackBatch  = `{"batch":"b7","artifact":"onboarding-flow-7k2q","name":"onboarding-flow","version":4,"count":1,"message":"Feedback b7 on artifact onboarding-flow-7k2q, v4 (1 comment, from fritz).\nc9 block board desktop step list\nAdd a step for the login.\nCrops: oversire artifact feedback show b7 --crops\nAnswer: oversire artifact comment reply <c> \"<text>\" [--addressed v5]","delivery":{"state":"queued","label":"Waiting: no linked session"}}`
	feedbackWaited = `{"batch":"b2","artifact":"onboarding-flow-7k2q","name":"onboarding-flow","version":4,"count":1,"message":"Feedback b2 on artifact onboarding-flow-7k2q, v4 (1 comment, from fritz).","delivery":{"state":"delivered","path":"wait","label":"Given to the waiting session"}}`
	feedbackNone   = `{"batches":[]}`
	// feedbackMessage is the message of b7 as the command prints it.
	feedbackMessage = "Feedback b7 on artifact onboarding-flow-7k2q, v4 (1 comment, from fritz).\nc9 block board desktop step list\nAdd a step for the login.\n" +
		"Crops: oversire artifact feedback show b7 --crops\nAnswer: oversire artifact comment reply <c> \"<text>\" [--addressed v5]"
)

// feedbackDaemon serves the feedback routes. Each status of waits is the answer of one call of the wait route in
// turn: 200 is an empty page and 0 drops the connection. Then each call answers one batch, or none with empty. The
// read routes answer both batches, and 404 for b9. Each call goes to calls as "METHOD path?query body".
func feedbackDaemon(t *testing.T, c *cli, calls *[]string, empty bool, waits ...int) {
	t.Helper()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*calls = append(*calls, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		switch {
		case strings.HasSuffix(r.URL.Path, "/feedback/wait"):
			if len(waits) > 0 {
				status := waits[0]
				waits = waits[1:]
				if status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"busy"}`))
				return
			}
			if empty {
				_, _ = w.Write([]byte(feedbackNone))
				return
			}
			_, _ = w.Write([]byte(`{"batches":[` + feedbackBatch + `]}`))
		case r.URL.Path == "/v1/artifact-feedback/b9":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"No batch b9."}`))
		case r.URL.Path == "/v1/artifact-feedback":
			_, _ = w.Write([]byte(`{"batches":[` + feedbackBatch + `,` + feedbackWaited + `]}`))
		default:
			_, _ = w.Write([]byte(`{"batches":[` + feedbackBatch + `]}`))
		}
	}))
}

// TestArtifactFeedbackWait: wait posts the session of the caller and max 25s until a batch comes, then prints its
// message. An empty page, or a daemon that does not answer, gets another call. At the timeout it prints a line and
// exits 5. A refusal of the daemon keeps its exit code. A bad timeout or a missing artifact is exit 2 with no call.
func TestArtifactFeedbackWait(t *testing.T) {
	old := waitFloor
	waitFloor = 5 * time.Millisecond
	t.Cleanup(func() { waitFloor = old })
	for _, tc := range []struct {
		name  string
		env   map[string]string
		args  []string
		waits []int
		empty bool
		want  string // the output
		body  string // the body of the first call
		calls int
		exit  int
	}{
		{"a batch", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, []string{"flow"}, nil, false, feedbackMessage,
			`{"session":"s1","harness":"claude","max":"25s"}`, 1, 0},
		{"an empty page, then a batch", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, []string{"flow"}, []int{200}, false, feedbackMessage,
			`{"session":"s1","harness":"claude","max":"25s"}`, 2, 0},
		{"an OpenCode session", map[string]string{"OPENCODE_SESSION_ID": "ses_1"}, []string{"flow"}, nil, false, feedbackMessage,
			`{"session":"ses_1","harness":"opencode","max":"25s"}`, 1, 0},
		{"--session", nil, []string{"flow", "--session", "cli:s2"}, nil, false, feedbackMessage, `{"session":"cli:s2","max":"25s"}`, 1, 0},
		{"no daemon, then a batch", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, []string{"flow"}, []int{0}, false, feedbackMessage,
			`{"session":"s1","harness":"claude","max":"25s"}`, 2, 0},
		{"the timeout", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, []string{"flow", "--timeout", "50ms"}, nil, true,
			"No feedback on flow in 50ms.\n", `{"session":"s1","harness":"claude","max":"50ms"}`, 1, 5},
		{"a refusal of the daemon", nil, []string{"flow"}, []int{400}, false, "", `{"max":"25s"}`, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, "")
			c.errOut = &bytes.Buffer{}
			agentEnv(c, tc.env)
			var calls []string
			feedbackDaemon(t, c, &calls, tc.empty, tc.waits...)
			err := c.artifact(context.Background(), append([]string{"feedback", "wait"}, tc.args...))
			code := exitCode(err)
			if err == nil {
				code = 0
			}
			if code != tc.exit || !strings.HasPrefix(out.String(), tc.want) || len(calls) < tc.calls ||
				!strings.HasPrefix(calls[0], "POST /v1/artifacts/flow/feedback/wait "+tc.body) {
				t.Fatalf("exit %d err %v out %q calls %q", code, err, out.String(), calls)
			}
		})
	}
	// --json prints the page of the answer.
	c, out, _ := testCLI(t, "")
	var calls []string
	feedbackDaemon(t, c, &calls, false)
	if err := c.artifact(context.Background(), []string{"feedback", "wait", "flow", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page wire.ArtifactFeedbackPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Batches) != 1 || page.Batches[0].Batch != "b7" {
		t.Fatalf("%v %s", err, out.String())
	}
	// A bad timeout, or no artifact, is a usage error with no call.
	for _, args := range [][]string{{"wait"}, {"wait", "flow", "--timeout", "25h"}, {"wait", "flow", "--timeout", "0"}, {"wait", "flow", "--timeout", "x"},
		{"wait", "a", "b"}, {"feedback"}, {"feedback", "nope"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		if err := c.artifact(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v gave %v", args, err)
		}
	}
}

// TestArtifactFeedbackShow: show prints the message of one batch, or of each open batch with a blank line between two.
// --crops sends crops=1 and says that the daemon makes no crops. --json prints the page. The error of the daemon
// keeps its message. A batch with --open, or neither of them, is exit 2 with no call.
func TestArtifactFeedbackShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var calls []string
	feedbackDaemon(t, c, &calls, false)
	for _, tc := range []struct {
		args []string
		want string
		call string
	}{
		{[]string{"b7"}, feedbackMessage + "\n", "GET /v1/artifact-feedback/b7 "},
		{[]string{"b7", "--crops"}, feedbackMessage + "\nNo crops: this daemon makes no crops yet.\n", "GET /v1/artifact-feedback/b7?crops=1 "},
		{[]string{"--open"}, feedbackMessage + "\n\nFeedback b2 on artifact onboarding-flow-7k2q, v4 (1 comment, from fritz).\n", "GET /v1/artifact-feedback?open=1 "},
	} {
		out.Reset()
		calls = nil
		if err := c.artifact(context.Background(), append([]string{"feedback", "show"}, tc.args...)); err != nil || out.String() != tc.want || len(calls) != 1 || calls[0] != tc.call {
			t.Errorf("%v: %v out %q calls %q", tc.args, err, out.String(), calls)
		}
	}
	out.Reset()
	if err := c.artifact(context.Background(), []string{"feedback", "show", "--open", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page wire.ArtifactFeedbackPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Batches) != 2 {
		t.Fatalf("%v %s", err, out.String())
	}
	if err := c.artifact(context.Background(), []string{"feedback", "show", "b9"}); err == nil || err.Error() != "No batch b9." || exitCode(err) != -1 {
		t.Fatalf("an unknown batch gave %v", err)
	}
	c, out, _ = testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(feedbackNone)) }))
	if err := c.artifact(context.Background(), []string{"feedback", "show", "--open"}); err != nil || out.String() != "No open feedback.\n" {
		t.Fatalf("%v %q", err, out.String())
	}
	for _, args := range [][]string{{"show"}, {"show", "b7", "--open"}, {"show", "x", "y"}} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		if err := c.artifact(context.Background(), append([]string{"feedback"}, args...)); exitCode(err) != 2 {
			t.Errorf("%v gave %v", args, err)
		}
	}
}
