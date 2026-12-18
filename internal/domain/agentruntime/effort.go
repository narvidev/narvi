package agentruntime

import (
	"slices"
	"strings"
)

// openCodeEffortEquivalents maps an OpenCode effort name to the level pi
// names the same thing by (technical plan §45.3, docs/DECISIONS.md). Every
// other OpenCode name is pi's too (minimal, low, medium, high, xhigh,
// max), so this is the whole table.
var openCodeEffortEquivalents = map[string]string{"none": "off"}

// EffortRefusal is why a model does not serve an effort: the effort as it
// was asked for (the empty string included), the model, and the levels
// the model serves, in its catalogue's order.
type EffortRefusal struct {
	Effort string
	Model  string
	Levels []string
}

// ResolveEffort is the one rule for what an effort name means on a model
// whose levels are levels (a closed catalogue's: pi's generated variants,
// or the efforts a model added in Settings serves): requested nil names
// the model's default level, defaultLevel; a name levels lists passes as
// is; an OpenCode name whose equivalent levels lists is translated to it;
// anything else, the empty string included, is refused, naming the
// effort, the model and the levels it serves. Pure: the dispatch gate,
// every entry, the sandbox agent and the engine's driver read an effort
// through it, so no two places disagree on what a name means. A level is
// never clamped to a nearby one.
func ResolveEffort(model string, levels []string, requested *string, defaultLevel string) (string, EffortRefusal, bool) {
	if requested == nil {
		return defaultLevel, EffortRefusal{}, false
	}
	effort := *requested
	if effort != "" && slices.Contains(levels, effort) {
		return effort, EffortRefusal{}, false
	}
	if equivalent, ok := openCodeEffortEquivalents[effort]; ok && slices.Contains(levels, equivalent) {
		return equivalent, EffortRefusal{}, false
	}
	return "", EffortRefusal{Effort: effort, Model: model, Levels: slices.Clone(levels)}, true
}

// Why is the refusal's reason, naming the effort and the levels the model
// serves, with neither the model nor the runtime: what a refusal that
// names them its own way follows them with.
func (r EffortRefusal) Why() string {
	served := "no effort"
	if len(r.Levels) > 0 {
		served = strings.Join(r.Levels, ", ")
	}
	return "it does not serve the effort " + effortName(r.Effort) + " (it serves " + served + ")"
}

// effortName is an effort as a message shows it: in backquotes, the empty
// string as "".
func effortName(effort string) string {
	if effort == "" {
		return `""`
	}
	return "`" + effort + "`"
}
