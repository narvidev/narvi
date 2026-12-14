package turn_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/turn"
)

// TestClassifyStepCost covers every edge of the rule (technical plan
// §25.15): a positive figure is priced whatever the tokens; tokens with a
// figure of none, zero or below are unpriced, whichever of input or output
// counted them; no tokens with zero is a true $0; no tokens with none or a
// negative figure records nothing. Cached tokens never reach the rule: it
// takes input and output only, so a cache-only step at $0 is the "no
// tokens, zero" case, a priced $0 (sessionactor's step-cost tests send
// one through the handler).
func TestClassifyStepCost(t *testing.T) {
	t.Parallel()

	usd := func(v float64) *float64 { return &v }
	cases := []struct {
		name          string
		input, output int
		usd           *float64
		want          turn.StepPricing
	}{
		{name: "tokens, positive", input: 10, output: 20, usd: usd(0.42), want: turn.StepPriced},
		{name: "tokens, a sub-cent figure", input: 1, output: 0, usd: usd(0.000001), want: turn.StepPriced},
		{name: "tokens, null (pi's unpriced model)", input: 10, output: 20, usd: nil, want: turn.StepUnpriced},
		{name: "tokens, zero (OpenCode's unpriced model)", input: 10, output: 20, usd: usd(0), want: turn.StepUnpriced},
		{name: "tokens, negative", input: 10, output: 20, usd: usd(-0.5), want: turn.StepUnpriced},
		{name: "input tokens only, zero", input: 7, output: 0, usd: usd(0), want: turn.StepUnpriced},
		{name: "output tokens only, null", input: 0, output: 7, usd: nil, want: turn.StepUnpriced},
		{name: "no tokens, positive", input: 0, output: 0, usd: usd(0.10), want: turn.StepPriced},
		{name: "no tokens, zero (a true $0)", input: 0, output: 0, usd: usd(0), want: turn.StepPriced},
		{name: "no tokens, null", input: 0, output: 0, usd: nil, want: turn.StepNothing},
		{name: "no tokens, negative", input: 0, output: 0, usd: usd(-0.5), want: turn.StepNothing},
		{name: "negative token counts are no tokens", input: -3, output: -1, usd: usd(0), want: turn.StepPriced},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := turn.ClassifyStepCost(tc.input, tc.output, tc.usd); got != tc.want {
				t.Errorf("ClassifyStepCost(%d, %d, %v) = %v, want %v", tc.input, tc.output, deref(tc.usd), got, tc.want)
			}
		})
	}
}

func TestStepPricing_String(t *testing.T) {
	t.Parallel()
	for p, want := range map[turn.StepPricing]string{
		turn.StepNothing:  "nothing",
		turn.StepPriced:   "priced",
		turn.StepUnpriced: "unpriced",
	} {
		if got := p.String(); got != want {
			t.Errorf("StepPricing(%d).String() = %q, want %q", int(p), got, want)
		}
	}
}

func deref(v *float64) any {
	if v == nil {
		return "null"
	}
	return *v
}
