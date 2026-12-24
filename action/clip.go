package action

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

// Clip gives data of at most limit bytes as JSON. It cuts the end of the largest lists and of long texts and adds the
// field cut, for example "items: showing 40 of 212". A top-level list becomes {"items": [...], "cut": ...}.
func Clip(data any, limit int) any {
	raw := jsonText(data)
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
	if len(jsonText(v)) <= limit {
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
	notes, counts := map[string]string{}, map[string]int{}
	note := func() {
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(notes)) {
			parts = append(parts, notes[k])
		}
		if parts != nil {
			o["cut"] = strings.Join(parts, "; ")
		}
	}
	for range 12 {
		note()
		size := len(jsonText(o)) + 48
		if size <= limit {
			return o
		}
		big, bigSize := "", 0
		for _, k := range slices.Sorted(maps.Keys(o)) {
			if n := len(jsonText(o[k])); k != "cut" && n > bigSize && canShrink(o[k]) {
				big, bigSize = k, n
			}
		}
		if bigSize == 0 {
			break
		}
		budget := max(0, bigSize-(size-limit))
		switch x := o[big].(type) {
		case []any:
			if _, ok := counts[big]; !ok {
				counts[big] = len(x)
			}
			// The longest start that fits.
			n := longest(len(x)-1, func(n int) bool { return len(jsonText(x[:n])) <= budget })
			o[big], notes[big] = x[:n], fmt.Sprintf("%s: showing %d of %d", big, n, counts[big])
		case string:
			o[big], notes[big] = clipText(x, max(0, budget-8))+"…", big+": text cut"
		case map[string]any:
			o[big], notes[big] = clip(x, max(2, budget)), big+": cut"
		}
	}
	note()
	if len(jsonText(o)) <= limit {
		return o
	}
	return map[string]any{"cut": fmt.Sprintf("The data is larger than %d bytes.", limit), "keys": slices.Sorted(maps.Keys(o))}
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
	return string(r[:longest(len(r), func(n int) bool { return len(jsonText(string(r[:n]))) <= limit })])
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

// jsonText gives the compact JSON of v, with no escapes for HTML.
func jsonText(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}
