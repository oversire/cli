package artifact

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeRunner is the runner of the trebi CLI in a test: each call takes the next answer.
type fakeRunner struct {
	mu     sync.Mutex
	calls  [][]string
	out    []string
	stderr []string
	errs   []error
}

func (r *fakeRunner) Run(_ context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]string{exe}, args...))
	i := len(r.calls) - 1
	var out, stderr []byte
	var err error
	if i < len(r.out) {
		out = []byte(r.out[i])
	}
	if i < len(r.stderr) {
		stderr = []byte(r.stderr[i])
	}
	if i < len(r.errs) {
		err = r.errs[i]
	}
	return out, stderr, err
}

func trebiLook(ok bool) func(string) (string, error) {
	if ok {
		return func(string) (string, error) { return "/bin/trebi", nil }
	}
	return func(string) (string, error) { return "", errors.New("not found") }
}

const trebiSave = `{"artifact":{"id":"acme-142-ui-preview"},"version":{"n":3}}`

func TestTrebiPutArgs(t *testing.T) {
	r := &fakeRunner{out: []string{trebiSave, `{"url":"https://trebi.test/a/x","host_url":"https://trebi.test/h/x"}`}}
	tr := NewTrebi(r, trebiLook(true))
	if _, err := tr.Put(context.Background(), "acme-142-ui-preview", "/d", 0, "ACME-142 v3"); err != nil {
		t.Fatal(err)
	}
	want := []string{"trebi", "artifact", "put", "acme-142-ui-preview", "--dir", "/d", "--mode", "replace", "--owner", "agent:oversire", "--note", "ACME-142 v3", "--json"}
	if !slices.Equal(r.calls[0], want) {
		t.Fatalf("put %v", r.calls[0])
	}
	if want := []string{"trebi", "artifact", "link", "acme-142-ui-preview", "--json"}; !slices.Equal(r.calls[1], want) {
		t.Fatalf("link %v", r.calls[1])
	}
	// A later put starts from the last Trebi version and keeps the owner.
	r.calls = nil
	r.out = []string{`{"artifact":{"id":"acme-142-ui-preview"},"version":{"n":4}}`, `{"url":"https://trebi.test/a/x","host_url":"https://trebi.test/h/x"}`}
	if _, err := tr.Put(context.Background(), "acme-142-ui-preview", "/d", 2, "ACME-142 v4"); err != nil {
		t.Fatal(err)
	}
	want = []string{"trebi", "artifact", "put", "acme-142-ui-preview", "--dir", "/d", "--mode", "replace", "--base", "2", "--note", "ACME-142 v4", "--json"}
	if !slices.Equal(r.calls[0], want) {
		t.Fatalf("put with a base %v", r.calls[0])
	}
}

func TestTrebiPutParsesAnswer(t *testing.T) {
	r := &fakeRunner{out: []string{trebiSave, `{"url":"https://trebi.test/a/x","host_url":"https://trebi.test/h/x"}`}}
	put, err := NewTrebi(r, trebiLook(true)).Put(context.Background(), "acme-142-ui-preview", "/d", 0, "n")
	if err != nil {
		t.Fatal(err)
	}
	if put.ID != "acme-142-ui-preview" || put.Version != 3 || put.URL != "https://trebi.test/a/x" || put.HostURL != "https://trebi.test/h/x" {
		t.Fatalf("put %+v", put)
	}
	// An empty url takes host_url.
	r = &fakeRunner{out: []string{trebiSave, `{"url":"","host_url":"https://trebi.test/h/y"}`}}
	put, err = NewTrebi(r, trebiLook(true)).Put(context.Background(), "acme-142-ui-preview", "/d", 0, "n")
	if err != nil || put.URL != "https://trebi.test/h/y" || put.HostURL != "https://trebi.test/h/y" {
		t.Fatalf("put %+v %v", put, err)
	}
	// Both empty is not an answer.
	r = &fakeRunner{out: []string{trebiSave, `{"url":"","host_url":""}`}}
	if _, err := NewTrebi(r, trebiLook(true)).Put(context.Background(), "acme-142-ui-preview", "/d", 0, "n"); err == nil || !strings.HasPrefix(err.Error(), "The trebi answer is not valid") {
		t.Fatalf("err %v", err)
	}
}

func TestTrebiNotInstalled(t *testing.T) {
	r := &fakeRunner{}
	if _, err := NewTrebi(r, trebiLook(false)).Put(context.Background(), "acme-142-ui-preview", "/d", 0, "n"); err == nil || err.Error() != "The trebi CLI is not installed." {
		t.Fatalf("err %v", err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("calls %v", r.calls)
	}
}
