package main

import (
	"context"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/notify/problems"
	webserver "github.com/oversire/cli/internal/server"
)

func TestProblemsCommand(t *testing.T) {
	c, out, _ := testCLI(t, "")
	appDaemon(t, c, webserver.ProblemRoutes(problems.NewSet(problems.Alerts("mbp", func() string { return "No answer." })))...)
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.dispatch(context.Background(), append([]string{"problems"}, args...)); err != nil {
			t.Fatal(args, err)
		}
		return out.String()
	}
	if s := run(); !strings.Contains(s, "cloud.alerts") || !strings.Contains(s, "No answer.") {
		t.Fatal(s)
	}
	if s := run("dismiss", "cloud.alerts"); s != "cloud.alerts is hidden.\n" {
		t.Fatal(s)
	}
	if s := run(); s != "No problem.\n" {
		t.Fatal(s)
	}
	if err := c.dispatch(context.Background(), []string{"problems", "dismiss", "cloud.alerts"}); err == nil || err.Error() != "No problem has this id." {
		t.Fatal(err)
	}
	if err := c.dispatch(context.Background(), []string{"problems", "dismiss"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func init() {
	coverRoute("GET /v1/problems", "problems")
	coverRoute("POST /v1/problems/{id}/dismiss", "problems dismiss")
}
