package verify

import "context"

// noSampler gives no CPU time. Output alone cannot tell a silent test from a hang, so Windows has no stall mark.
type noSampler struct{}

func newCPUSampler() CPUSampler { return noSampler{} }

func (noSampler) Sample(context.Context, []int) (map[int]TreeCPU, error) { return nil, errNoSampler }
