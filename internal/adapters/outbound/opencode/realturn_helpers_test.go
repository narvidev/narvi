package opencode

import (
	"context"
	"fmt"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// catalogPriced reports whether OpenCode's pinned catalogue
// (modelcatalog.Catalog, the embedded opencode_snapshot.json: no network)
// gives providerID/modelID an input or output price above zero. A model it
// lists at zero for both, or does not list, has no price here.
func catalogPriced(providerID, modelID string) bool {
	for _, p := range modelcatalog.Catalog() {
		if p.ID != providerID {
			continue
		}
		for _, m := range p.Models {
			if m.ID == modelID {
				return m.Cost.Input > 0 || m.Cost.Output > 0
			}
		}
	}
	return false
}

// checkPricedStep is §25.15's pinned-binary rule for one step_finish from
// a real turn, given whether the model that ran the step has a price in
// OpenCode's pinned catalogue (catalogPriced). It reads the step through
// the control plane's own rule (turn.ClassifyStepCost), so it judges the
// step exactly as the record will.
//
//   - A priced model: a step that counted input or output tokens must
//     carry a cost above zero. A zero is OpenCode no longer pricing a model
//     the catalogue prices; a missing cost is the "cost" field no longer
//     arriving. Either would leave the session's spend cap blind to real
//     spend, so either fails.
//   - A model with no price: OpenCode reports its steps at zero, and that
//     is not a failure. The step with tokens must instead be classified
//     unpriced -- recorded as such, never as $0. A cost above zero there
//     fails too: the catalogue and the binary disagree on the model's
//     price.
//
// A step with no tokens may carry zero or nothing on either: nothing was
// spent.
func checkPricedStep(tb testing.TB, v sandboxws.StepFinish, modelPriced bool) {
	tb.Helper()
	usd := (*float64)(v.Cost.Usd)
	if v.Cost.Tokens.Input <= 0 && v.Cost.Tokens.Output <= 0 {
		return
	}
	pricing := turn.ClassifyStepCost(v.Cost.Tokens.Input, v.Cost.Tokens.Output, usd)
	cost := "none"
	if usd != nil {
		cost = fmt.Sprint(*usd)
	}
	switch {
	case modelPriced && pricing != turn.StepPriced:
		tb.Errorf("step_finish %s counted %d input and %d output tokens at a cost of %s on a model the pinned "+
			"catalogue prices: it must carry a cost above zero, or the control plane records it as unpriced and "+
			"the session's spend cap never sees it (technical plan §25.15)", v.StepId, v.Cost.Tokens.Input, v.Cost.Tokens.Output, cost)
	case !modelPriced && pricing != turn.StepUnpriced:
		tb.Errorf("step_finish %s counted %d input and %d output tokens at a cost of %s on a model the pinned "+
			"catalogue does not price: it is classified %s, want unpriced -- the catalogue and the binary "+
			"disagree on the model's price (technical plan §25.15)", v.StepId, v.Cost.Tokens.Input, v.Cost.Tokens.Output, cost, pricing)
	}
}

// stepModels maps every assistant message of the conversation to whether
// the model that ran it has a price in the pinned catalogue: a
// step_finish carries its enclosing message's id, and the message records
// the model that actually ran it (openCodeMessageInfo).
func stepModels(ctx context.Context, t *testing.T, a *Adapter, conversationID string) map[string]bool {
	t.Helper()
	entries, err := a.fetchFinalMessages(ctx, conversationID)
	if err != nil {
		t.Fatalf("GET /session/%s/message: %v", conversationID, err)
	}
	out := map[string]bool{}
	for _, e := range entries {
		if e.Info.Role != "assistant" {
			continue
		}
		priced := catalogPriced(e.Info.ProviderID, e.Info.ModelID)
		t.Logf("message %s ran on %s/%s, priced in the pinned catalogue: %v", e.Info.ID, e.Info.ProviderID, e.Info.ModelID, priced)
		out[e.Info.ID] = priced
	}
	return out
}

// errorRecorder is a testing.TB that records the errors reported to it,
// so checkPricedStep's verdict can be read without failing the test that
// drives it. Only Helper and Errorf are implemented; the embedded nil TB
// makes any other call panic, which would be a change to the helper this
// test should notice.
type errorRecorder struct {
	testing.TB
	errors []string
}

func (r *errorRecorder) Helper() {}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// TestCheckPricedStep drives the pinned-binary rule over every shape a
// step_finish's cost can take, on a priced model and on one with no
// price, with no provider: TestRealTurn_PlainTextPrompt is what applies
// it to a real turn, and it is skipped wherever no provider is
// configured, CI included.
func TestCheckPricedStep(t *testing.T) {
	t.Parallel()

	usd := func(v float64) sandboxws.StepFinishCostUsd { return &v }
	cases := []struct {
		name          string
		modelPriced   bool
		input, output int
		usd           sandboxws.StepFinishCostUsd
		wantError     bool
	}{
		{name: "priced model, tokens at a positive cost", modelPriced: true, input: 10, output: 20, usd: usd(0.0004)},
		{name: "priced model, tokens at zero", modelPriced: true, input: 10, output: 20, usd: usd(0), wantError: true},
		{name: "priced model, tokens at no cost (the field stopped arriving)", modelPriced: true, input: 10, output: 20, usd: nil, wantError: true},
		{name: "priced model, tokens at a negative cost", modelPriced: true, input: 10, output: 20, usd: usd(-0.01), wantError: true},
		{name: "priced model, output tokens alone at zero", modelPriced: true, input: 0, output: 3, usd: usd(0), wantError: true},
		{name: "priced model, no tokens at zero", modelPriced: true, usd: usd(0)},
		{name: "priced model, no tokens at no cost", modelPriced: true, usd: nil},
		{name: "model with no price, tokens at zero (OpenCode's report)", input: 10, output: 20, usd: usd(0)},
		{name: "model with no price, tokens at no cost", input: 10, output: 20, usd: nil},
		{name: "model with no price, tokens at a positive cost (catalogue and binary disagree)", input: 10, output: 20, usd: usd(0.0004), wantError: true},
		{name: "model with no price, no tokens at zero", usd: usd(0)},
		{name: "model with no price, no tokens at no cost", usd: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &errorRecorder{}
			checkPricedStep(rec, sandboxws.StepFinish{
				Type: "step_finish", StepId: "step-1",
				Cost: sandboxws.StepFinishCost{
					Tokens: sandboxws.StepFinishCostTokens{Input: tc.input, Output: tc.output},
					Usd:    tc.usd,
				},
			}, tc.modelPriced)
			if got := len(rec.errors) > 0; got != tc.wantError {
				t.Errorf("checkPricedStep reported %q, want an error: %v", rec.errors, tc.wantError)
			}
		})
	}
}

// TestCatalogPriced reads the pinned catalogue as checkPricedStep's caller
// does: a model with an input or an output price above zero is priced --
// an input price alone is enough -- and one listed at zero for both, one
// asked for under a provider that does not list it, and one not listed
// are not. The cases are drawn from the catalogue itself, so the test
// names no model and holds as the snapshot is refreshed, as long as it
// keeps one model of each kind.
func TestCatalogPriced(t *testing.T) {
	t.Parallel()
	type ref struct{ provider, model string }
	var both, inputOnly, none *ref
	for _, p := range modelcatalog.Catalog() {
		for _, m := range p.Models {
			r := &ref{p.ID, m.ID}
			switch {
			case both == nil && m.Cost.Input > 0 && m.Cost.Output > 0:
				both = r
			case inputOnly == nil && m.Cost.Input > 0 && m.Cost.Output <= 0:
				inputOnly = r
			case none == nil && m.Cost.Input <= 0 && m.Cost.Output <= 0:
				none = r
			}
		}
	}
	if both == nil || inputOnly == nil || none == nil {
		t.Fatalf("the pinned catalogue lacks a model priced on both sides (%v), on its input alone (%v) or on neither (%v): the cases below need one of each", both, inputOnly, none)
	}
	cases := []struct {
		name            string
		provider, model string
		want            bool
	}{
		{"priced on both sides", both.provider, both.model, true},
		{"priced on its input alone", inputOnly.provider, inputOnly.model, true},
		{"listed at zero for both", none.provider, none.model, false},
		{"a priced model under a provider that does not list it", "no-such-provider", both.model, false},
		{"not listed", both.provider, "no-such-model", false},
	}
	for _, tc := range cases {
		if got := catalogPriced(tc.provider, tc.model); got != tc.want {
			t.Errorf("%s: catalogPriced(%q, %q) = %v, want %v", tc.name, tc.provider, tc.model, got, tc.want)
		}
	}
}
