package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// CheckArgs finds an unknown name, a missing arg, a wrong type and a value that is not in the enum, also in the fields.
// MCP and item.batch use it. The other doors keep the checks of the methods, because an old app can send an arg that
// is gone.
func CheckArgs(args []ActionArg, input json.RawMessage) error {
	var v any = map[string]any{}
	if len(input) > 0 {
		dec := json.NewDecoder(bytes.NewReader(input))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return err
		}
	}
	return checkObject(args, v, "input", "")
}

func checkObject(args []ActionArg, v any, name, prefix string) error {
	m, ok := v.(map[string]any)
	if !ok && v != nil {
		return fmt.Errorf("%s must be an object.", name) //nolint:staticcheck // a person reads the text
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.ContainsFunc(args, func(a ActionArg) bool { return a.Name == k }) {
			return fmt.Errorf("Unknown arg %s.", prefix+k) //nolint:staticcheck // a person reads the text
		}
	}
	for _, a := range args {
		if m[a.Name] == nil {
			if a.Required {
				return fmt.Errorf("The arg %s is missing.", prefix+a.Name) //nolint:staticcheck // a person reads the text
			}
			continue
		}
		if err := checkValue(a, m[a.Name], prefix+a.Name); err != nil {
			return err
		}
	}
	return nil
}

func checkValue(a ActionArg, v any, name string) error { //nolint:gocyclo // one case for each arg type
	ok := false
	var list []any
	switch a.Type {
	case ArgString:
		var s string
		if s, ok = v.(string); ok {
			return checkEnum(a, s, name)
		}
	case ArgInt:
		var n json.Number
		if n, ok = v.(json.Number); ok {
			_, err := n.Int64()
			ok = err == nil
		}
	case ArgBool:
		_, ok = v.(bool)
	case ArgObject:
		if a.Fields != nil {
			return checkObject(a.Fields, v, name, name+".")
		}
		_, ok = v.(map[string]any)
	case ArgStrings:
		list, ok = v.([]any)
		for _, e := range list {
			s, text := e.(string)
			if !text {
				ok = false
			} else if err := checkEnum(a, s, name); err != nil {
				return err
			}
		}
	case ArgObjects:
		list, ok = v.([]any)
		for _, e := range list {
			one := a
			one.Type = ArgObject
			if e == nil {
				ok = false
			} else if err := checkValue(one, e, name); err != nil {
				return err
			}
		}
	}
	if !ok {
		return fmt.Errorf("The arg %s must be of type %s.", name, a.Type) //nolint:staticcheck // a person reads the text
	}
	return nil
}

func checkEnum(a ActionArg, s, name string) error {
	if len(a.Enum) > 0 && !slices.Contains(a.Enum, s) {
		return errors.New("The arg " + name + " must be one of: " + strings.Join(a.Enum, ", ") + ".")
	}
	return nil
}
