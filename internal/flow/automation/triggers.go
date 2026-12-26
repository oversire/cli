package automation

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/queue"
)

// heldRows writes one queue.held row for each entry of a project with autopilot on that waits, when the reason is new.
// The queue job of the home adds the items of the triggers (queue.Queue.Absorb).
func (p *Pilot) heldRows(ctx context.Context) error {
	last := map[string]string{} // key → the reason of its last row
	if err := p.d.Memory.Load("held", &last); err != nil {
		return err
	}
	records, _, err := p.d.Switch.Records()
	if err != nil || !p.d.Owns() {
		return err
	}
	lanes, err := p.d.Queue.Lanes()
	if err != nil {
		return err
	}
	held := map[string]string{}
	for _, lane := range lanes {
		if records[lane.Project].Mode != "on" || len(lane.Entries) == 0 {
			continue
		}
		pick, err := p.d.Queue.Next(ctx, lane.Project)
		for _, e := range lane.Entries {
			reason := pick.Holds[e.Key]
			switch {
			case err != nil || reason == "Reads the relations…":
				reason = last[e.Key] // not known now
			case reason != "" && reason != last[e.Key]:
				raw, _ := json.Marshal(map[string]string{"lane": lane.Project, "reason": reason}) // a map of strings
				key := strings.ToUpper(e.Key)
				p.d.Rows.Add(ctx, event.Draft{ID: "queue:held:" + key + ":" + strconv.FormatInt(p.d.Now().UnixNano(), 10),
					Kind: queue.KindQueueHeld, At: p.d.Now(), ActorType: event.ActorSystem, Actor: "queue", Via: "daemon",
					Item: key, Project: lane.Identifier, Summary: reason, Payload: raw})
			}
			if reason != "" {
				held[e.Key] = reason
			}
		}
	}
	if maps.Equal(held, last) {
		return nil
	}
	return p.d.Memory.Save("held", held)
}
