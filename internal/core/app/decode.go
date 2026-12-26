package app

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// Decode decodes data into v and fails on fields that the contract does not know.
func Decode(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return fmt.Errorf("wire: data after the JSON value")
	}
	return nil
}

// Clip gives s, or its first n runes when s is longer.
func Clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// ClipWithEllipsis gives s, or its first n-1 runes and "…" when s is longer than n runes. n must be 1 or more.
func ClipWithEllipsis(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// RandomHex gives n random bytes as 2n hex characters.
func RandomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b) // crypto/rand.Read never fails
	return hex.EncodeToString(b)
}

// ChangedFields gives the json names of the fields of the struct a that differ from the same fields of b, in field order.
// The key and the stamp of the writer are not in the list. An empty slice, an empty map and a nil one are the same.
func ChangedFields(a, b any) []string {
	va, vb := reflect.Indirect(reflect.ValueOf(a)), reflect.Indirect(reflect.ValueOf(b))
	out := []string{}
	for i := 0; i < va.NumField(); i++ {
		name, _, _ := strings.Cut(va.Type().Field(i).Tag.Get("json"), ",")
		switch name {
		case "", "-", "id", "name", "updatedAt", "updatedBy":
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
