package wire

import (
	"reflect"
	"strings"
)

// changeSkip are the json names that a change never lists: the key and the stamp of the writer.
var changeSkip = map[string]bool{"id": true, "name": true, "updatedAt": true, "updatedBy": true}

// ChangedFields gives the json names of the fields of the struct a that differ from the same fields of b, in field order.
// An empty slice, an empty map and a nil one are the same.
func ChangedFields(a, b any) []string {
	va, vb := reflect.Indirect(reflect.ValueOf(a)), reflect.Indirect(reflect.ValueOf(b))
	out := []string{}
	for i := 0; i < va.NumField(); i++ {
		name, _, _ := strings.Cut(va.Type().Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" || changeSkip[name] {
			continue
		}
		x, y := va.Field(i), vb.Field(i)
		if empty(x) && empty(y) {
			continue
		}
		if !reflect.DeepEqual(x.Interface(), y.Interface()) {
			out = append(out, name)
		}
	}
	return out
}

func empty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Slice, reflect.Map:
		return v.Len() == 0
	}
	return v.IsZero()
}
