package wire

import "time"

// MemoryEntry is one record of the collection memory (memory.json MemoryEntry).
type MemoryEntry struct {
	ID         string      `json:"id"`
	Scope      string      `json:"scope"` // user, project or subject
	ScopeRef   *SubjectRef `json:"scopeRef,omitempty"`
	Text       string      `json:"text"`
	Kind       string      `json:"kind,omitempty"` // empty is fact
	Source     string      `json:"source"`         // user or suggestion
	Suggestion string      `json:"suggestion,omitempty"`
	UpdatedAt  time.Time   `json:"updatedAt"`
}

// ProjectMemory is the data of the action project.memory: the facts of one project, the oldest first.
type ProjectMemory struct {
	Project string        `json:"project"`
	Facts   []MemoryEntry `json:"facts"`
}
