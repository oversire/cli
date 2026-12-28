package code_test

import (
	"encoding/json"
	"testing"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestActionFixtures(t *testing.T) {
	contracttest.RoundTrip[code.ChangeAction](t, "change-action")

	// The bodies that the schema needs.
	for name, c := range map[string]struct {
		v    code.ChangeAction
		want string
	}{
		"empty comment":        {code.ChangeAction{Type: code.ChangeComment}, `{"type":"comment","body":""}`},
		"empty change request": {code.ChangeAction{Type: code.ChangeRequestChanges}, `{"type":"request-changes","body":""}`},
		"approve with no body": {code.ChangeAction{Type: code.ChangeApprove}, `{"type":"approve"}`},
	} {
		got, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		contracttest.SameJSON(t, name, []byte(c.want), got)
	}
}
