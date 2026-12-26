package contract

import "time"

// Go-only: the records of the Planner, of the code areas and of the memory that no Go type of a module has.

// A code area tag, for example queue-ui. Lower case.
//
//contract:suggestion Area pattern=^[a-z0-9-]{1,32}$
type Area string

// Open set: core (shared code that many items use, for example the contract or a protocol) and feature (one UI page,
// the docs). A reader that does not know a kind acts as core.
//
//contract:suggestion AreaKind minLength=1
type AreaKind string

// One sentence: why the line helps.
//
//contract:suggestion Reason maxLength=200
type Reason string

// Move one entry of a queue lane. The hub applies it to the queue-lanes record.
//
//contract:suggestion
type OrderLine struct {
	Item any `json:"item" contract:"ref=refs.ItemRef"`
	// The queue lane id: the store key of the project.
	Lane string `json:"lane" contract:"minLength=1"`
	// The entry to move behind. null: the top of the lane.
	After  any    `json:"after" contract:"ref=refs.ItemRef oneOfNull"`
	Reason Reason `json:"reason"`
}

// A RelationPatch of one item.
//
//contract:suggestion
type RelationLine struct {
	Item   any    `json:"item" contract:"ref=refs.ItemRef"`
	Add    []any  `json:"add" contract:"items.ref=actions.ItemRelation"`
	Remove []any  `json:"remove" contract:"items.ref=actions.ItemRelation"`
	Reason Reason `json:"reason"`
}

// A change to the areas of one item. A line from the real diff names the paths in its reason.
//
//contract:suggestion
type AreaLine struct {
	Item   any    `json:"item" contract:"ref=refs.ItemRef"`
	Add    []Area `json:"add" contract:"maxItems=6"`
	Remove []Area `json:"remove" contract:"maxItems=6"`
	Reason Reason `json:"reason"`
}

// A change that made the Planner look again.
//
//contract:suggestion
type PlannerTrigger struct {
	// Open set: itemCreated, queued, itemDone, prMerged, ciFailed, reopened, pathsChanged, heldLong, visionChanged,
	// claimGrown, claimBlocked.
	Kind    string    `json:"kind" contract:"minLength=1"`
	Subject any       `json:"subject" contract:"ref=refs.SubjectRef"`
	At      time.Time `json:"at"`
}

// The overlap count of the lane: now, and with all lines of the plan change.
//
//contract:suggestion
type Overlaps struct {
	Before int `json:"before" contract:"minimum=0"`
	After  int `json:"after" contract:"minimum=0"`
}

// A plan change: the proposal of the Planner for one queue lane. The subject of the suggestion is the project. The
// lines of the proposal, for SuggestionEdit.drop, are in this order: each order line, each relations line, then each
// areas line.
//
//contract:suggestion
type PlanDraft struct {
	Order     []OrderLine      `json:"order"`
	Relations []RelationLine   `json:"relations"`
	Areas     []AreaLine       `json:"areas"`
	Triggers  []PlannerTrigger `json:"triggers"`
	Overlaps  *Overlaps        `json:"overlaps,omitempty"`
	// The kind of each area in the areas lines that the area catalog does not have. On accept, the hub adds these areas
	// to the catalog.
	Kinds map[string]AreaKind `json:"kinds,omitempty"`
}

// What happens on accept. The target is the subject of the suggestion.
//
//contract:suggestion Proposal
//contract:raw {"oneOf":[{"additionalProperties":false,"properties":{"patch":{"$ref":"actions.json#/$defs/ItemPatch"},"relations":{"description":"Relations of the subject to add on accept. Only to items that the job input names. The hub drops none: a cycle fails the accept.","items":{"$ref":"actions.json#/$defs/ItemRelation"},"type":"array"},"type":{"const":"itemPatch"}},"required":["type","patch"],"type":"object"},{"additionalProperties":false,"properties":{"action":{"$ref":"actions.json#/$defs/ChangeAction"},"type":{"const":"changeAction"}},"required":["type","action"],"type":"object"},{"additionalProperties":false,"properties":{"action":{"$ref":"actions.json#/$defs/RunAction"},"type":{"const":"runAction"}},"required":["type","action"],"type":"object"},{"additionalProperties":false,"properties":{"order":{"$ref":"work-order.json#/$defs/WorkOrderDraft"},"type":{"const":"workOrder"}},"required":["type","order"],"type":"object"},{"additionalProperties":false,"properties":{"memory":{"$ref":"memory.json#/$defs/MemoryDraft"},"type":{"const":"memory"}},"required":["type","memory"],"type":"object"},{"additionalProperties":false,"properties":{"plan":{"$ref":"#/$defs/PlanDraft"},"type":{"const":"plan"}},"required":["type","plan"],"type":"object"}]}
type SuggestionProposal any

//contract:suggestion SuggestionState enum=open|accepted|dismissed|expired|done|failed
type SuggestionState string

// Collection notes. A private note. It does not go to the vendor.
//
//contract:store
type Note struct {
	ID      string    `json:"id"`
	Subject any       `json:"subject" contract:"ref=refs.SubjectRef"`
	Text    string    `json:"text"`
	At      time.Time `json:"at"`
}

// Collection item-areas. The code areas of one item. The id is the store key of the item:
// <ProjectRef.storeKey>/<item id>. Area tags live only here, not as tracker labels.
//
//contract:store
type ItemAreas struct {
	ID    string `json:"id" contract:"minLength=1"`
	Item  any    `json:"item" contract:"ref=refs.ItemRef"`
	Areas []Area `json:"areas" contract:"maxItems=6"`
	// Who wrote the areas.
	Source string `json:"source" contract:"enum=user|suggestion"`
	// The Suggestion id when the source is suggestion.
	Suggestion string    `json:"suggestion,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// A path rule of an area. The glob matches a path relative to the repo root: * is one path part, ** is any number of
// parts.
//
//contract:store
type AreaRule struct {
	Glob string `json:"glob" contract:"minLength=1 maxLength=200"`
	// user wins over learned and graph.
	Source string `json:"source" contract:"enum=user|learned|graph"`
}

//contract:store
type AreaDef struct {
	Name  Area       `json:"name"`
	Kind  AreaKind   `json:"kind"`
	Rules []AreaRule `json:"rules"`
	// True: the hub proposes the area from the import graph. The user accepts it in Settings. Missing: false.
	Proposed bool `json:"proposed,omitempty"`
}

// Collection area-catalog. The code areas of one project. The id is the project.
//
//contract:store
type AreaCatalog struct {
	// The store key of the project.
	Project   string    `json:"project" contract:"minLength=1"`
	Areas     []AreaDef `json:"areas"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Collection area-claims. The areas that a running item holds. The id is the ItemAreas id of the item. Only the gate
// writes it.
//
//contract:store
type AreaClaim struct {
	ID    string    `json:"id" contract:"minLength=1"`
	Item  any       `json:"item" contract:"ref=refs.ItemRef"`
	Areas []Area    `json:"areas"`
	At    time.Time `json:"at"`
	// The areas that the claim got after the start, from the changed paths.
	Grown []ClaimArea `json:"grown"`
	// Areas outside the claim that an other claim holds. The next order of the item waits.
	Blocked []ClaimArea `json:"blocked,omitempty"`
}

//contract:store
type ClaimArea struct {
	Area Area      `json:"area"`
	At   time.Time `json:"at"`
	// For a blocked area: the item that holds it.
	By any `json:"by,omitempty" contract:"ref=refs.ItemRef"`
}

//contract:memory MemoryScope enum=user|project|subject
type MemoryScope string

// Missing means fact. A vision entry is the true north of a project: scope project, a scopeRef of kind project, and
// the id vision-<ProjectRef.storeKey>. Thus each project has one vision entry, and a second write replaces the first.
// Only the user writes a vision. The hub refuses a suggestion with kind vision.
//
//contract:memory MemoryKind enum=fact|vision
type MemoryKind string

// The proposal of a suggestion. On accept, the hub writes a MemoryEntry.
//
//contract:memory
type MemoryDraft struct {
	Scope MemoryScope `json:"scope"`
	// The project or the subject. Missing for scope user.
	ScopeRef any        `json:"scopeRef,omitempty" contract:"ref=refs.SubjectRef"`
	Text     string     `json:"text" contract:"minLength=1 maxLength=500"`
	Kind     MemoryKind `json:"kind,omitempty"`
}
