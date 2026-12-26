package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ReadLimit is the default byte limit of the data of a read action.
const ReadLimit = 24_000

// ClipData gives data of at most limit bytes as JSON. It cuts the end of the largest lists and of long texts and adds the
// field cut, for example "items: showing 40 of 212". A top-level list becomes {"items": [...], "cut": ...}.
func ClipData(data any, limit int) any {
	raw := JSONText(data)
	if len(raw) <= limit {
		return data
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return data
	}
	return clip(v, limit)
}

func clip(v any, limit int) any {
	if len(JSONText(v)) <= limit {
		return v
	}
	var o map[string]any
	switch x := v.(type) {
	case map[string]any:
		o = maps.Clone(x)
	case []any:
		o = map[string]any{"items": x}
	case string:
		return clipText(x, limit-8)
	default:
		return v
	}
	c := clippedObject{o: o, notes: map[string]string{}, counts: map[string]int{}}
	return c.fit(limit)
}

// clippedObject is an object that clip makes smaller, one field at a time.
type clippedObject struct {
	o      map[string]any
	notes  map[string]string // what each cut field lost
	counts map[string]int    // the first length of each cut list
}

func (c clippedObject) fit(limit int) any {
	for range 12 {
		c.note()
		size := len(JSONText(c.o)) + 48
		if size <= limit {
			return c.o
		}
		big, bigSize := c.largest()
		if bigSize == 0 {
			break
		}
		c.shrink(big, max(0, bigSize-(size-limit)))
	}
	c.note()
	if len(JSONText(c.o)) <= limit {
		return c.o
	}
	return map[string]any{"cut": fmt.Sprintf("The data is larger than %d bytes.", limit), "keys": slices.Sorted(maps.Keys(c.o))}
}

func (c clippedObject) note() {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(c.notes)) {
		parts = append(parts, c.notes[k])
	}
	if parts != nil {
		c.o["cut"] = strings.Join(parts, "; ")
	}
}

// largest gives the largest field that can shrink, and its size. The size 0 means that no field can shrink.
func (c clippedObject) largest() (big string, bigSize int) {
	for _, k := range slices.Sorted(maps.Keys(c.o)) {
		if n := len(JSONText(c.o[k])); k != "cut" && n > bigSize && canShrink(c.o[k]) {
			big, bigSize = k, n
		}
	}
	return big, bigSize
}

func (c clippedObject) shrink(big string, budget int) {
	switch x := c.o[big].(type) {
	case []any:
		if _, ok := c.counts[big]; !ok {
			c.counts[big] = len(x)
		}
		// The longest start that fits.
		n := longest(len(x)-1, func(n int) bool { return len(JSONText(x[:n])) <= budget })
		c.o[big], c.notes[big] = x[:n], fmt.Sprintf("%s: showing %d of %d", big, n, c.counts[big])
	case string:
		c.o[big], c.notes[big] = clipText(x, max(0, budget-8))+"…", big+": text cut"
	case map[string]any:
		c.o[big], c.notes[big] = clip(x, max(2, budget)), big+": cut"
	}
}

func canShrink(v any) bool {
	switch x := v.(type) {
	case []any:
		return len(x) > 0
	case string:
		return len(x) > 64
	case map[string]any:
		return len(x) > 0
	}
	return false
}

// clipText gives the start of s in at most limit bytes of JSON text. Whole characters only.
func clipText(s string, limit int) string {
	r := []rune(s)
	return string(r[:longest(len(r), func(n int) bool { return len(JSONText(string(r[:n]))) <= limit })])
}

// longest gives the largest n from 0 to most that fits. fits holds for each smaller n.
func longest(most int, fits func(int) bool) int {
	lo, hi := 0, most
	for lo < hi {
		if mid := (lo + hi + 1) / 2; fits(mid) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// JSONText gives the compact JSON of v, with no escapes for HTML.
func JSONText(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}
