package addedmodel

import "slices"

// Verdict is what one probe turn proved (technical plan §45.3, decision
// 15), read from persisted facts only, never from a message's text.
type Verdict string

// The turn verdicts.
const (
	// VerdictPassed: the turn completed with at least one step priced
	// above 0 and, for the first turn, a tool call that succeeded.
	VerdictPassed Verdict = "passed"
	// VerdictUnpriced: the turn completed with no priced step and at least
	// one unpriced one: pi computed no cost from the entry. Unpriced steps
	// beside a priced one do not make a turn unpriced: a priced model's
	// message that never finished is recorded unpriced.
	VerdictUnpriced Verdict = "unpriced"
	// VerdictRefused: the turn failed with a provider's diagnostic, or
	// with the runtime's typed refusal of its model or effort.
	VerdictRefused Verdict = "refused"
	// VerdictNoToolCall: the first turn completed and priced, with no tool
	// call that succeeded.
	VerdictNoToolCall Verdict = "no_tool_call"
	// VerdictInconclusive: anything else -- cancelled, interrupted, never
	// started, past its deadline, a lost sandbox, a guard's refusal, a
	// completed turn with no step at all.
	VerdictInconclusive Verdict = "inconclusive"
)

// The runtime's typed refusals a turn's end carries
// (execution_complete.refusal, contracts 1.44.0).
const (
	RefusalModelRefused     = "model_refused"
	RefusalEffortNotApplied = "effort_not_applied"
)

// The probe's own reasons beside the turn verdicts: why a probe failed
// before or after its turns, or was inconclusive.
const (
	// ReasonNoRuntimeVersion: a turn recorded no runtime version, so the
	// probe proves nothing about any pin.
	ReasonNoRuntimeVersion = "no_runtime_version"
	// ReasonNoDeploymentCredential: the probe repository resolves no
	// deployment credential of a kind pi accepts for the provider; no
	// session was created.
	ReasonNoDeploymentCredential = "no_deployment_credential"
	// ReasonRepositoryRefused: the probe repository is not one this
	// deployment serves; no session was created.
	ReasonRepositoryRefused = "repository_refused"
	// ReasonTurnInconclusive: a turn proved nothing either way.
	ReasonTurnInconclusive = "turn_inconclusive"
	// ReasonMixedRuntimeVersions: the turns ran on two pins.
	ReasonMixedRuntimeVersions = "mixed_runtime_versions"
	// ReasonDeadline: the probe ran past AddedModelProbeDeadline.
	ReasonDeadline = "deadline"
	// ReasonSessionNotCreated: the probe's session could not be created
	// for a reason that may pass (a rollout gate, say).
	ReasonSessionNotCreated = "session_not_created"
)

// TurnFacts is what a probe turn's verdict reads: plain values the runner
// reads from the turn's row, its cost rows and its events.
type TurnFacts struct {
	// First is the probe's first turn, at the default effort, the one
	// asked for a read-only tool call.
	First bool
	// Status is the turn's status: completed, failed, cancelled, or one
	// still open.
	Status string
	// PricedSteps is how many of its steps were priced above 0, and
	// UnpricedSteps how many were recorded with no price.
	PricedSteps, UnpricedSteps int
	// ProviderDiagnostic is whether its end carried a provider's
	// diagnostic.
	ProviderDiagnostic bool
	// Refusal is its end's typed refusal, "" for none or a value this
	// release does not name.
	Refusal string
	// ToolCallSucceeded is whether a tool call of its main lane got a
	// result that is not an error, between its dispatch and its end.
	ToolCallSucceeded bool
	// RuntimeName and RuntimeVersion are what its dispatch recorded, ""
	// for none.
	RuntimeName, RuntimeVersion string
}

// TurnVerdict is what f proved, by decision 15's rules.
func TurnVerdict(f TurnFacts) Verdict {
	switch f.Status {
	case "completed":
		switch {
		case f.PricedSteps > 0 && f.First && !f.ToolCallSucceeded:
			return VerdictNoToolCall
		case f.PricedSteps > 0:
			return VerdictPassed
		case f.UnpricedSteps > 0:
			return VerdictUnpriced
		}
	case "failed":
		if f.ProviderDiagnostic || f.Refusal == RefusalModelRefused || f.Refusal == RefusalEffortNotApplied {
			return VerdictRefused
		}
	}
	return VerdictInconclusive
}

// ProbeTurn is one turn of a probe: the effort it ran at and its facts.
type ProbeTurn struct {
	Effort string
	Facts  TurnFacts
}

// Outcome is a probe's verdict.
type Outcome struct {
	// State is ProbePassed, ProbeFailed or ProbeInconclusive.
	State ProbeState
	// Reason is a failed probe's verdict, or why it was inconclusive; ""
	// when it passed.
	Reason string
	// Kept is a passed probe's efforts whose turn passed, in pi's order;
	// Removed every other declared effort, with its turn's verdict.
	Kept    []string
	Removed map[string]Verdict
	// RuntimeName and RuntimeVersion are its turns' single runtime, ""
	// when they recorded none or two.
	RuntimeName, RuntimeVersion string
}

// ProbeVerdict is the verdict of a probe whose turns are turns, in the
// order they ran (the first at defaultEffort), over declared (decision
// 16): a turn for each declared effort, or it is inconclusive; any
// inconclusive turn makes it inconclusive; a turn with no runtime version
// fails it, two versions make it inconclusive; the first turn refused as a
// model, or no turn passed, fails it with the first turn's verdict; the
// first turn priced with no tool call fails it; otherwise it passes,
// keeping the efforts whose turn passed. The default effort may be among
// the removed: Status then reads default_removed.
func ProbeVerdict(turns []ProbeTurn, declared []string, defaultEffort string) Outcome {
	if len(turns) == 0 || len(turns) != len(declared) || turns[0].Effort != defaultEffort {
		return Outcome{State: ProbeInconclusive, Reason: ReasonTurnInconclusive}
	}
	verdicts := make([]Verdict, len(turns))
	for i, t := range turns {
		if !slices.Contains(declared, t.Effort) {
			return Outcome{State: ProbeInconclusive, Reason: ReasonTurnInconclusive}
		}
		f := t.Facts
		f.First = i == 0
		verdicts[i] = TurnVerdict(f)
		if verdicts[i] == VerdictInconclusive {
			return Outcome{State: ProbeInconclusive, Reason: ReasonTurnInconclusive}
		}
	}

	var name, version string
	for i, t := range turns {
		if t.Facts.RuntimeVersion == "" {
			return Outcome{State: ProbeFailed, Reason: ReasonNoRuntimeVersion}
		}
		if i == 0 {
			name, version = t.Facts.RuntimeName, t.Facts.RuntimeVersion
			continue
		}
		if t.Facts.RuntimeVersion != version {
			return Outcome{State: ProbeInconclusive, Reason: ReasonMixedRuntimeVersions}
		}
	}

	first := verdicts[0]
	if (first == VerdictRefused && turns[0].Facts.Refusal == RefusalModelRefused) || !slices.Contains(verdicts, VerdictPassed) {
		return Outcome{State: ProbeFailed, Reason: string(first), RuntimeName: name, RuntimeVersion: version}
	}
	if first == VerdictNoToolCall {
		return Outcome{State: ProbeFailed, Reason: string(VerdictNoToolCall), RuntimeName: name, RuntimeVersion: version}
	}

	out := Outcome{State: ProbePassed, Removed: map[string]Verdict{}, RuntimeName: name, RuntimeVersion: version}
	passed := map[string]bool{}
	for i, t := range turns {
		if verdicts[i] == VerdictPassed {
			passed[t.Effort] = true
		} else {
			out.Removed[t.Effort] = verdicts[i]
		}
	}
	for _, e := range efforts {
		if passed[e] {
			out.Kept = append(out.Kept, e)
		}
	}
	return out
}
