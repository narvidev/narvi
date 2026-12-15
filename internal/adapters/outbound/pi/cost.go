package pi

import (
	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/piruntime"
)

// usage is pi's per-message usage: an assistant message's, a compaction
// summary's, a usage entry's. Never a session total (get_session_stats is
// cumulative and never read).
type usage struct {
	Input       int `json:"input"`
	Output      int `json:"output"`
	CacheRead   int `json:"cacheRead"`
	CacheWrite  int `json:"cacheWrite"`
	TotalTokens int `json:"totalTokens"`
	Cost        *struct {
		Total *float64 `json:"total"`
	} `json:"cost"`
}

// tokens reports whether any token was counted.
func (u usage) tokens() int {
	return u.Input + u.Output + u.CacheRead + u.CacheWrite
}

// priced reports whether provider/model has a price pi computes its cost
// from: listed by pi's generated catalogue with a price, or, for a model
// it does not list, declared among added, the turn's models, whose entry
// is always priced (piruntime.ModelsFile refuses an input or output price
// not above zero). A model the catalogue lists unpriced (cost null: a
// price pi's data holds as zero or below), or that neither the catalogue
// nor added holds, is never priced, since pi-ai's zero price for it must
// not read as free (docs/DECISIONS.md).
func priced(provider, model string, added []piruntime.ModelEntry) bool {
	for _, p := range modelcatalog.PiCatalog().Providers {
		if p.ID != provider {
			continue
		}
		for _, m := range p.Models {
			if m.ID == model {
				return m.Cost != nil
			}
		}
	}
	for _, m := range added {
		if m.Provider == provider && m.ID == model {
			return true
		}
	}
	return false
}

// stepCost is the wire cost of one usage report: input and output tokens,
// cached from cache reads, and usd from pi's own cost.total, pi-ai having
// applied the model's tiers. usd is null when the model is not priced
// (priced, added the turn's declared models), when pi reports no total,
// and when unreported is set: an aborted or errored message reporting zero
// tokens, or spend recorded from a message that never ended (decision 18).
func stepCost(u usage, provider, model string, unreported bool, added []piruntime.ModelEntry) sandboxws.StepFinishCost {
	cached := u.CacheRead
	cost := sandboxws.StepFinishCost{
		Tokens: sandboxws.StepFinishCostTokens{Input: u.Input, Output: u.Output, Cached: &cached},
	}
	if unreported || u.Cost == nil || u.Cost.Total == nil || !priced(provider, model, added) {
		return cost
	}
	usd := *u.Cost.Total
	cost.Usd = &usd
	return cost
}

// endedWithoutUsage reports whether an assistant message's usage is not a
// report of spend: an aborted or errored message whose usage counts no
// token, which pi reports when the provider never answered.
func endedWithoutUsage(stopReason string, u usage) bool {
	return (stopReason == "aborted" || stopReason == "error") && u.tokens() == 0
}
