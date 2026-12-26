package planner_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/oversire/cli/internal/flow/planner"
)

type files = map[string]string

func TestAreas(t *testing.T) {
	// One hub file and two clusters that import each other.
	graph := files{"src/store.ts": "export const s = 1"}
	for _, d := range []struct{ dir, p string }{{"alpha", "a"}, {"beta", "b"}} {
		graph["src/"+d.dir+"/"+d.p+"1.ts"] = "import { s } from '../store'\nimport './" + d.p + "2'"
		graph["src/"+d.dir+"/"+d.p+"2.ts"] = "import { s } from '../store'\nimport './" + d.p + "1'"
		graph["src/"+d.dir+"/"+d.p+"3.ts"] = "import { s } from '../store'\nimport './" + d.p + "1'\nimport './" + d.p + "2'"
	}
	// 4,000 files with no import come first in the order, so the two files after them are out.
	many := files{"zz/a.ts": "import './b'", "zz/b.ts": ""}
	for i := range 4000 {
		many[fmt.Sprintf("m/%04d.ts", i)] = ""
	}
	for _, tc := range []struct {
		name, module string
		files        files
		hubs         []planner.Hub
		clusters     []planner.Cluster
	}{
		{name: "a hub and two groups", files: graph,
			hubs: []planner.Hub{{Glob: "src/store.ts", Importers: 6}},
			clusters: []planner.Cluster{
				{Name: "alpha", Globs: []string{"src/alpha/a1.ts", "src/alpha/a2.ts", "src/alpha/a3.ts"}},
				{Name: "beta", Globs: []string{"src/beta/b1.ts", "src/beta/b2.ts", "src/beta/b3.ts"}},
			}},
		{name: "each import form of TS and JS", files: files{
			"src/x.ts": "import { a } from \"./a\"\nimport type { B } from '../b/b.ts'\nexport * from \"./c.js\"\nimport \"./side\"\n" +
				"const d = require(\"./d\")\nconst e = await import('./e')\nimport x from \"lodash\"",
			"src/a.ts": "", "b/b.ts": "", "src/c.ts": "", "src/side.mjs": "", "src/d.jsx": "", "src/e/index.ts": "",
			"lodash.ts": "", "README.md": "import './a'", "node_modules/x/y.ts": "import '../../src/a'",
		}, clusters: []planner.Cluster{
			{Name: "b", Globs: []string{"b/b.ts", "src/a.ts", "src/c.ts", "src/d.jsx", "src/e/index.ts", "src/side.mjs", "src/x.ts"}},
		}},
		{name: "Swift modules", files: files{
			"Sources/Core/A.swift": "import Foundation",
			"Sources/App/B.swift":  "import Core",
			"Sources/App/C.swift":  "@testable import Core\nimport AppKit",
			"Sources/App/D.swift":  "@_exported import struct Core.Thing\n// import AppKit",
		}, hubs: []planner.Hub{{Glob: "Sources/Core/**", Importers: 3}}},
		{name: "Go packages", module: "example.com/r", files: files{
			"wire/w.go": "package wire",
			"hub/a.go":  "package hub\nimport \"example.com/r/wire\"",
			"hub/b.go":  "package hub\nimport w \"example.com/r/wire\"",
			"hub/c.go":  "package hub\nimport (\n\t\"fmt\"\n\tw \"example.com/r/wire\"\n)\n",
		}, hubs: []planner.Hub{{Glob: "wire/*.go", Importers: 3}}},
		{name: "names from the folder and the file", files: files{
			"Sources/OverSireApp/queuePage.ts": "import './queue'", "Sources/OverSireApp/queue.ts": "",
			"a_b.ts": "import './c'", "c.ts": "",
		}, clusters: []planner.Cluster{
			{Name: "over-sire-app", Globs: []string{"Sources/OverSireApp/queue.ts", "Sources/OverSireApp/queuePage.ts"}},
			{Name: "a-b", Globs: []string{"a_b.ts", "c.ts"}},
		}},
		{name: "more than 4,000 files", files: many},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := map[string][]byte{}
			for name, text := range tc.files {
				in[name] = []byte(text)
			}
			want := planner.Candidate{Hubs: append([]planner.Hub{}, tc.hubs...), Clusters: append([]planner.Cluster{}, tc.clusters...)}
			if got := planner.Areas(in, tc.module); !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v\nwant %+v", got, want)
			}
		})
	}
}
