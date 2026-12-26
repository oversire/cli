package snap

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
)

const maxTitle = 60

// ticket is the text of a basket for a tracker, a person or an agent.
type ticket SnapBasket

func shots(n int) string {
	if n == 1 {
		return "1 screenshot"
	}
	return fmt.Sprintf("%d screenshots", n)
}

func (t ticket) title() string {
	about := ""
	for _, s := range t.Shots {
		if line, _, _ := strings.Cut(strings.TrimSpace(s.Note), "\n"); line != "" {
			about = line
			break
		}
	}
	if about == "" {
		about = cmp.Or(t.Shots[0].Title, t.Shots[0].App, t.Project)
	}
	return app.ClipWithEllipsis(strings.TrimSuffix("Snap basket · "+shots(len(t.Shots))+" · "+about, " · "), maxTitle)
}

// markdown is the body of the ticket. The pixel boxes are those of the attached pictures.
func (t ticket) markdown() string {
	blocks := []string{"Snap basket · " + shots(len(t.Shots)) +
		". Marks are boxes in pixels of the attached PNG, from the top-left corner."}
	for i, s := range t.Shots {
		n, whole, zoomed := i+1, area(s), zooms(s)
		facts := []string{fmt.Sprintf("%d × %d px", whole.W, whole.H)}
		if s.App != "" {
			facts = append(facts, s.App)
		}
		if s.Title != "" {
			facts = append(facts, `"`+s.Title+`"`)
		}
		also := []string{fmt.Sprintf("snap-%d-clean.png (no marks)", n)}
		for _, m := range zoomed {
			also = append(also, fmt.Sprintf("snap-%d-mark-%d.png (zoom of mark %d)", n, m+1, m+1))
		}
		blocks = append(blocks, fmt.Sprintf("### Shot %d · snap-%d.png", n, n), strings.Join(facts, " · "),
			"Also attached: "+strings.Join(also, ", "), cmp.Or(s.Note, "(no shot note)"))
		var marks []string
		for j, m := range s.Marks {
			line := fmt.Sprintf("- [%d] x %d, y %d, w %d, h %d px: %s", j+1, m.Rect.X-whole.X, m.Rect.Y-whole.Y, m.Rect.W, m.Rect.H,
				cmp.Or(strings.ReplaceAll(m.Note, "\n", " "), "(no note)"))
			if slices.Contains(zoomed, j) {
				line += fmt.Sprintf(" · zoom: snap-%d-mark-%d.png", n, j+1)
			}
			marks = append(marks, line)
		}
		if len(marks) > 0 {
			blocks = append(blocks, strings.Join(marks, "\n"))
		}
	}
	return strings.Join(blocks, "\n\n") + "\n"
}
