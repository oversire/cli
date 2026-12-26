package checks

import (
	"time"

	"github.com/oversire/cli/internal/core/event"
)

// The test map of a repo. Contract: test-map.json.

//contract:test-map
type TestMapKind string

const (
	TestMapSwiftPM TestMapKind = "swiftpm"
	TestMapGo      TestMapKind = "go"
	TestMapXcode   TestMapKind = "xcode"
	TestMapNode    TestMapKind = "node"
	TestMapCargo   TestMapKind = "cargo"
	TestMapAI      TestMapKind = "ai"
	TestMapManual  TestMapKind = "manual"
)

//contract:test-map
type TestMapState string

const (
	TestMapActive TestMapState = "active"
	TestMapOff    TestMapState = "off"
)

// What a changed path selects: every test, no test or the listed units.
//
//contract:test-map
type TestMapTarget string

const (
	TargetAll   TestMapTarget = "all"
	TargetNone  TestMapTarget = "none"
	TargetUnits TestMapTarget = "units"
)

//contract:test-map
type TestMapSource string

const (
	SourceDefault TestMapSource = "default"
	SourceUser    TestMapSource = "user"
	SourceAI      TestMapSource = "ai"
)

//contract:test-map
type TestMapAction string

const (
	MapCreated   TestMapAction = "created"
	MapEdited    TestMapAction = "edited"
	MapRefreshed TestMapAction = "refreshed"
	MapProposed  TestMapAction = "proposed"
	MapApproved  TestMapAction = "approved"
	MapRejected  TestMapAction = "rejected"
	MapRestored  TestMapAction = "restored"
)

// A path rule.
//
//contract:test-map
type TestMapRule struct {
	Glob   string        `json:"glob"`
	Target TestMapTarget `json:"target"`
	Units  []string      `json:"units,omitempty"`
	Source TestMapSource `json:"source,omitempty"`
	Note   string        `json:"note,omitempty"`
}

// A test unit, for example a SwiftPM test target or a Go package.
//
//contract:test-map
type TestMapUnit struct {
	Name  string   `json:"name"`
	Globs []string `json:"globs"`
	Args  []string `json:"args,omitempty"`
}

// One suite of a repo.
//
//contract:test-map
type TestMapSuite struct {
	// <kind>:<root>
	ID      string            `json:"id"`
	Kind    TestMapKind       `json:"kind"`
	Root    string            `json:"root"`
	Command []string          `json:"command,omitempty"`
	Units   []TestMapUnit     `json:"units,omitempty"`
	Rules   []TestMapRule     `json:"rules,omitempty"`
	Options map[string]string `json:"options,omitempty"`
}

// A change that waits for approval.
//
//contract:test-map
type TestMapProposal struct {
	Mode string `json:"mode" contract:"enum=draft|check"`
	// The revision that the proposal follows.
	Base   int            `json:"base" contract:"minimum=0"`
	Suites []TestMapSuite `json:"suites"`
	Notes  []string       `json:"notes,omitempty"`
	Engine string         `json:"engine,omitempty"`
	At     time.Time      `json:"at"`
}

// The test map of one repo. It lives in the home store, not in the repo.
//
//contract:test-map
type TestMap struct {
	Repo      string           `json:"repo"`
	Revision  int              `json:"revision" contract:"minimum=0"`
	State     TestMapState     `json:"state"`
	Suites    []TestMapSuite   `json:"suites"`
	Pending   *TestMapProposal `json:"pending,omitempty"`
	UpdatedAt time.Time        `json:"updatedAt"`
	UpdatedBy string           `json:"updatedBy,omitempty"`
}

// One entry of the history of a test map.
//
//contract:test-map
type TestMapRevision struct {
	Repo      string          `json:"repo"`
	Revision  int             `json:"revision" contract:"minimum=0"`
	At        time.Time       `json:"at"`
	ActorType event.ActorType `json:"actorType" contract:"enum=human|agent|system"`
	Actor     string          `json:"actor"`
	Via       string          `json:"via,omitempty"`
	Action    TestMapAction   `json:"action"`
	Summary   string          `json:"summary,omitempty"`
	Map       TestMap         `json:"map"`
}

// A folder that a test unit reads.
// Go-only: a folder or a file.
//
//contract:test-map
type TestRead struct {
	// The folder or file from the repo root, with / as separator.
	Path string `json:"path"`
	// true: the folder and all its subfolders. false: only the files directly in the folder.
	Deep bool `json:"deep,omitempty"`
}

// A test unit of a build graph.
//
//contract:test-map
type TestGraphUnit struct {
	Name  string     `json:"name"`
	Label string     `json:"label,omitempty"`
	Reads []TestRead `json:"reads"`
	// The names of the other modules or packages that the unit uses.
	Deps []string `json:"deps,omitempty"`
	Args []string `json:"args,omitempty"`
}

// The units of one suite that an adapter reads from the build manifests. It is derived data, not a part of the
// map.
//
//contract:test-map
type TestGraph struct {
	Repo string `json:"repo"`
	// The suite id: <kind>:<root>.
	Suite string      `json:"suite"`
	Kind  TestMapKind `json:"kind"`
	// The version of the adapter. A new version builds the graph again.
	Version int `json:"version" contract:"minimum=0"`
	// The commit that the graph comes from.
	Base   string `json:"base,omitempty"`
	Branch string `json:"branch,omitempty"`
	// The hash of the manifest files.
	Manifest string          `json:"manifest"`
	Units    []TestGraphUnit `json:"units"`
	// Go: the in-module imports of each package.
	Imports map[string][]string `json:"imports,omitempty"`
	BuiltAt time.Time           `json:"builtAt"`
	Machine string              `json:"machine,omitempty"`
}

// The number of files in a folder.
//
//contract:test-map
type TestDirCount struct {
	Dir   string `json:"dir"`
	Files int    `json:"files" contract:"minimum=0"`
}

// The files that no unit reads and no rule matches. A change to one runs all units.
//
//contract:test-map
type TestUnmapped struct {
	Files int            `json:"files" contract:"minimum=0"`
	Dirs  []TestDirCount `json:"dirs" contract:"maxItems=20"`
	// The commit of the count.
	Base string `json:"base,omitempty"`
}

// A unit that failed in a full run while the ledger had a pass for its key: a possible map error.
//
//contract:test-map
type TestSuspect struct {
	Suite string    `json:"suite"`
	Unit  string    `json:"unit"`
	Run   string    `json:"run"`
	At    time.Time `json:"at"`
}

// A test map with its graphs, the unmapped files and the suspects of the last 35 days.
//
//contract:test-map
type TestMapView struct {
	TestMap
	Graphs   []TestGraph   `json:"graphs,omitempty"`
	Unmapped *TestUnmapped `json:"unmapped,omitempty"`
	Suspects []TestSuspect `json:"suspects,omitempty"`
}

// The answer of GET /v1/test-maps.
//
//contract:test-map
type TestMapsPage struct {
	Maps []TestMapView `json:"maps"`
}

// The answer of GET /v1/test-maps/history. Newest first.
//
//contract:test-map
type TestMapHistory struct {
	Revisions []TestMapRevision `json:"revisions"`
}

// The paths of a checkout for an AI draft. It holds paths only, never file text.
//
//contract:test-map
type TestMapOutline struct {
	Repo      string         `json:"repo"`
	Head      string         `json:"head,omitempty"`
	Paths     []string       `json:"paths" contract:"maxItems=400"`
	Dirs      []TestDirCount `json:"dirs"`
	Manifests []string       `json:"manifests"`
	// The run: lines of the CI workflows that hold test.
	CICommands []string `json:"ciCommands,omitempty"`
	Truncated  bool     `json:"truncated,omitempty"`
}

// The body of PUT /v1/test-maps.
//
//contract:test-map
type TestMapPut struct {
	// The revision that the edit follows. 0 for a new map.
	Base    int            `json:"base" contract:"minimum=0"`
	State   TestMapState   `json:"state"`
	Suites  []TestMapSuite `json:"suites"`
	Project string         `json:"project,omitempty"`
}

// The body of POST /v1/test-maps/restore.
//
//contract:test-map
type TestMapRestore struct {
	// The revision to restore.
	Revision int    `json:"revision" contract:"minimum=0"`
	Base     int    `json:"base" contract:"minimum=0"`
	Project  string `json:"project,omitempty"`
}

// The body of POST /v1/test-maps/decide: approve or reject the pending proposal.
//
//contract:test-map
type TestMapDecide struct {
	Approve bool `json:"approve"`
	Base    int  `json:"base" contract:"minimum=0"`
	// The suites after an edit of the proposal. Absent: the proposal as it is.
	Suites  []TestMapSuite `json:"suites,omitempty"`
	Project string         `json:"project,omitempty"`
}

// The body of POST /v1/test-maps/explain.
//
//contract:test-map
type TestMapExplain struct {
	Dir  string   `json:"dir"`
	Argv []string `json:"argv" contract:"minItems=1"`
}

// The answer of GET /v1/test-maps/export, for a new home.
//
//contract:test-map
type TestMapExport struct {
	Maps      []TestMap            `json:"maps"`
	Revisions []TestMapRevision    `json:"revisions"`
	Settings  []VerifyRepoSettings `json:"settings"`
}

// A pass of one test unit, by unit key. The ledger keeps it.
//
//contract:test-map
type UnitPass struct {
	Key     string    `json:"key" contract:"pattern=^[0-9a-f]{64}$"`
	Repo    string    `json:"repo"`
	Suite   string    `json:"suite"`
	Unit    string    `json:"unit"`
	Run     string    `json:"run"`
	Machine string    `json:"machine"`
	At      time.Time `json:"at"`
}

// The body of POST /v1/verify/unit-passes/query.
//
//contract:test-map
type UnitPassQuery struct {
	Keys []string `json:"keys" contract:"maxItems=5000"`
}

// The answer of POST /v1/verify/unit-passes/query, and the body of POST /v1/verify/unit-passes. A key with no pass
// is not in the list.
//
//contract:test-map
type UnitPassesPage struct {
	Passes []UnitPass `json:"passes"`
}
