package wire

// Values of ProjectLook.Mark.
const (
	MarkImage  = "image"
	MarkEmoji  = "emoji"
	MarkLetter = "letter"
)

// ProjectLook is how a project shows (project-look.json ProjectLook).
type ProjectLook struct {
	Mark   string `json:"mark"`
	Emoji  string `json:"emoji,omitempty"`
	Color  string `json:"color,omitempty"` // #RRGGBB of the letter; empty: the page picks one
	Hidden bool   `json:"hidden,omitempty"`
	Muted  bool   `json:"muted,omitempty"`
	Rev    string `json:"rev,omitempty"` // changes with the image
}
