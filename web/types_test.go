package web

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write the TypeScript types of the wire contract")

const (
	schemaDir = "../contract/schema"
	wireDir   = "src/api/wire"
)

// TestWireTypes keeps one TypeScript file for each schema of the contract. The files are in git,
// so the npm build needs no Go.
func TestWireTypes(t *testing.T) {
	g := tsGen{docs: map[string]map[string]any{}}
	paths, err := filepath.Glob(schemaDir + "/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatal("no schema:", err)
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(p, err)
		}
		g.docs[filepath.Base(p)] = doc
	}
	want := map[string]string{}
	for file := range g.docs {
		text, err := g.file(file)
		if err != nil {
			t.Fatal(file, ": ", err)
		}
		if text != "" {
			want[strings.TrimSuffix(file, ".json")+".ts"] = text
		}
	}
	have, err := filepath.Glob(wireDir + "/*.ts")
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		for _, p := range have {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(wireDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, text := range want {
			if err := os.WriteFile(filepath.Join(wireDir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	const fix = `run "go test ./web -run TestWireTypes -update"`
	for _, p := range have {
		if _, ok := want[filepath.Base(p)]; !ok {
			t.Errorf("%s has no schema: %s", p, fix)
		}
	}
	for name, text := range want {
		b, err := os.ReadFile(filepath.Join(wireDir, name))
		// A Windows checkout can give CRLF line ends.
		if err != nil || strings.ReplaceAll(string(b), "\r\n", "\n") != text {
			t.Errorf("%s is stale: %s", name, fix)
		}
	}
}

var (
	// Each keyword of the contract. The types use only some of them: the others are checks of a value.
	keywords = []string{"$defs", "$id", "$ref", "$schema", "additionalProperties", "allOf", "anyOf", "const", "default",
		"description", "enum", "exclusiveMinimum", "format", "if", "items", "maxItems", "maxLength", "maxProperties",
		"maximum", "minItems", "minLength", "minProperties", "minimum", "not", "oneOf", "pattern", "properties",
		"propertyNames", "required", "then", "title", "type", "uniqueItems", "writeOnly", "x-oversire-schema"}
	// The keys at the root of a file that are data, not schema.
	dataKeys = []string{"actions", "domains", "kinds"}
	ident    = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
)

type tsGen struct {
	docs    map[string]map[string]any
	current string
	imports map[string]bool
}

func module(file string) string {
	words := strings.Split(strings.TrimSuffix(file, ".json"), "-")
	for i := 1; i < len(words); i++ {
		words[i] = strings.ToUpper(words[i][:1]) + words[i][1:]
	}
	return strings.Join(words, "")
}

func (g *tsGen) rootName(file string) string {
	if title, _ := g.docs[file]["title"].(string); ident.MatchString(title) {
		return title
	}
	m := module(file)
	return strings.ToUpper(m[:1]) + m[1:]
}

// isRoot tells if a file is a type itself, not only a list of $defs.
func isRoot(doc map[string]any) bool {
	return doc["type"] != nil || doc["oneOf"] != nil || doc["properties"] != nil
}

// isNamespace tells if a $defs entry only groups other schemas, as refs.json "subject" does.
func isNamespace(s map[string]any) bool {
	for k, v := range s {
		if _, ok := v.(map[string]any); !ok || slices.Contains(keywords, k) {
			return false
		}
	}
	return len(s) > 0
}

// file gives the TypeScript of one schema file. A file with no type gives "".
func (g *tsGen) file(file string) (string, error) {
	g.current, g.imports = file, map[string]bool{}
	doc := maps.Clone(g.docs[file])
	defs, _ := doc["$defs"].(map[string]any)
	for _, k := range dataKeys {
		delete(doc, k)
	}
	delete(doc, "$defs")
	var body strings.Builder
	emit := func(name string, s any) error {
		t, err := g.typ(s, file, "")
		if t == "" {
			t = "unknown"
		}
		fmt.Fprintf(&body, "\nexport type %s = %s\n", name, t)
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		if s, _ := defs[name].(map[string]any); isNamespace(s) {
			continue
		}
		if err := emit(name, defs[name]); err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
	}
	if isRoot(doc) {
		if err := emit(g.rootName(file), doc); err != nil {
			return "", err
		}
	} else if _, err := g.typ(doc, file, ""); err != nil {
		return "", err
	}
	if body.Len() == 0 {
		return "", nil
	}
	head := fmt.Sprintf("// Generated from contract/schema/%s by \"go test ./web -run TestWireTypes -update\". Do not edit.\n", file)
	for _, other := range slices.Sorted(maps.Keys(g.imports)) {
		head += fmt.Sprintf("import type * as %s from './%s'\n", module(other), strings.TrimSuffix(other, ".json"))
	}
	return head + body.String(), nil
}

// typ gives the type of a schema of file. "" is a schema that names no type.
func (g *tsGen) typ(node any, file, indent string) (string, error) {
	s, ok := node.(map[string]any)
	if !ok {
		return "", fmt.Errorf("not a schema: %v", node)
	}
	for k := range s {
		if !slices.Contains(keywords, k) {
			return "", fmt.Errorf("unknown keyword %q", k)
		}
	}
	var parts []string
	if ref, ok := s["$ref"].(string); ok {
		t, err := g.ref(ref, file, indent)
		if err != nil {
			return "", err
		}
		parts = append(parts, t)
	}
	base, err := g.base(s, file, indent)
	if err != nil {
		return "", err
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		members, _ := s[k].([]any)
		var union []string
		for _, m := range members {
			t, err := g.typ(m, file, indent)
			if err != nil {
				return "", err
			}
			if t != "" && !slices.Contains(union, t) {
				union = append(union, t)
			}
		}
		if len(union) > 0 {
			parts = append(parts, strings.Join(union, " | "))
		}
	}
	all, _ := s["allOf"].([]any)
	for _, m := range all {
		t, err := g.typ(m, file, indent)
		if err != nil {
			return "", err
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	// A bare object adds nothing to the types that it has.
	if base != "" && (base != "Record<string, unknown>" || len(parts) == 0) {
		parts = append([]string{base}, parts...)
	}
	if len(parts) > 1 {
		for i := range parts {
			parts[i] = group(parts[i])
		}
	}
	return strings.Join(parts, " & "), nil
}

// base gives the type of const, enum, type and properties.
func (g *tsGen) base(s map[string]any, file, indent string) (string, error) {
	literal := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	if v, ok := s["const"]; ok {
		return literal(v), nil
	}
	if values, ok := s["enum"].([]any); ok {
		out := make([]string, len(values))
		for i, v := range values {
			out[i] = literal(v)
		}
		return strings.Join(out, " | "), nil
	}
	var names []any
	switch t := s["type"].(type) {
	case string:
		names = []any{t}
	case []any:
		names = t
	case nil:
		if _, ok := s["properties"]; ok {
			names = []any{"object"}
		} else if _, ok := s["additionalProperties"].(map[string]any); ok {
			names = []any{"object"}
		}
	}
	var out []string
	for _, name := range names {
		switch name {
		case "string", "boolean", "null":
			out = append(out, name.(string))
		case "integer", "number":
			out = append(out, "number")
		case "array":
			item := "unknown"
			if s["items"] != nil {
				t, err := g.typ(s["items"], file, indent)
				if err != nil {
					return "", err
				}
				if t != "" {
					item = group(t)
				}
			}
			out = append(out, item+"[]")
		case "object":
			t, err := g.object(s, file, indent)
			if err != nil {
				return "", err
			}
			out = append(out, t)
		default:
			return "", fmt.Errorf("unknown type %v", name)
		}
	}
	return strings.Join(out, " | "), nil
}

func group(t string) string {
	if strings.Contains(t, " | ") || strings.Contains(t, " & ") {
		return "(" + t + ")"
	}
	return t
}

func (g *tsGen) object(s map[string]any, file, indent string) (string, error) {
	props, hasProps := s["properties"].(map[string]any)
	required, _ := s["required"].([]any)
	var fields strings.Builder
	for _, name := range slices.Sorted(maps.Keys(props)) {
		t, err := g.typ(props[name], file, indent+"  ")
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		if t == "" {
			t = "unknown"
		}
		key, mark := name, "?"
		if !ident.MatchString(key) {
			key = "'" + key + "'"
		}
		if slices.Contains(required, any(name)) {
			mark = ""
		}
		fmt.Fprintf(&fields, "\n%s  %s%s: %s", indent, key, mark, t)
	}
	var object string
	if fields.Len() > 0 {
		object = "{" + fields.String() + "\n" + indent + "}"
	}
	if extra, ok := s["additionalProperties"].(map[string]any); ok {
		t, err := g.typ(extra, file, indent)
		if err != nil {
			return "", err
		}
		if t == "" {
			t = "unknown"
		}
		record := "Record<string, " + t + ">"
		if object == "" {
			return record, nil
		}
		return object + " & " + record, nil
	}
	switch {
	case object != "":
		return object, nil
	case hasProps && s["additionalProperties"] == false:
		return "Record<string, never>", nil
	}
	return "Record<string, unknown>", nil
}

// ref gives the name of a $defs type or of a whole file. A ref into a schema gives its type inline.
func (g *tsGen) ref(ref, file, indent string) (string, error) {
	other, pointer, _ := strings.Cut(ref, "#")
	if other == "" {
		other = file
	}
	doc, ok := g.docs[other]
	if !ok {
		return "", fmt.Errorf("no file of the ref %s", ref)
	}
	var name string
	if pointer == "" {
		name = g.rootName(other)
	} else {
		steps := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
		var node any = doc
		for _, step := range steps {
			m, _ := node.(map[string]any)
			if node, ok = m[step]; !ok {
				return "", fmt.Errorf("no target of the ref %s", ref)
			}
		}
		if len(steps) != 2 || steps[0] != "$defs" {
			return g.typ(node, other, indent)
		}
		name = steps[1]
	}
	if other == g.current {
		return name, nil
	}
	g.imports[other] = true
	return module(other) + "." + name, nil
}
