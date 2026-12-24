package modelcatalog

import (
	"context"
	"strings"

	"github.com/narvidev/narvi/internal/domain/modelrelay"
)

// RelayModel is the model named name, "provider/model", as the model relay
// prices it (technical plan §45.5): the generated catalogue's, or the model
// added in Settings under that name while it is active at r.Pin. A model
// that is neither, or that has no price, comes back with no price, which the
// relay refuses. An added model comes with no context window and no output
// limit: they are what an administrator declared, not the provider's word,
// so no bound may rest on them.
func (r Resolver) RelayModel(ctx context.Context, rows AddedReader, name string) (modelrelay.Model, error) {
	provider, id, _ := strings.Cut(name, "/")
	out := modelrelay.Model{ID: id}
	if m, listed := PiModelOf(provider, id); listed {
		out.ContextWindow, out.MaxOutputTokens = int64(m.ContextWindow), int64(m.MaxTokens)
		if m.Cost == nil {
			return out, nil
		}
		out.Prices.Input, out.Prices.Output = usdMicros(m.Cost.Input), usdMicros(m.Cost.Output)
		out.Prices.CacheRead, out.Prices.CacheWrite = usdMicros(m.Cost.CacheRead), usdMicros(m.Cost.CacheWrite)
		for _, t := range m.Cost.Tiers {
			tier := modelrelay.Tier{InputTokensAbove: int64(t.InputTokensAbove)}
			tier.Prices.Input, tier.Prices.Output = usdMicros(t.Input), usdMicros(t.Output)
			tier.Prices.CacheRead, tier.Prices.CacheWrite = usdMicros(t.CacheRead), usdMicros(t.CacheWrite)
			out.Tiers = append(out.Tiers, tier)
		}
		return out, nil
	}
	stored, found, err := rows.AddedModel(ctx, provider, id)
	if err != nil {
		return modelrelay.Model{}, err
	}
	if !found {
		return out, nil
	}
	if _, active, _ := r.Serving(stored); active {
		out.Prices = stored.Row.Prices
	}
	return out, nil
}
