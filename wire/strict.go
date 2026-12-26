package wire

import "github.com/oversire/cli/internal/core/app"

// Decode decodes data into v and fails on fields that the contract does not know.
var Decode = app.Decode

// The pure value functions are in internal/core/app.
func Clip(s string, n int) string             { return app.Clip(s, n) }
func ClipWithEllipsis(s string, n int) string { return app.ClipWithEllipsis(s, n) }
func RandomHex(n int) string                  { return app.RandomHex(n) }
func ChangedFields(a, b any) []string         { return app.ChangedFields(a, b) }
