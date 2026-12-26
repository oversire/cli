package settings

// Review makes a step a review. Verdict gaps runs the Fix step, then the review again, up to Rounds more times.
type Review struct {
	Fix    string `json:"fix"`
	Rounds int    `json:"rounds"`
}

type RunbookStep struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Agent       string  `json:"agent"` // an OverSire agent name, a key of the agents of the start
	Prompt      string  `json:"prompt"`
	PauseBefore bool    `json:"pauseBefore,omitempty"`
	Review      *Review `json:"review,omitempty"`
}

// Runbook is a fixed list of steps. The app keeps it in config.json; a run keeps a full copy.
type Runbook struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	Steps []RunbookStep `json:"steps"`
}

// Step gives the step with the id, else nil.
func (b *Runbook) Step(id string) *RunbookStep {
	for i := range b.Steps {
		if b.Steps[i].ID == id {
			return &b.Steps[i]
		}
	}
	return nil
}

// Index gives the place of the step, else -1.
func (b Runbook) Index(id string) int {
	for i, s := range b.Steps {
		if s.ID == id {
			return i
		}
	}
	return -1
}
