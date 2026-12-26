package adaptertest

import (
	"errors"
	"fmt"

	"github.com/oversire/cli/internal/core/event"
)

// EventRows checks each row against the event catalog, and refuses a repeated id.
func EventRows(ds []event.Draft) error {
	cat, err := event.LoadCatalog()
	if err != nil {
		return err
	}
	var problems []error
	seen := map[string]bool{}
	for _, d := range ds {
		for _, p := range cat.Problems(d) {
			problems = append(problems, fmt.Errorf("%s: %v", d.ID, p))
		}
		if seen[d.ID] {
			problems = append(problems, fmt.Errorf("%s: a repeated id", d.ID))
		}
		seen[d.ID] = true
	}
	return errors.Join(problems...)
}
