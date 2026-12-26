package work

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	twork "github.com/oversire/cli/internal/tracker/work"
)

const (
	recapKind   = "recap" // of the AI task and of the records of ai-outputs
	recapKeep   = 100
	recapBudget = 6000 // characters of the rows that the AI reads
	recapClip   = 140
)

// recapRecord is the body of a record of ai-outputs.
type recapRecord struct {
	twork.CatchRecap
	Choices []recapChoice `json:"choices"`
}

// recapChoice is a choice that an agent made alone.
type recapChoice struct {
	ID        string   `json:"id"`
	Text      string   `json:"text"`
	Event     string   `json:"event"` // the first row that it cites
	Key       string   `json:"key"`
	Reason    string   `json:"reason,omitempty"`
	IDs       []string `json:"ids"`
	Confirmed bool     `json:"confirmed,omitempty"`
}

// shortHash is the first 12 bytes of the SHA-256 of a text.
func shortHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:12])
}

// freshHash tells which rows a recap read.
func (t *tree) freshHash() string {
	ids := make([]string, len(t.fresh))
	for i, e := range t.fresh {
		ids[i] = e.ID
	}
	return shortHash(strings.Join(ids, "\n"))
}

func (c *CatchUps) record(t *tree) (rec recapRecord, ok bool) {
	hash, ok := c.d.Outputs.Body(recapKind, t.key, &rec)
	return rec, ok && len(t.fresh) > 0 && hash == t.freshHash()
}

// addRecap adds the AI text when it is of the current rows.
func (c *CatchUps) addRecap(t *tree, out *twork.CatchUp) {
	rec, ok := c.record(t)
	if !ok {
		return
	}
	out.Recap = &rec.CatchRecap
	for _, ch := range rec.Choices {
		if !ch.Confirmed {
			out.Pending = append(out.Pending, twork.CatchPending{Kind: twork.CatchPendingChoice, ID: ch.ID, Key: ch.Key, Event: ch.Event,
				Text: ch.Text, Reason: ch.Reason})
		}
	}
}

// Recap asks the AI for the text of the rows since the last look. A recap of the same rows stays.
func (c *CatchUps) Recap(ctx context.Context, key string) error {
	t, err := c.tree(ctx, key)
	if err != nil {
		return err
	}
	if len(t.fresh) == 0 {
		return app.Refuse(app.Conflict, "Nothing is new since your last look at %s.", t.key)
	}
	if _, ok := c.record(t); ok {
		return nil
	}
	res, err := c.d.AI.Run(ctx, ai.AITask{Schema: 1, ID: recapKind + ":" + t.key, Kind: recapKind, Input: t.recapInput()})
	if errors.Is(err, ai.ErrNotConfigured) {
		return app.Refuse(app.Conflict, "%s", err)
	}
	if err != nil {
		return app.Refuse(app.Unavailable, "The AI did not write the recap: %s", err)
	}
	rec, ok := t.parseRecap(res.Text)
	if !ok {
		return app.Refuse(app.Unavailable, "The AI reply had no recap.")
	}
	return c.d.Outputs.Put(recapKind, t.key, t.freshHash(), rec, recapKeep)
}

// Confirm marks one choice of the agent as confirmed.
func (c *CatchUps) Confirm(ctx context.Context, key, id string) error {
	it, err := c.item(ctx, key)
	if err != nil {
		return err
	}
	key = strings.ToUpper(it.Item.Key)
	var rec recapRecord
	hash, ok := c.d.Outputs.Body(recapKind, key, &rec)
	i := slices.IndexFunc(rec.Choices, func(ch recapChoice) bool { return ch.ID == id })
	if !ok || i < 0 {
		return app.Refuse(app.NotFound, "%s has no agent choice %q.", key, id)
	}
	rec.Choices[i].Confirmed = true
	return c.d.Outputs.Put(recapKind, key, hash, rec, recapKeep)
}

// recapInput gives compact rows, the newest kept when the budget is short. No payloads, no transcripts.
func (t *tree) recapInput() ai.AIInput {
	var lines []string
	size := 0
	for _, e := range slices.Backward(t.fresh) {
		summary := e.Summary
		if e.Private {
			summary = "(private)"
		}
		l := "[" + e.ID + "] " + e.At.UTC().Format(time.RFC3339) + " " + t.keyOf(e) + " " + e.Kind + " " + string(e.ActorType) + ":" + e.Actor + " " + summary
		if size += len([]rune(l)) + 1; size > recapBudget {
			break
		}
		lines = append(lines, l)
	}
	slices.Reverse(lines)
	return ai.AIInput{Text: strings.Join(lines, "\n"),
		Context: map[string]string{"key": t.key, "title": t.item.Item.Title, "since": t.since.UTC().Format(time.RFC3339)}}
}

// parseRecap reads the reply of the AI. An entry with no id of a fresh row is dropped.
func (t *tree) parseRecap(reply string) (recapRecord, bool) {
	type entry struct {
		Text   string `json:"text"`
		Reason string `json:"reason"`
		IDs    []any  `json:"ids"`
	}
	var in struct {
		Lines   []entry `json:"lines"`
		Decided []entry `json:"decided"`
		Choices []entry `json:"choices"`
	}
	raw, ok := ai.Object(reply)
	if !ok || json.Unmarshal(raw, &in) != nil {
		return recapRecord{}, false
	}
	rows := map[string]event.Record{}
	for _, e := range t.fresh {
		rows[e.ID] = e
	}
	list := func(entries []entry, n int, mark twork.CatchMark) []twork.CatchLine {
		out := []twork.CatchLine{}
		for _, e := range entries {
			line := twork.CatchLine{Mark: mark, Text: clipWords(strings.TrimSpace(e.Text), recapClip), Reason: strings.TrimSpace(e.Reason)}
			for _, v := range e.IDs {
				id, _ := v.(string)
				row, ok := rows[id]
				if !ok {
					continue
				}
				line.IDs = append(line.IDs, id)
				if line.At == nil || row.At.After(*line.At) {
					line.At = &row.At
				}
			}
			if line.Text != "" && len(line.IDs) > 0 && len(out) < n {
				out = append(out, line)
			}
		}
		return out
	}
	rec := recapRecord{CatchRecap: twork.CatchRecap{Lines: list(in.Lines, 3, twork.CatchNote), Decided: list(in.Decided, 4, twork.CatchYours),
		At: t.now.UTC().Truncate(time.Second)}, Choices: []recapChoice{}}
	for _, l := range list(in.Choices, 2, "") {
		rec.Choices = append(rec.Choices, recapChoice{ID: shortHash(l.Text), Text: l.Text, Reason: l.Reason, IDs: l.IDs,
			Event: l.IDs[0], Key: t.keyOf(rows[l.IDs[0]])})
	}
	return rec, true
}

// clipWords cuts the text at the last sentence end, else at the last word end, and adds "…".
func clipWords(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	head := runes[:n-1]
	for i := len(head) - 1; i > n/3; i-- {
		if strings.ContainsRune(".!?", head[i]) && (i == len(head)-1 || head[i+1] == ' ') {
			return string(head[:i+1])
		}
	}
	word := string(head)
	if i := strings.LastIndexByte(word, ' '); i >= 0 {
		word = word[:i]
	}
	return strings.Trim(word, " ,;:-") + "…"
}
