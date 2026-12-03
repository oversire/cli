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
