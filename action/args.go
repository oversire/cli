package action

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Check finds an unknown name, a missing arg, a wrong type and a value that is not in the enum, also in the fields.
// MCP and item.batch use it. The other doors keep the checks of the methods, because an old app can send an arg that
// is gone.
func Check(args []Arg, input json.RawMessage) error {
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

func checkObject(args []Arg, v any, name, prefix string) error {
	m, ok := v.(map[string]any)
	if !ok && v != nil {
		return fmt.Errorf("%s must be an object.", name)
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.ContainsFunc(args, func(a Arg) bool { return a.Name == k }) {
			return fmt.Errorf("Unknown arg %s.", prefix+k)
		}
	}
	for _, a := range args {
		if m[a.Name] == nil {
			if a.Required {
				return fmt.Errorf("The arg %s is missing.", prefix+a.Name)
			}
			continue
		}
		if err := checkValue(a, m[a.Name], prefix+a.Name); err != nil {
			return err
		}
	}
	return nil
}

func checkValue(a Arg, v any, name string) error {
	ok := false
	var list []any
	switch a.Type {
	case String:
		var s string
		if s, ok = v.(string); ok {
			return checkEnum(a, s, name)
		}
	case Int:
		var n json.Number
		if n, ok = v.(json.Number); ok {
			_, err := n.Int64()
			ok = err == nil
		}
	case Bool:
		_, ok = v.(bool)
	case Object:
		if a.Fields != nil {
			return checkObject(a.Fields, v, name, name+".")
		}
		_, ok = v.(map[string]any)
	case Strings:
		list, ok = v.([]any)
		for _, e := range list {
			s, text := e.(string)
			if !text {
				ok = false
			} else if err := checkEnum(a, s, name); err != nil {
				return err
			}
		}
	case Objects:
		list, ok = v.([]any)
		for _, e := range list {
			one := a
			one.Type = Object
			if e == nil {
				ok = false
			} else if err := checkValue(one, e, name); err != nil {
				return err
			}
		}
	}
	if !ok {
		return fmt.Errorf("The arg %s must be of type %s.", name, a.Type)
	}
	return nil
}

func checkEnum(a Arg, s, name string) error {
	if len(a.Enum) > 0 && !slices.Contains(a.Enum, s) {
		return errors.New("The arg " + name + " must be one of: " + strings.Join(a.Enum, ", ") + ".")
	}
	return nil
}
