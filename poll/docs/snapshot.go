// Package docs keeps the documents that the daemon makes from its reads of the vendors (OVERSIRE-1244).
package docs

import (
	"bytes"
	"encoding/json"
	"regexp"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/provider"
)

// The body of a project doc is in internal/tracker/source.
type (
	ProjectSnapshot = source.ProjectSnapshot
	Field           = source.Field
)

// PRs is the body of a prs doc. Ended holds the pull requests that merged or closed in the last 24 hours.
type PRs struct {
	PRs   []provider.ChangeRequest `json:"prs"`
	Ended []provider.ChangeRequest `json:"ended,omitempty"`
}

// encode gives the body of a doc: sorted keys, dates in UTC cut to milliseconds. An equal value gives equal bytes.
func encode(body any) (json.RawMessage, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	// A map has sorted keys. A number stays as it is.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cutDates(v)); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// longDate is a time with over three decimals or with an offset.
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

// list gives [] for nil: the readers do not make these lists optional.
func list[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
