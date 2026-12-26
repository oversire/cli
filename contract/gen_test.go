package contract_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The Go types are the source of each schema file. Only event-kinds.json is by hand: it is a catalog, not types.
//
//	//contract:file <file> <x-oversire-schema> <title>   the head of a file; the comment is its description
//	//contract:<file> [Name] [rule...]                   the type is the definition Name (default: its own name).
//	                                                     Name "root" is the type of the file itself, also in ref=file.root. Name a/b is
//	                                                     the member b of the namespace a.
//	//contract:union <folder> Type...                    one of these messages; Type() gives the "type" field
//	//contract:raw <JSON>                                oneOf, anyOf, allOf, not or more properties; the lines join
//	//contract:doc <file> <Name> <text>                  the description of one definition of a type with more claims
//	contract:"rule..."                                   the struct tag with the rules of a field
//
// The description of a type or of a field is its doc comment. A line that starts with "Go-only:" ends it. The lines
// join with a space, and \n gives a line break.
// A rule is a schema keyword as key=value (enum=a|b, type=a|b), ref=[file.]Name, uniqueItems, writeOnly,
// optional (not required), oneOfNull and anyOfNull (or null), or open (takes unknown fields, or unknown values of
// a string type). "-" leaves a field out of the schema, and as=<folder>.<Type> gives the schema of an other Go type
// for a raw JSON value. A ~ in an enum value is a space. items.<rule>, values.<rule> and keys.<rule> are for the elements of an array, and for the values
// and the keys of a map.
//
// Some rules are only for a definition:
//
//	a,b:rule        the fields a and b of this definition have the rule in place of their tag; * is the name, and
//	                nodoc removes the description
//	raw             the raw directive is the whole definition, not the Go type
//	emptyRequired   keeps "required": [] when no field is required
//	query           a URL query with no json tags: each name is the field name with a lower first letter

var update = flag.Bool("update", false, "write the schema files that Go types make")

const fix = `run "go test ./contract -run TestSchemas -update"`

func TestSchemas(t *testing.T) {
	g := &gen{types: map[string]*decl{}, enums: map[string][]any{}, messages: map[string]string{}, heads: map[string]*head{}}
	for _, dir := range []string{"internal", "contract", "wire", "cmd"} {
		if err := g.read(dir); err != nil {
			t.Fatal(err)
		}
	}
	files, err := g.files()
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join("schema", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if name := strings.TrimSuffix(filepath.Base(p), ".json"); files[name] == nil && name != "event-kinds" {
			t.Errorf("%s has no head: add //contract:file %s to files.go and claim its definitions", p, name)
		}
	}
	for file, want := range files {
		p := filepath.Join("schema", file+".json")
		have, err := os.ReadFile(p)
		// A Windows checkout can give CRLF line ends.
		if err == nil && bytes.Equal(bytes.ReplaceAll(have, []byte("\r\n"), []byte("\n")), want) {
			continue
		}
		if !*update {
			t.Errorf("%s does not agree with the Go types: %s", p, fix)
		} else if err := os.WriteFile(p, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type gen struct {
	types    map[string]*decl  // folder.Name
	enums    map[string][]any  // folder.Name: the values of the typed constants
	messages map[string]string // folder.Name: the result of the method Type()
	heads    map[string]*head
	file     string // the file in work
	query    bool   // the definition in work is a URL query
	date     bool   // the file in work refers to Date
}

type head struct {
	Schema      string         `json:"$schema"`
	ID          string         `json:"$id"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Version     int            `json:"x-oversire-schema"`
	Type        any            `json:"type,omitempty"`
	Properties  any            `json:"properties,omitempty"`
	Required    any            `json:"required,omitempty"`
	Additional  any            `json:"additionalProperties,omitempty"`
	Defs        map[string]any `json:"$defs"`
	claims      map[string]*decl
}

type decl struct {
	key        string // folder.Name
	dir        string
	spec       *ast.TypeSpec
	imports    map[string]string // package name to folder
	doc        string
	directives []string
}

// read takes the types, the constants, the Type methods and the file heads of each Go file below dir.
func (g *gen) read(dir string) error {
	return filepath.WalkDir(filepath.Join("..", dir), func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		folder := filepath.ToSlash(filepath.Dir(strings.TrimPrefix(p, ".."+string(filepath.Separator))))
		imports := map[string]string{}
		for _, i := range f.Imports {
			full := strings.Trim(i.Path.Value, `"`)
			name := path.Base(full)
			if i.Name != nil {
				name = i.Name.Name
			}
			imports[name] = strings.TrimPrefix(full, "github.com/oversire/cli/")
		}
		for _, c := range f.Comments {
			if err := g.head(c); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
		}
		for _, d := range f.Decls {
			g.declare(d, folder, imports)
		}
		return nil
	})
}

// comment splits a comment group into the description and the directives.
func comment(c *ast.CommentGroup) (doc string, directives []string) {
	if c == nil {
		return "", nil
	}
	for _, l := range c.List {
		if d, ok := strings.CutPrefix(l.Text, "//contract:"); ok {
			directives = append(directives, d)
		}
	}
	var lines []string
	for _, l := range strings.Split(c.Text(), "\n") {
		if strings.HasPrefix(l, "Go-only:") {
			break
		}
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lineBreaks.Replace(strings.Join(lines, " ")), directives
}

// A \n in a doc comment is a line break of the description.
var lineBreaks = strings.NewReplacer(`\n `, "\n", `\n`, "\n")

func (g *gen) head(c *ast.CommentGroup) error {
	doc, directives := comment(c)
	for _, d := range directives {
		rest, ok := strings.CutPrefix(d, "file ")
		if !ok {
			continue
		}
		words := strings.SplitN(rest, " ", 3)
		if len(words) != 3 || g.heads[words[0]] != nil {
			return fmt.Errorf("//contract:%s: want one head for a file, with a version and a title", d)
		}
		version, err := strconv.Atoi(words[1])
		if err != nil {
			return fmt.Errorf("//contract:%s: %w", d, err)
		}
		g.heads[words[0]] = &head{
			Schema: "https://json-schema.org/draft/2020-12/schema",
			ID:     "https://oversire.dev/contract/" + words[0] + ".json",
			Title:  words[2], Description: doc, Version: version,
			Defs: map[string]any{}, claims: map[string]*decl{},
		}
	}
	return nil
}

func (g *gen) declare(d ast.Decl, folder string, imports map[string]string) {
	if f, ok := d.(*ast.FuncDecl); ok {
		if f.Recv == nil || f.Name.Name != "Type" || f.Body == nil || len(f.Body.List) != 1 {
			return
		}
		recv, ok := f.Recv.List[0].Type.(*ast.Ident)
		ret, isReturn := f.Body.List[0].(*ast.ReturnStmt)
		if ok && isReturn && len(ret.Results) == 1 {
			if v, ok := literal(ret.Results[0]); ok {
				g.messages[folder+"."+recv.Name] = v
			}
		}
		return
	}
	for _, s := range d.(*ast.GenDecl).Specs {
		switch s := s.(type) {
		case *ast.TypeSpec:
			doc := s.Doc
			if doc == nil {
				doc = d.(*ast.GenDecl).Doc
			}
			t := &decl{key: folder + "." + s.Name.Name, dir: folder, spec: s, imports: imports}
			t.doc, t.directives = comment(doc)
			g.types[t.key] = t
		case *ast.ValueSpec:
			if typ, ok := s.Type.(*ast.Ident); ok && len(s.Values) == 1 {
				if v, ok := literal(s.Values[0]); ok {
					g.enums[folder+"."+typ.Name] = append(g.enums[folder+"."+typ.Name], v)
				}
			}
		}
	}
}

func literal(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(l.Value)
	return v, err == nil
}

func (d *decl) claims() (out []claim) {
	for _, text := range d.directives {
		words := strings.Fields(text)
		if len(words) == 0 || slices.Contains([]string{"file", "union", "raw", "doc"}, words[0]) {
			continue
		}
		c := claim{file: words[0], name: d.spec.Name.Name, rules: words[1:]}
		if len(c.rules) > 0 && !slices.Contains([]string{"open", "raw", "emptyRequired", "query"}, c.rules[0]) &&
			!strings.ContainsAny(c.rules[0], "=:") {
			c.name, c.rules = c.rules[0], c.rules[1:]
		}
		out = append(out, c)
	}
	return out
}

// override is the rule of a definition for some of its fields.
var override = regexp.MustCompile(`^([A-Za-z0-9,]+):(.+)$`)

// claim is one directive //contract:<file> [Name] [rule...].
type claim struct {
	file, name string
	rules      []string
}

// files gives the text of each schema file that has a head.
func (g *gen) files() (map[string][]byte, error) {
	for _, key := range sorted(g.types) {
		d := g.types[key]
		for _, c := range d.claims() {
			h := g.heads[c.file]
			if h == nil {
				return nil, fmt.Errorf("%s: unknown directive: no head //contract:file %s", d.key, c.file)
			}
			if other := h.claims[c.name]; other != nil {
				return nil, fmt.Errorf("%s: %s and %s claim the definition %s", c.file, other.key, d.key, c.name)
			}
			h.claims[c.name] = d
		}
	}
	out := map[string][]byte{}
	for file, h := range g.heads {
		g.file, g.date = file, false
		for name, d := range h.claims {
			s, err := g.definition(d, name)
			if err != nil {
				return nil, fmt.Errorf("%s: %s: %w", file, d.key, err)
			}
			switch space, member, nested := strings.Cut(name, "/"); {
			case name == "root":
				if s["description"] != nil {
					return nil, fmt.Errorf("%s: %s: the head has the description: start the comment with Go-only:", file, d.key)
				}
				h.Type, h.Properties, h.Required, h.Additional = s["type"], s["properties"], s["required"], s["additionalProperties"]
			case nested:
				members, _ := h.Defs[space].(map[string]any)
				if members == nil {
					members = map[string]any{}
					h.Defs[space] = members
				}
				members[member] = s
			default:
				h.Defs[name] = s
			}
		}
		if g.date && h.Defs["Date"] == nil {
			h.Defs["Date"] = map[string]any{"type": "string", "format": "date-time"}
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(h); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		out[file] = b.Bytes()
	}
	for _, file := range sorted(g.heads) {
		for at, v := range map[string]any{"properties": g.heads[file].Properties, "$defs": g.heads[file].Defs} {
			if err := g.targets(file, at, v); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// targets checks each $ref below v: its definition must be in a made file or in a file on disk. at is the path of v.
func (g *gen) targets(file, at string, v any) error {
	switch v := v.(type) {
	case []any:
		for i, e := range v {
			if err := g.targets(file, at+"/"+strconv.Itoa(i), e); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, k := range sorted(v) {
			if err := g.targets(file, at+"/"+k, v[k]); err != nil {
				return err
			}
		}
	case string:
		if !strings.HasSuffix(at, "/$ref") {
			return nil
		}
		other, name, inDefs := strings.Cut(v, "#/$defs/")
		if other = strings.TrimSuffix(other, ".json"); other == "" {
			other = file
		}
		var disk head
		if h := g.heads[other]; h != nil {
			disk = *h
		} else if b, err := os.ReadFile(filepath.Join("schema", other+".json")); err == nil {
			if err := json.Unmarshal(b, &disk); err != nil {
				return fmt.Errorf("%s: %w", other, err)
			}
		}
		var found any = disk.Defs
		if !inDefs {
			name, found = "root", disk.Type
		} else {
			for _, k := range strings.Split(name, "/") {
				m, _ := found.(map[string]any)
				found = m[k]
			}
		}
		if found == nil {
			return fmt.Errorf("%s: type not found: no definition %s in %s.json, at %s", file, name, other, at)
		}
	}
	return nil
}

func (g *gen) definition(d *decl, name string) (map[string]any, error) {
	var rules, union []string
	for _, c := range d.claims() {
		if c.file == g.file && c.name == name {
			rules = c.rules
		}
	}
	var overrides [][]string
	rules = slices.DeleteFunc(rules, func(r string) bool {
		m := override.FindStringSubmatch(r)
		if m != nil {
			overrides = append(overrides, m)
		}
		return m != nil
	})
	g.query = slices.Contains(rules, "query")
	raw := ""
	for _, text := range d.directives {
		if rest, ok := strings.CutPrefix(text, "raw "); ok {
			raw += rest
		}
		if rest, ok := strings.CutPrefix(text, "union "); ok {
			union = strings.Fields(rest)
		}
	}
	var s map[string]any
	var err error
	switch {
	case union != nil:
		s, err = g.union(union[0], union[1:])
	case raw != "" && (isAny(d.spec.Type) || slices.Contains(rules, "raw")):
		s = map[string]any{}
	default:
		// A defined type over a struct, as type A B, has the fields of B.
		of := d
		if id, ok := d.spec.Type.(*ast.Ident); ok && !d.spec.Assign.IsValid() {
			if base := g.types[d.dir+"."+id.Name]; base != nil {
				if _, ok := base.spec.Type.(*ast.StructType); ok {
					of = base
				}
			}
		}
		s, err = g.underlying(of, rules)
	}
	g.query = false
	if err != nil {
		return nil, err
	}
	if raw != "" {
		var more map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&more); err != nil {
			return nil, fmt.Errorf("//contract:raw: %w", err)
		}
		for k, v := range more {
			if err := merge(s, k, v); err != nil {
				return nil, fmt.Errorf("//contract:raw: %w", err)
			}
		}
	}
	for _, m := range overrides {
		if err := g.override(s, m[1], m[2]); err != nil {
			return nil, err
		}
	}
	if d.doc != "" {
		s["description"] = d.doc
	}
	for _, text := range d.directives {
		if rest, ok := strings.CutPrefix(text, "doc "+g.file+" "+name+" "); ok {
			s["description"] = rest
		}
	}
	if slices.Contains(rules, "emptyRequired") && s["required"] == nil {
		s["required"] = []string{}
	}
	return s, nil
}

// override puts rule in place of the tag rules of the fields.
func (g *gen) override(s map[string]any, fields, rule string) (err error) {
	props, _ := s["properties"].(map[string]any)
	for _, name := range strings.Split(fields, ",") {
		p, ok := props[name].(map[string]any)
		if !ok {
			return fmt.Errorf("rule %s:%s: no field %s", fields, rule, name)
		}
		if to, ok := strings.CutPrefix(rule, "ref="); ok {
			props[name] = g.ref(strings.ReplaceAll(to, "*", name))
		} else if props[name], err = apply(p, []string{rule}); err != nil {
			return err
		}
	}
	return nil
}

// merge puts one keyword of a raw directive into s. "properties" adds fields that the struct does not have.
func merge(s map[string]any, key string, v any) error {
	switch key {
	case "oneOf", "anyOf", "allOf", "not":
		s[key] = v
		return nil
	case "properties":
		props, ok := s[key].(map[string]any)
		more, isMap := v.(map[string]any)
		if ok && isMap {
			for name, p := range more {
				if props[name] != nil {
					return fmt.Errorf("the struct has the field %s already", name)
				}
				props[name] = p
			}
			return nil
		}
	}
	return fmt.Errorf("cannot make the keyword %q", key)
}

func isAny(e ast.Expr) bool {
	i, ok := e.(*ast.Ident)
	return ok && i.Name == "any"
}

func (g *gen) union(folder string, names []string) (map[string]any, error) {
	var members []any
	for _, name := range names {
		d := g.types[folder+"."+name]
		message := g.messages[folder+"."+name]
		if d == nil || message == "" {
			return nil, fmt.Errorf("type not found: %s.%s with a method Type()", folder, name)
		}
		s, err := g.underlying(d, nil)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		props, ok := s["properties"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: a message must be a struct", name)
		}
		props["type"] = map[string]any{"const": message}
		required, _ := s["required"].([]string)
		s["required"] = append([]string{"type"}, required...)
		if d.doc != "" {
			s["description"] = d.doc
		}
		members = append(members, s)
	}
	return map[string]any{"oneOf": members}, nil
}

// underlying gives the schema of the type itself, not a $ref to it.
func (g *gen) underlying(d *decl, rules []string) (map[string]any, error) {
	if values := g.enums[d.key]; values != nil && !slices.Contains(rules, "open") {
		return apply(map[string]any{"enum": values}, rules)
	}
	return g.schema(d, d.spec.Type, rules)
}

// below gives the rules of the elements of an array or a map.
func below(rules []string, prefix string) (out []string) {
	for _, r := range rules {
		if rest, ok := strings.CutPrefix(r, prefix); ok {
			out = append(out, rest)
		}
	}
	return out
}

// schema gives the schema of the Go type e in the file of d, with the rules of the field or of the definition.
func (g *gen) schema(d *decl, e ast.Expr, rules []string) (map[string]any, error) {
	for _, r := range rules {
		if ref, ok := strings.CutPrefix(r, "ref="); ok {
			return apply(g.ref(ref), rules)
		}
		if strings.HasPrefix(r, "enum=") {
			return apply(map[string]any{}, rules)
		}
		if to, ok := strings.CutPrefix(r, "as="); ok {
			s, err := g.named(to, nil)
			if err != nil {
				return nil, err
			}
			return apply(s, rules)
		}
	}
	var s map[string]any
	var err error
	switch e := e.(type) {
	case *ast.StarExpr:
		return g.schema(d, e.X, rules)
	case *ast.Ident:
		switch e.Name {
		case "string":
			s = map[string]any{"type": "string"}
		case "bool":
			s = map[string]any{"type": "boolean"}
		case "int", "int32", "int64", "uint", "uint32", "uint64":
			s = map[string]any{"type": "integer"}
		case "float32", "float64":
			s = map[string]any{"type": "number"}
		case "any":
			s = map[string]any{}
		default:
			s, err = g.named(d.dir+"."+e.Name, rules)
		}
	case *ast.SelectorExpr:
		pkg := e.X.(*ast.Ident).Name
		switch {
		case pkg == "time" && e.Sel.Name == "Time":
			s = map[string]any{"type": "string"}
			if !slices.ContainsFunc(rules, func(r string) bool { return strings.HasPrefix(r, "format=") }) {
				s = g.ref("Date")
			}
		case pkg == "json" && e.Sel.Name == "RawMessage":
			s = map[string]any{}
		default:
			s, err = g.named(d.imports[pkg]+"."+e.Sel.Name, rules)
		}
	case *ast.ArrayType:
		// encoding/json gives []byte as base64.
		if i, ok := e.Elt.(*ast.Ident); ok && i.Name == "byte" {
			s = map[string]any{"type": "string"}
			break
		}
		var items map[string]any
		items, err = g.schema(d, e.Elt, below(rules, "items."))
		s = map[string]any{"type": "array", "items": items}
	case *ast.MapType:
		var values map[string]any
		values, err = g.schema(d, e.Value, below(rules, "values."))
		s = map[string]any{"type": "object"}
		if len(values) > 0 {
			s["additionalProperties"] = values
		}
		if keys := below(rules, "keys."); keys != nil && err == nil {
			s["propertyNames"], err = g.schema(d, &ast.Ident{Name: "any"}, keys)
		}
	case *ast.StructType:
		s, err = g.object(d, e, slices.Contains(rules, "open"))
	default:
		err = fmt.Errorf("no schema for the Go type %T", e)
	}
	if err != nil {
		return nil, err
	}
	return apply(s, rules)
}

// named gives a $ref when the type has a definition, else its schema in place.
func (g *gen) named(key string, rules []string) (map[string]any, error) {
	d := g.types[key]
	if d == nil {
		return nil, fmt.Errorf("type not found: %s", key)
	}
	if d.spec.Assign.IsValid() {
		return g.schema(d, d.spec.Type, rules)
	}
	claims := d.claims()
	if len(claims) > 0 {
		c := claims[0]
		if i := slices.IndexFunc(claims, func(c claim) bool { return c.file == g.file }); i >= 0 {
			c = claims[i]
		}
		return g.ref(c.file + "." + c.name), nil
	}
	s, err := g.underlying(d, rules)
	if _, ok := d.spec.Type.(*ast.StructType); ok && err == nil && d.doc != "" {
		s["description"] = d.doc
	}
	return s, err
}

// ref gives the $ref to [file.]Name.
func (g *gen) ref(to string) map[string]any {
	file, name, ok := strings.Cut(to, ".")
	if !ok {
		file, name = g.file, to
	}
	g.date = g.date || (file == g.file && name == "Date")
	target := "#/$defs/" + name
	switch {
	case name == "root":
		target = file + ".json"
	case file != g.file:
		target = file + ".json" + target
	}
	return map[string]any{"$ref": target}
}

func (g *gen) object(d *decl, st *ast.StructType, open bool) (map[string]any, error) {
	props, required := map[string]any{}, []string{}
	if err := g.fields(d, st, props, &required); err != nil {
		return nil, err
	}
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": open}
	if len(required) > 0 {
		s["required"] = required
	}
	return s, nil
}

func (g *gen) fields(d *decl, st *ast.StructType, props map[string]any, required *[]string) error {
	for _, f := range st.Fields.List {
		text := ""
		if f.Tag != nil {
			text, _ = strconv.Unquote(f.Tag.Value)
		}
		tag := reflect.StructTag(text)
		for _, key := range regexp.MustCompile(`(\S+?):"(?:[^"\\]|\\.)*"`).FindAllStringSubmatch(text, -1) {
			if key[1] != "json" && key[1] != "contract" {
				return fmt.Errorf("field %v: unknown tag %q", f.Names, key[1])
			}
		}
		name, options, _ := strings.Cut(tag.Get("json"), ",")
		rules := strings.Fields(tag.Get("contract"))
		if len(f.Names) == 0 && name == "" {
			if err := g.embedded(d, f.Type, props, required); err != nil {
				return err
			}
			continue
		}
		if name == "-" || slices.Contains(rules, "-") || len(f.Names) > 0 && !f.Names[0].IsExported() {
			continue
		}
		query := g.query && name == "" && len(f.Names) == 1
		if query {
			name = strings.ToLower(f.Names[0].Name[:1]) + f.Names[0].Name[1:]
		}
		if name == "" || len(f.Names) > 1 {
			return fmt.Errorf("field %v: each field needs its own json name", f.Names)
		}
		s, err := g.schema(d, f.Type, rules)
		if err != nil {
			return fmt.Errorf("field %s: %w", name, err)
		}
		doc, directives := comment(f.Doc)
		if directives != nil {
			return fmt.Errorf("field %s: unknown directive on a field: //contract:%s", name, directives[0])
		}
		if doc != "" {
			s["description"] = doc
		}
		props[name] = s
		if !query && !strings.Contains(options, "omit") && !slices.Contains(rules, "optional") {
			*required = append(*required, name)
		}
	}
	return nil
}

// embedded puts the fields of an embedded struct into the object, as encoding/json does.
func (g *gen) embedded(d *decl, e ast.Expr, props map[string]any, required *[]string) error {
	// key gives folder.Name of the type that e names in the file of from.
	key := func(from *decl, e ast.Expr) string {
		switch e := e.(type) {
		case *ast.Ident:
			return from.dir + "." + e.Name
		case *ast.SelectorExpr:
			return from.imports[e.X.(*ast.Ident).Name] + "." + e.Sel.Name
		}
		return ""
	}
	name := key(d, e)
	t := g.types[name]
	for t != nil && t.spec.Assign.IsValid() {
		t = g.types[key(t, t.spec.Type)]
	}
	if t == nil {
		return fmt.Errorf("type not found: the embedded type %s", name)
	}
	st, ok := t.spec.Type.(*ast.StructType)
	if !ok {
		return fmt.Errorf("the embedded type %s is not a struct", name)
	}
	return g.fields(t, st, props, required)
}

// apply puts the rules of one level on its schema.
func apply(s map[string]any, rules []string) (map[string]any, error) {
	for _, r := range rules {
		key, value, has := strings.Cut(r, "=")
		switch {
		case strings.HasPrefix(r, "items.") && s["items"] != nil,
			strings.HasPrefix(r, "values.") && s["additionalProperties"] != nil,
			strings.HasPrefix(r, "keys.") && s["propertyNames"] != nil:
		case has && (key == "ref" || key == "as"), !has && slices.Contains([]string{"optional", "open", "raw", "emptyRequired", "query"}, key):
		case !has && key == "nodoc":
			delete(s, "description")
		case !has && (key == "uniqueItems" || key == "writeOnly"):
			s[key] = true
		case !has && (key == "oneOfNull" || key == "anyOfNull"):
			s = map[string]any{strings.TrimSuffix(key, "Null"): []any{s, map[string]any{"type": "null"}}}
		case has && (key == "pattern" || key == "format"):
			s[key] = value
		case has && key == "const":
			s[key] = scalar(value)
			delete(s, "type")
		case has && key == "type" && value == "none":
			delete(s, "type")
		case has && key == "type" && strings.Contains(value, "|"):
			s[key] = strings.Split(value, "|")
		case has && key == "type":
			s[key] = value
		case has && key == "enum":
			var values []any
			for _, v := range strings.Split(value, "|") {
				values = append(values, scalar(strings.ReplaceAll(v, "~", " ")))
			}
			s["enum"] = values
			delete(s, "type")
		case has && slices.Contains([]string{"minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties", "minimum", "maximum", "exclusiveMinimum", "default"}, key):
			if _, err := strconv.ParseFloat(value, 64); err != nil {
				return nil, fmt.Errorf("the rule %q needs a number", r)
			}
			s[key] = json.Number(value)
		default:
			return nil, fmt.Errorf("unknown rule %q", r)
		}
	}
	return s, nil
}

// scalar gives the number or the bool that v is, else the string v.
func scalar(v string) any {
	if _, err := strconv.Atoi(v); err == nil {
		return json.Number(v)
	}
	if v == "true" || v == "false" {
		return v == "true"
	}
	return v
}

func sorted[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
