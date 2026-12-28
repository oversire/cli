package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os/exec"
	"testing"
	"time"

	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/server/servertest"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
)

// The daemon of the home "mbp" runs the commands through the action route, with no app.
func TestVendorAccountDaemonAnswers(t *testing.T) {
	o, out := testOptions(t, "tok\n")
	o.ErrOut = &bytes.Buffer{}
	c := cli.New(o)
	answers := providertest.NewAnswers()
	answers.On("GET", "https://bt.example.com/v1/me",
		providertest.Answer{Body: `{"member":{"uuid":"u","name":"Ada"},"token":{"scopes":["write"]}}`},
		providertest.Answer{Body: `{"member":{"uuid":"u","name":"Ada"},"token":{"scopes":["write"]}}`},
		providertest.Answer{Status: http.StatusUnauthorized})
	yes := func() bool { return true }
	_, db := usagetest.OpenCore(t, nil)
	accounts, err := vendors.NewAccounts(t.Context(), vendors.Options{
		Vault: secret.NewKeychain(proc.Local{}, "linux", vendors.Service, t.TempDir(), func(string) (string, error) { return "", exec.ErrNotFound }),
		DB:    db, Home: yes, Plan: func() vendors.Plan { return vendors.Plan{} }, Log: o.Log})
	if err != nil {
		t.Fatal(err)
	}
	book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: o.Log})
	env := provider.Env{HTTP: answers, Gates: vendors.NewGates(vendors.GatesOptions{}), Now: time.Now, Log: o.Log}
	book.Add(webserver.VendorAccountActions(vendors.NewDesk(vendors.DeskOptions{Accounts: accounts, Providers: providers(env, nil, nil),
		Rows: session.NewWriter(nil, nil, nil, "mbp", "", o.Log), Machine: "mbp", Now: time.Now, Log: o.Log,
		Forget:  func(context.Context, string) error { return nil },
		Dropped: func(context.Context, event.Actor, vendors.AccountID) error { return nil }}))...)
	servertest.Serve(t, o.Paths, o.Log, nil, book.Routes()...)
	for _, tc := range []struct {
		args []string
		want string // the output, or the error
		code int
	}{
		{[]string{"add", "bigtimer", "--server", "https://bt.example.com"}, "Account bigtimer:bt.example.com added. Connected as Ada.\n", 0},
		{[]string{"ls"}, `1 vendor account.
ACCOUNT                  PROVIDER  STATE  USER  PROJECTS  DETAIL
bigtimer:bt.example.com  bigtimer  ok     Ada   -         server=https://bt.example.com
`, 0},
		{[]string{"check", "bt.example.com"}, "Account bigtimer:bt.example.com is ok. Connected as Ada.\n", 0},
		{[]string{"check", "bt.example.com"}, "Account bt.example.com failed: The token is not valid.", 1},
		{[]string{"rm", "bt.example.com"}, "Account bigtimer:bt.example.com removed.\n", 0},
		{[]string{"rm", "bt.example.com"}, "OverSire has no account bt.example.com. Run oversire vendor account ls.", 1},
	} {
		out.Reset()
		err := c.Dispatch(context.Background(), append([]string{"vendor", "account"}, tc.args...))
		got, code := out.String(), 0
		if err != nil {
			got, code = err.Error(), -1
			if e, ok := errors.AsType[*cli.ExitError](err); ok {
				code = e.Code
			}
		}
		if got != tc.want || code != tc.code {
			t.Errorf("%v: exit %d %q", tc.args, code, got)
		}
	}
	err = pairedCLI(t, book.Routes()...).Dispatch(context.Background(), []string{"vendor", "account", "rm", "bt.example.com"})
	if e, ok := errors.AsType[*cli.ExitError](err); !ok || e.Code != 1 || err.Error() != "vendorAccount.remove runs only from a CLI on mbp." {
		t.Error(err)
	}
}
