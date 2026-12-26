package verify

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPostStatusUsesStdin(t *testing.T) {
	var exe string
	var args []string
	var stdin []byte
	gh := NewGH(func(_ context.Context, e string, a []string, in []byte) ([]byte, []byte, error) {
		exe, args, stdin = e, a, in
		return []byte("{}"), nil, nil
	})
	p := StatusPost{State: "success", Context: "oversire/verify/test", Description: "Local pass on mbp, 1m30s"}
	if err := gh.PostStatus(context.Background(), "o/r", "abc", p); err != nil {
		t.Fatal(err)
	}
	if exe != "gh" || !slices.Equal(args, []string{"api", "--method", "POST", "repos/o/r/statuses/abc", "--input", "-"}) {
		t.Fatalf("%s %v", exe, args)
	}
	var got StatusPost
	if err := json.Unmarshal(stdin, &got); err != nil || got != p {
		t.Fatalf("%s %v", stdin, err)
	}
	for _, a := range args {
		if strings.Contains(strings.ToLower(a), "token") || strings.Contains(a, "Local pass") {
			t.Fatalf("argv has %q", a)
		}
	}
}

func TestPostStatusError(t *testing.T) {
	gh := NewGH(func(context.Context, string, []string, []byte) ([]byte, []byte, error) {
		return nil, []byte("gh: not logged in\nRun gh auth login\n"), errors.New("exit status 1")
	})
	err := gh.PostStatus(context.Background(), "o/r", "abc", StatusPost{State: "success"})
	if err == nil || err.Error() != "gh: not logged in" {
		t.Fatalf("%v", err)
	}
}
