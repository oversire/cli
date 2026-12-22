package shellcmd

import (
	"reflect"
	"testing"
)

func texts(w []Word) []string {
	var out []string
	for _, x := range w {
		out = append(out, x.Text)
	}
	return out
}

func TestProgramSkipsWrappers(t *testing.T) {
	cases := []struct {
		in      string
		want    []string
		escaped bool
	}{
		{"env FOO=1 time go test", []string{"go", "test"}, false},
		{"FOO=1 nohup -p go test", []string{"go", "test"}, false},
		{"if go test", []string{"go", "test"}, false},
		{"OVERSIRE_VERIFY=off go test", nil, true},
		{"env OVERSIRE_VERIFY=off go test", nil, true},
		{"FOO=1", nil, false},
	}
	for _, c := range cases {
		cmds, ok := Split(c.in)
		if !ok || len(cmds) != 1 {
			t.Fatalf("%q: split %v %v", c.in, cmds, ok)
		}
		prog, esc := Program(cmds[0], "OVERSIRE_VERIFY=off")
		if esc != c.escaped || !reflect.DeepEqual(texts(prog), c.want) {
			t.Errorf("%q: got %v %v, want %v %v", c.in, texts(prog), esc, c.want, c.escaped)
		}
	}
}

func TestSplitAndQuote(t *testing.T) {
	cmds, ok := Split("cd x && go test ./... 2>&1 | tail -20")
	if !ok || len(cmds) != 3 {
		t.Fatalf("got %v %v", cmds, ok)
	}
	if got := texts(WithoutRedirects(cmds[1])); !reflect.DeepEqual(got, []string{"go", "test", "./..."}) {
		t.Errorf("redirect kept: %v", got)
	}
	if _, ok := Split("go test 'a"); ok {
		t.Error("open quote parsed")
	}
	if Quote("a b") != "'a b'" || Quote("a/b") != "a/b" {
		t.Error("quote")
	}
}

func TestListOperators(t *testing.T) {
	for in, want := range map[string][]string{
		"a | b || c && d & e; f\ng": {"|", "||", "&&", "&", ";", "\n", ""},
		"a |& b 2>&1 &> f":          {"|", ""},
		"(a; b) | c":                {";", "|", ""},
		"a $(b) | c":                {"(", "|", ""},
		"a `b` && c":                {"(", "&&", ""},
		"(a)":                       {")"},
	} {
		cmds, ok := List(in)
		var got []string
		for _, c := range cmds {
			got = append(got, c.End)
		}
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
