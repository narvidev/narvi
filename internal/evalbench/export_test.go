package evalbench

import "context"

// WithBeforeItem returns opts with a hook RunLive calls before it decides
// whether each item starts, given the run's context.
func WithBeforeItem(opts LiveOptions, f func(runCtx context.Context, caseID string)) LiveOptions {
	opts.beforeItem = f
	return opts
}
