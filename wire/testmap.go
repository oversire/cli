package wire

import "time"

// The test map of a repo. Contract: test-map.json.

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

type TestMapState string

const (
	TestMapActive TestMapState = "active"
	TestMapOff    TestMapState = "off"
)

// TestMapTarget is what a changed path selects.
type TestMapTarget string

const (
	TargetAll   TestMapTarget = "all"
	TargetNone  TestMapTarget = "none"
	TargetUnits TestMapTarget = "units"
)

type TestMapSource string

const (
	SourceDefault TestMapSource = "default"
	SourceUser    TestMapSource = "user"
	SourceAI      TestMapSource = "ai"
)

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

type TestMapRule struct {
	Glob   string        `json:"glob"`
	Target TestMapTarget `json:"target"`
	Units  []string      `json:"units,omitempty"`
	Source TestMapSource `json:"source,omitempty"`
	Note   string        `json:"note,omitempty"`
}

type TestMapUnit struct {
	Name  string   `json:"name"`
	Globs []string `json:"globs"`
	Args  []string `json:"args,omitempty"`
}

type TestMapSuite struct {
	ID      string            `json:"id"` // <kind>:<root>
	Kind    TestMapKind       `json:"kind"`
	Root    string            `json:"root"`
	Command []string          `json:"command,omitempty"`
	Units   []TestMapUnit     `json:"units,omitempty"`
	Rules   []TestMapRule     `json:"rules,omitempty"`
	Options map[string]string `json:"options,omitempty"`
}

// TestMapProposal is a change that waits for approval. Mode is "draft" or "check".
type TestMapProposal struct {
	Mode   string         `json:"mode"`
	Base   int            `json:"base"`
	Suites []TestMapSuite `json:"suites"`
	Notes  []string       `json:"notes,omitempty"`
	Engine string         `json:"engine,omitempty"`
	At     time.Time      `json:"at"`
}

type TestMap struct {
	Repo      string           `json:"repo"`
	Revision  int              `json:"revision"`
	State     TestMapState     `json:"state"`
	Suites    []TestMapSuite   `json:"suites"`
	Pending   *TestMapProposal `json:"pending,omitempty"`
	UpdatedAt time.Time        `json:"updatedAt"`
	UpdatedBy string           `json:"updatedBy,omitempty"`
}

// TestMapRevision is one entry of the history of a test map.
type TestMapRevision struct {
	Repo      string        `json:"repo"`
	Revision  int           `json:"revision"`
	At        time.Time     `json:"at"`
	ActorType ActorType     `json:"actorType"`
	Actor     string        `json:"actor"`
	Via       string        `json:"via,omitempty"`
	Action    TestMapAction `json:"action"`
	Summary   string        `json:"summary,omitempty"`
	Map       TestMap       `json:"map"`
}

// TestRead is a folder or a file that a unit reads. Deep: the folder and all subfolders.
type TestRead struct {
	Path string `json:"path"`
	Deep bool   `json:"deep,omitempty"`
}

type TestGraphUnit struct {
	Name  string     `json:"name"`
	Label string     `json:"label,omitempty"`
	Reads []TestRead `json:"reads"`
	Deps  []string   `json:"deps,omitempty"`
	Args  []string   `json:"args,omitempty"`
}

// TestGraph is the unit list that an adapter reads from the build manifests. It is derived data, not a part of the map.
type TestGraph struct {
	Repo     string              `json:"repo"`
	Suite    string              `json:"suite"`
	Kind     TestMapKind         `json:"kind"`
	Version  int                 `json:"version"`
	Base     string              `json:"base,omitempty"`
	Branch   string              `json:"branch,omitempty"`
	Manifest string              `json:"manifest"`
	Units    []TestGraphUnit     `json:"units"`
	Imports  map[string][]string `json:"imports,omitempty"`
	BuiltAt  time.Time           `json:"builtAt"`
	Machine  string              `json:"machine,omitempty"`
}

type TestDirCount struct {
	Dir   string `json:"dir"`
	Files int    `json:"files"`
}

// TestUnmapped counts the files that no unit reads and no rule matches. Dirs has at most 20 entries.
type TestUnmapped struct {
	Files int            `json:"files"`
	Dirs  []TestDirCount `json:"dirs"`
	Base  string         `json:"base,omitempty"`
}

// TestSuspect is a unit that failed in a full run while the ledger had a pass for its key.
type TestSuspect struct {
	Suite string    `json:"suite"`
	Unit  string    `json:"unit"`
	Run   string    `json:"run"`
	At    time.Time `json:"at"`
}

type TestMapView struct {
	TestMap
	Graphs   []TestGraph   `json:"graphs,omitempty"`
	Unmapped *TestUnmapped `json:"unmapped,omitempty"`
	Suspects []TestSuspect `json:"suspects,omitempty"`
}

type TestMapsPage struct {
	Maps []TestMapView `json:"maps"`
}

type TestMapHistory struct {
	Revisions []TestMapRevision `json:"revisions"`
}

// TestMapOutline is the path list of a checkout for an AI draft. It holds no file text.
type TestMapOutline struct {
	Repo       string         `json:"repo"`
	Head       string         `json:"head,omitempty"`
	Paths      []string       `json:"paths"`
	Dirs       []TestDirCount `json:"dirs"`
	Manifests  []string       `json:"manifests"`
	CICommands []string       `json:"ciCommands,omitempty"`
	Truncated  bool           `json:"truncated,omitempty"`
}

type TestMapPut struct {
	Base    int            `json:"base"`
	State   TestMapState   `json:"state"`
	Suites  []TestMapSuite `json:"suites"`
	Project string         `json:"project,omitempty"`
}

type TestMapRestore struct {
	Revision int    `json:"revision"`
	Base     int    `json:"base"`
	Project  string `json:"project,omitempty"`
}

// TestMapDecide approves or rejects the pending proposal. Suites holds an edit of the proposal.
type TestMapDecide struct {
	Approve bool           `json:"approve"`
	Base    int            `json:"base"`
	Suites  []TestMapSuite `json:"suites,omitempty"`
	Project string         `json:"project,omitempty"`
}

type TestMapExplain struct {
	Dir  string   `json:"dir"`
	Argv []string `json:"argv"`
}

// TestMapFrame is a frame of GET /v1/connect: a map changed on home.
type TestMapFrame struct {
	Type     string `json:"type"` // testMap
	Repo     string `json:"repo"`
	Revision int    `json:"revision"`
}

// TestMapExport is all that a new home copies from the old home.
type TestMapExport struct {
	Maps      []TestMap            `json:"maps"`
	Revisions []TestMapRevision    `json:"revisions"`
	Settings  []VerifyRepoSettings `json:"settings"`
}

// UnitPass is a pass of one test unit, by unit key.
type UnitPass struct {
	Key     string    `json:"key"`
	Repo    string    `json:"repo"`
	Suite   string    `json:"suite"`
	Unit    string    `json:"unit"`
	Run     string    `json:"run"`
	Machine string    `json:"machine"`
	At      time.Time `json:"at"`
}

type UnitPassQuery struct {
	Keys []string `json:"keys"`
}

type UnitPassesPage struct {
	Passes []UnitPass `json:"passes"`
}
