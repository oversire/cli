package prices

import "github.com/oversire/cli/wire"

var builtInSince = "2026-11-01"

// AnthropicAPI is the built-in reference card. A store record with the same id replaces it.
var AnthropicAPI = wire.RateCard{
	ID: wire.BuiltInCard, Name: "Anthropic API", Provider: "anthropic", BaseModel: "claude-sonnet-5-5",
	Rows: []wire.RateRow{
		{Model: "claude-opus-5-5", ValidFrom: builtInSince, Input: 4, Output: 20, Write5m: 5, Write1h: 8, CacheRead: 0.2},
		{Model: "claude-sonnet-5-5", ValidFrom: builtInSince, Input: 2, Output: 10, Write5m: 2.5, Write1h: 4, CacheRead: 0.1},
		{Model: "claude-fable-5-2", ValidFrom: builtInSince, Input: 8, Output: 40, Write5m: 10, Write1h: 16, CacheRead: 0.2},
		{Model: "claude-haiku-5-5", ValidFrom: builtInSince, Input: 0.1, Output: 0.5, Write5m: 0.125, Write1h: 0.2, CacheRead: 0.01,
			Note: "write 5m, write 1h and cache read not checked"},
	},
}
