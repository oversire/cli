package plane

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// ref is an id of Plane: a string, a number, an object with id, or null.
type ref string

func (r *ref) UnmarshalJSON(b []byte) error {
	switch {
	case string(b) == "null":
		*r = ""
	case bytes.HasPrefix(b, []byte(`"`)):
		var s string
		err := json.Unmarshal(b, &s)
		*r = ref(s)
		return err
	case bytes.HasPrefix(b, []byte("{")):
		var o struct {
			ID ref `json:"id"`
		}
		err := json.Unmarshal(b, &o)
		*r = o.ID
		return err
	default:
		var n json.Number
		err := json.Unmarshal(b, &n)
		*r = ref(n)
		return err
	}
	return nil
}

// person is a user: an id, or an object with id and display_name.
type person struct {
	ID          ref
	DisplayName string
}

func (p *person) UnmarshalJSON(b []byte) error {
	if !bytes.HasPrefix(b, []byte("{")) {
		return p.ID.UnmarshalJSON(b)
	}
	var o struct {
		ID          ref    `json:"id"`
		DisplayName string `json:"display_name"`
	}
	err := json.Unmarshal(b, &o)
	p.ID, p.DisplayName = o.ID, o.DisplayName
	return err
}

// label is a label object. A plain id gives no name.
type label struct{ Name string }

func (l *label) UnmarshalJSON(b []byte) error {
	if !bytes.HasPrefix(b, []byte("{")) {
		return nil
	}
	type body label
	return json.Unmarshal(b, (*body)(l))
}

func labelNames(list []label) []string {
	out := []string{}
	for _, l := range list {
		if l.Name != "" {
			out = append(out, l.Name)
		}
	}
	return out
}

// parseTime gives the zero time for a text that is no time.
func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// parseDay reads a date as the local midnight of that day.
func parseDay(s string) time.Time {
	t, _ := time.ParseInLocation(time.DateOnly, s[:min(len(s), len(time.DateOnly))], time.Local)
	return t
}

// priority gives the name of a priority, "" for none.
func priority(s string) string {
	if s == "none" {
		return ""
	}
	return capital(s)
}

func capital(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
