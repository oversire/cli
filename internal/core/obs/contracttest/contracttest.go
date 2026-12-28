// Package contracttest checks a type against its fixtures of contract/fixtures. It is below core/obs, so that the
// tests of each package can import it.
package contracttest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Fixtures gives each fixture of one kind by its file name.
func Fixtures(t testing.TB, kind string) map[string][]byte {
	t.Helper()
	root, err := os.Getwd()
	for err == nil {
		if _, miss := os.Stat(filepath.Join(root, "go.mod")); miss == nil || root == filepath.Dir(root) {
			break
		}
		root = filepath.Dir(root)
	}
	paths, globErr := filepath.Glob(filepath.Join(root, "contract", "fixtures", kind, "*.json"))
	if err != nil || globErr != nil || len(paths) == 0 {
		t.Fatalf("no fixtures for %s: %v %v", kind, err, globErr)
	}
	out := map[string][]byte{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(p)] = b
	}
	return out
}

// SameJSON fails when want and got are not the same JSON value.
func SameJSON(t testing.TB, name string, want, got []byte) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(want, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("%s: round trip differs\nwant %s\ngot  %s", name, want, got)
	}
}

// RoundTrip decodes each fixture of one kind into a T, with no unknown field, and encodes it to the same JSON.
func RoundTrip[T any](t testing.TB, kind string) {
	t.Helper()
	for name, data := range Fixtures(t, kind) {
		var v T
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if err := d.Decode(&v); err != nil || d.More() {
			t.Fatalf("%s/%s: %v", kind, name, err)
		}
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		SameJSON(t, kind+"/"+name, data, out)
	}
}
