package wire

import "github.com/oversire/cli/internal/ai"

// The AI types of the contract are in internal/ai.
const AIJobSession = ai.AIJobSession

type (
	AIInput  = ai.AIInput
	AITask   = ai.AITask
	AIUsage  = ai.AIUsage
	AIResult = ai.AIResult
	AIKeySet = ai.AIKeySet
	AIOutput = ai.AIOutput
)
