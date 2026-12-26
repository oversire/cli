package settings

// The step is a review. Verdict gaps runs the fix step, then the review again, up to rounds more times. Verdict
// pass skips the fix step.
//
//contract:runbook
type Review struct {
	// A later step that is not a review. One fix step serves one review.
	Fix string `json:"fix" contract:"ref=StepID"`
	// The fix rounds. 0: gaps pauses the run at once.
	Rounds int `json:"rounds" contract:"minimum=0 maximum=5"`
}

//contract:runbook
type RunbookStep struct {
	ID   string `json:"id" contract:"ref=StepID"`
	Name string `json:"name" contract:"minLength=1"`
	// An OverSire agent name of Settings › Agents, for example claude-max.
	Agent string `json:"agent" contract:"minLength=1"`
	// The first prompt of the session. Placeholders: {key} {url} {title} {item} {workspace} {project} {round}
	// {notes} {group} {worktree} {done}. {group} is the worktree group of the item, .wt/<key>; {worktree} is the
	// same.
	Prompt string `json:"prompt" contract:"minLength=1"`
	// The run waits at a gate for your approval before the step starts.
	PauseBefore bool    `json:"pauseBefore,omitempty"`
	Review      *Review `json:"review,omitempty"`
}

// In config.json runtime.runbooks. A run keeps a full copy.
//
//contract:runbook
type Runbook struct {
	ID    string        `json:"id" contract:"ref=StepID"`
	Name  string        `json:"name" contract:"minLength=1"`
	Steps []RunbookStep `json:"steps" contract:"minItems=1"`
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
