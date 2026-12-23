// Package docs makes the mirror docs from the reads of the daemon (OVERSIRE-1244).
// The keys and the doc ids are those of mirror_docs.swift and MirrorCodec in the app.
package docs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"time"

	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// version is MirrorCodec.version.
const version = 1

// ProjectSnapshot is the body of a project doc. Items is empty there: each item has its own doc.
type ProjectSnapshot struct {
	poll.TrackerRead
	Fields []Field `json:"fields"`
	Me     string  `json:"me,omitempty"`
	MeID   string  `json:"meId,omitempty"`
}

type Field struct {
	ID      string                  `json:"id"`
	Name    string                  `json:"name"`
	Options []provider.StatusOption `json:"options"`
}

// PRs is the body of a prs doc. Ended holds the pull requests that merged or closed in the last 24 hours.
type PRs struct {
	PRs   []provider.ChangeRequest `json:"prs"`
	Ended []provider.ChangeRequest `json:"ended,omitempty"`
}

// Make gives the doc of a body: sorted keys, dates in UTC cut to milliseconds, SHA-256 hash.
func Make(kind wire.MirrorKind, id string, body any) (wire.MirrorDoc, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return wire.MirrorDoc{}, err
	}
	// A map has sorted keys. A number stays as it is.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return wire.MirrorDoc{}, err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cutDates(v)); err != nil {
		return wire.MirrorDoc{}, err
	}
	b := bytes.TrimSuffix(out.Bytes(), []byte("\n"))
	sum := sha256.Sum256(b)
	return wire.MirrorDoc{Kind: kind, ID: id, V: version, Hash: hex.EncodeToString(sum[:]), At: time.Now().UTC(), Body: b}, nil
}

// longDate is a time that Go writes and the app can fail to read: over three decimals, or an offset.
var longDate = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{4,}(Z|[+-]\d\d:\d\d)|(\.\d+)?[+-]\d\d:\d\d)$`)

func cutDates(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = cutDates(e)
		}
	case []any:
		for i, e := range x {
			x[i] = cutDates(e)
		}
	case string:
		if longDate.MatchString(x) {
			if t, err := time.Parse(time.RFC3339Nano, x); err == nil {
				return t.UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano)
			}
		}
	}
	return v
}

// list gives [] for nil: the app does not make these lists optional.
func list[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
