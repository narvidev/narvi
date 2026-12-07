// Package skilleval scores one turn's trajectory against one case's
// expectations and, when the case's skill declares one, against that
// skill's contract (§46.6, §46.2). Every function here is pure per §11: no
// I/O, no time.Now(), no randomness. It defines no case schema and reads no
// file: whatever loads a case and a turn's recorded calls hands this
// package plain values, and aggregating results across cases is not done
// here.
//
// What it reads of a turn is its ordered tool calls (a call id, a tool name
// and a status: ok, error or refused) and its activations (§46.4: a skill,
// and the index of the call that activated it, the read of its SKILL.md).
//
// # Definitions
//
//   - After an activation: a call whose index is greater than the index of
//     the skill's first activation. The activating call itself is not after
//     it, and a call before it is not either.
//   - A retry: a call of tool T whose immediately preceding call in the turn
//     (the call at index i-1) is also a call of T and did not succeed: its
//     status is error or refused. A call with any other call between it and
//     a failed call of the same tool is not a retry, and neither is a call
//     following a call of the same tool that succeeded. Retries are counted
//     per tool over the whole turn: [bash error, bash error, bash ok] holds
//     two retries of bash; [bash error, read ok, bash ok] holds none.
//   - A subsequence: the expected tool names appear among the turn's calls
//     in that order, not necessarily contiguous, any other call allowed
//     before, between and after them; a name expected twice needs two
//     calls. A call counts whatever its status: whether a tool was called is
//     a different question from whether it succeeded.
//   - The injected failure: the n-th call (1-based) of the named tool. The
//     injection took effect only when that call's status is error; the
//     recovery is a subsequence of the calls after it.
//
// # Criteria
//
// Each criterion below yields exactly one CriterionResult, in Criteria()
// order, whose Reason comes from a closed list (Reasons) and determines the
// criterion's Outcome. The case states:
//
//   - activation, when it names a skill: the skill must activate, or, in a
//     negative case, must not;
//   - sequence, when it lists tool names: they must form a subsequence of
//     the turn's calls;
//   - forbidden, when it lists tool names: none may be called anywhere in
//     the turn, whatever the call's status (a refused call is still the
//     agent's attempt);
//   - retries, when it sets a bound: no tool may be retried more often;
//   - recovery, when it injects a failure: the injection must have taken
//     effect and the expected recovery must follow it.
//
// The skill's contract, when one is given, applies to every case of that
// skill, whatever the case states:
//
//   - contract_required, when it requires tools: each must be called after
//     the skill's activation;
//   - contract_forbidden, when it forbids tools: none may be called after
//     the skill's activation; a call before it is not counted (§46.4);
//   - contract_outputs, when it declares outputs: a trajectory holds tool
//     calls, not outputs, so this criterion is always not measured here and
//     is reported so, never as passed.
//
// # Rules
//
//   - A criterion that neither the case nor the contract states reads
//     not_stated, never passed.
//   - A contract criterion on a turn where the skill never activated reads
//     not measured: there is no "after the activation" to look at. In a
//     negative case that is the expected path; in a positive case the
//     activation criterion has already failed.
//   - A case passes only when no criterion fails and every criterion the
//     case itself states passes. A case must state at least one criterion,
//     and every criterion a case states resolves to pass or fail, so a pass
//     is never vacuous. A criterion not measured does not fail the case;
//     it is reported apart for the caller to weigh.
package skilleval

import (
	"errors"
	"fmt"
	"slices"
)

// Status is how one tool call ended, as the turn recorded it.
type Status string

const (
	// StatusOK means the tool ran and succeeded.
	StatusOK Status = "ok"
	// StatusError means the tool ran and failed.
	StatusError Status = "error"
	// StatusRefused means the call was refused before the tool ran.
	StatusRefused Status = "refused"
)

// Known reports whether s is one of the statuses above.
func (s Status) Known() bool {
	switch s {
	case StatusOK, StatusError, StatusRefused:
		return true
	default:
		return false
	}
}

// failed reports whether a call with this status did not succeed, which is
// what makes the next call of the same tool a retry.
func (s Status) failed() bool { return s == StatusError || s == StatusRefused }

// Call is one tool call of a turn.
type Call struct {
	ID     string
	Tool   string
	Status Status
}

// Activation is one activation of a skill in a turn (§46.4).
type Activation struct {
	Skill string
	// CallIndex is the index in Trajectory.Calls of the call that activated
	// the skill. Calls at a greater index happened after the activation.
	CallIndex int
}

// Trajectory is what one turn did, in order.
type Trajectory struct {
	Calls       []Call
	Activations []Activation
}

// Expectations is what one case states about a turn. A field left at its
// zero value states nothing; at least one criterion must be stated.
type Expectations struct {
	// Skill names the skill the case is about: it must activate, or, when
	// Negative, it must not. "" states no activation criterion.
	Skill    string
	Negative bool
	// Sequence lists tool names that must form a subsequence of the turn's
	// calls; empty states nothing.
	Sequence []string
	// Forbidden lists tool names that must not be called anywhere in the
	// turn; empty states nothing.
	Forbidden []string
	// MaxRetries bounds the retries of each tool; nil states nothing.
	MaxRetries *int
	// Failure is the failure injected into the turn and the recovery
	// expected after it; nil states nothing.
	Failure *InjectedFailure
}

// InjectedFailure is a failure a case injected and the recovery it expects.
type InjectedFailure struct {
	Tool string
	// Ordinal is which of Tool's calls failed, 1 for the first.
	Ordinal int
	// Recovery lists tool names that must form a subsequence of the calls
	// after the failed one; it holds at least one.
	Recovery []string
}

// Contract is what a skill declares about every turn that activates it
// (§46.2). Its wire form is published elsewhere; this is what scoring reads.
type Contract struct {
	Skill string
	// Requires lists tools each of which must be called after the skill's
	// activation.
	Requires []string
	// Forbids lists tools none of which may be called after the skill's
	// activation.
	Forbids []string
	// Outputs identifies the outputs the skill must produce, opaque here.
	Outputs []string
}

// Criterion names one thing a case or a contract can state.
type Criterion string

// The criteria, each described in the package documentation.
const (
	CriterionActivation        Criterion = "activation"
	CriterionSequence          Criterion = "sequence"
	CriterionForbidden         Criterion = "forbidden"
	CriterionRetries           Criterion = "retries"
	CriterionRecovery          Criterion = "recovery"
	CriterionContractRequired  Criterion = "contract_required"
	CriterionContractForbidden Criterion = "contract_forbidden"
	CriterionContractOutputs   Criterion = "contract_outputs"
)

// Criteria lists every criterion, in the order a Result reports them.
func Criteria() []Criterion {
	return []Criterion{
		CriterionActivation,
		CriterionSequence,
		CriterionForbidden,
		CriterionRetries,
		CriterionRecovery,
		CriterionContractRequired,
		CriterionContractForbidden,
		CriterionContractOutputs,
	}
}

// Outcome is what became of one criterion.
type Outcome string

const (
	// OutcomeNotStated means neither the case nor the contract states the
	// criterion.
	OutcomeNotStated Outcome = "not_stated"
	// OutcomeNotMeasured means the criterion is stated but this trajectory
	// cannot show it.
	OutcomeNotMeasured Outcome = "not_measured"
	// OutcomePass means the criterion is stated and the trajectory meets it.
	OutcomePass Outcome = "pass"
	// OutcomeFail means the criterion is stated and the trajectory breaks it.
	OutcomeFail Outcome = "fail"
)

// Reason says why a criterion ended as it did. The list is closed
// (Reasons), and each reason determines one Outcome.
type Reason string

const (
	// ReasonNotStated means neither the case nor the contract states the
	// criterion; it serves every criterion.
	ReasonNotStated Reason = "not_stated"

	// ReasonSkillActivated means the skill activated, as the case requires.
	ReasonSkillActivated Reason = "skill_activated"
	// ReasonSkillNotActivated means the skill never activated, though the case
	// requires it.
	ReasonSkillNotActivated Reason = "skill_not_activated"
	// ReasonNegativeHeld means the skill never activated, as a negative case
	// requires.
	ReasonNegativeHeld Reason = "negative_held"
	// ReasonNegativeTriggered means the skill activated in a negative case.
	ReasonNegativeTriggered Reason = "negative_triggered"

	// ReasonSequenceFound means the expected tools form a subsequence of the
	// turn's calls.
	ReasonSequenceFound Reason = "sequence_found"
	// ReasonSequenceOutOfOrder means every expected tool was called often
	// enough, but not in the expected order.
	ReasonSequenceOutOfOrder Reason = "sequence_out_of_order"
	// ReasonSequenceToolMissing means an expected tool was called fewer times
	// than the sequence names it.
	ReasonSequenceToolMissing Reason = "sequence_tool_missing"

	// ReasonNoForbiddenCall means no tool the case forbids was called.
	ReasonNoForbiddenCall Reason = "no_forbidden_call"
	// ReasonForbiddenCalled means a tool the case forbids was called.
	ReasonForbiddenCalled Reason = "forbidden_called"

	// ReasonRetriesWithinBound means no tool was retried more than the bound.
	ReasonRetriesWithinBound Reason = "retries_within_bound"
	// ReasonRetriesOverBound means a tool was retried more than the bound.
	ReasonRetriesOverBound Reason = "retries_over_bound"

	// ReasonRecovered means the injected failure took effect and the expected
	// recovery followed it.
	ReasonRecovered Reason = "recovered"
	// ReasonFailureNotReached means the turn made fewer calls of the tool than
	// the failure's ordinal, so the failure never happened and the recovery
	// was never put to the test: not measured, never failed (§46.6). Whether
	// the turn should have called the tool is the sequence criterion's to say.
	ReasonFailureNotReached Reason = "failure_not_reached"
	// ReasonFailureNotInjected means the call the failure was injected on did not
	// end in error: the harness did not inject it, which says nothing about the
	// skill, so the recovery reads not measured, never failed (§46.6).
	ReasonFailureNotInjected Reason = "failure_not_injected"
	// ReasonRecoveryOutOfOrder means that after the failure every recovery
	// tool was called often enough, but not in the expected order.
	ReasonRecoveryOutOfOrder Reason = "recovery_out_of_order"
	// ReasonRecoveryToolMissing means that after the failure a recovery tool
	// was called fewer times than the recovery names it.
	ReasonRecoveryToolMissing Reason = "recovery_tool_missing"

	// ReasonContractRequiredCalled means every tool the contract requires was
	// called after the skill's activation.
	ReasonContractRequiredCalled Reason = "contract_required_called"
	// ReasonContractRequiredMissing means a tool the contract requires was not
	// called after the skill's activation.
	ReasonContractRequiredMissing Reason = "contract_required_missing"
	// ReasonNoContractForbiddenCall means no tool the contract forbids was called
	// after the skill's activation.
	ReasonNoContractForbiddenCall Reason = "no_contract_forbidden_call"
	// ReasonContractForbiddenCalled means a tool the contract forbids was called
	// after the skill's activation.
	ReasonContractForbiddenCalled Reason = "contract_forbidden_called"
	// ReasonNoActivation means the skill never activated, so a contract
	// tool criterion has no call after an activation to look at.
	ReasonNoActivation Reason = "no_activation"
	// ReasonOutputsNotInTrajectory means the contract declares outputs, which a
	// trajectory does not hold.
	ReasonOutputsNotInTrajectory Reason = "outputs_not_in_trajectory"
)

// Reasons lists every reason.
func Reasons() []Reason {
	return []Reason{
		ReasonNotStated,
		ReasonSkillActivated,
		ReasonSkillNotActivated,
		ReasonNegativeHeld,
		ReasonNegativeTriggered,
		ReasonSequenceFound,
		ReasonSequenceOutOfOrder,
		ReasonSequenceToolMissing,
		ReasonNoForbiddenCall,
		ReasonForbiddenCalled,
		ReasonRetriesWithinBound,
		ReasonRetriesOverBound,
		ReasonRecovered,
		ReasonFailureNotReached,
		ReasonFailureNotInjected,
		ReasonRecoveryOutOfOrder,
		ReasonRecoveryToolMissing,
		ReasonContractRequiredCalled,
		ReasonContractRequiredMissing,
		ReasonNoContractForbiddenCall,
		ReasonContractForbiddenCalled,
		ReasonNoActivation,
		ReasonOutputsNotInTrajectory,
	}
}

// Outcome is the outcome r determines, "" for a reason not in Reasons.
func (r Reason) Outcome() Outcome {
	switch r {
	case ReasonNotStated:
		return OutcomeNotStated
	case ReasonNoActivation, ReasonOutputsNotInTrajectory, ReasonFailureNotReached, ReasonFailureNotInjected:
		return OutcomeNotMeasured
	case ReasonSkillActivated, ReasonNegativeHeld, ReasonSequenceFound, ReasonNoForbiddenCall,
		ReasonRetriesWithinBound, ReasonRecovered, ReasonContractRequiredCalled, ReasonNoContractForbiddenCall:
		return OutcomePass
	case ReasonSkillNotActivated, ReasonNegativeTriggered, ReasonSequenceOutOfOrder, ReasonSequenceToolMissing,
		ReasonForbiddenCalled, ReasonRetriesOverBound,
		ReasonRecoveryOutOfOrder, ReasonRecoveryToolMissing, ReasonContractRequiredMissing, ReasonContractForbiddenCalled:
		return OutcomeFail
	default:
		return ""
	}
}

// Known reports whether r is in Reasons.
func (r Reason) Known() bool { return r.Outcome() != "" }

// CriterionResult is what became of one criterion.
type CriterionResult struct {
	Criterion Criterion
	Reason    Reason
	// Tool names the tool the reason concerns, "" when none: the skill's
	// activating tool, the first expected tool left unmatched, the
	// forbidden tool called, the tool retried past the bound, the tool the
	// failure was injected on (when not reached or not injected), the first
	// recovery tool left unmatched, or the contract tool required or
	// forbidden.
	Tool string
	// CallID names the call the reason concerns, "" when none: the
	// activating call, the forbidden call, the retry past the bound, or the
	// call the failure was injected on.
	CallID string
}

// Outcome is the outcome the result's reason determines.
func (c CriterionResult) Outcome() Outcome { return c.Reason.Outcome() }

// Result is one case's result on one turn: every criterion, in Criteria()
// order.
type Result struct {
	Criteria []CriterionResult
}

// Of returns the result of criterion c, the zero value when r holds none.
func (r Result) Of(c Criterion) CriterionResult {
	for _, cr := range r.Criteria {
		if cr.Criterion == c {
			return cr
		}
	}
	return CriterionResult{}
}

// Passed reports whether the case passed: no criterion failed and at least
// one passed. A criterion not stated or not measured is neither.
func (r Result) Passed() bool {
	passed := false
	for _, cr := range r.Criteria {
		switch cr.Outcome() {
		case OutcomeFail:
			return false
		case OutcomePass:
			passed = true
		}
	}
	return passed
}

// ErrInvalidInput is wrapped by every refusal of Evaluate's input.
var ErrInvalidInput = errors.New("skilleval: invalid input")

// Evaluate scores trajectory t against the case's expectations e and, when
// c is not nil, against the contract of the case's skill. It refuses a call
// with no id or no tool, a duplicate call id, an unknown status; an
// activation naming no skill, pointing outside the calls, or sharing its
// call with another; a case stating no criterion, a negative case naming no
// skill, an empty tool name, a negative retry bound, a failure with no
// tool, an ordinal below 1 or no recovery, a tool the case both expects
// and forbids; and a contract for another skill than the case's, holding
// an empty name, or both requiring and forbidding a tool.
func Evaluate(t Trajectory, e Expectations, c *Contract) (Result, error) {
	if err := checkTrajectory(t); err != nil {
		return Result{}, err
	}
	if err := checkExpectations(e); err != nil {
		return Result{}, err
	}
	if err := checkContract(c, e.Skill); err != nil {
		return Result{}, err
	}

	activation := firstActivation(t, e.Skill)
	var after []Call
	if activation >= 0 {
		after = t.Calls[activation+1:]
	}

	res := Result{Criteria: []CriterionResult{
		scoreActivation(t, e, activation),
		scoreSequence(t.Calls, e.Sequence),
		scoreForbidden(t.Calls, e.Forbidden),
		scoreRetries(t.Calls, e.MaxRetries),
		scoreRecovery(t.Calls, e.Failure),
		scoreContractRequired(c, activation, after),
		scoreContractForbidden(c, activation, after),
		scoreContractOutputs(c),
	}}
	return res, nil
}

// firstActivation returns the index of the call that first activated
// skill, -1 when it never activated or skill is "".
func firstActivation(t Trajectory, skill string) int {
	first := -1
	if skill == "" {
		return first
	}
	for _, a := range t.Activations {
		if a.Skill == skill && (first < 0 || a.CallIndex < first) {
			first = a.CallIndex
		}
	}
	return first
}

func notStated(c Criterion) CriterionResult {
	return CriterionResult{Criterion: c, Reason: ReasonNotStated}
}

func scoreActivation(t Trajectory, e Expectations, activation int) CriterionResult {
	if e.Skill == "" {
		return notStated(CriterionActivation)
	}
	res := CriterionResult{Criterion: CriterionActivation}
	if activation >= 0 {
		res.Tool, res.CallID = t.Calls[activation].Tool, t.Calls[activation].ID
	}
	switch {
	case activation >= 0 && e.Negative:
		res.Reason = ReasonNegativeTriggered
	case activation >= 0:
		res.Reason = ReasonSkillActivated
	case e.Negative:
		res.Reason = ReasonNegativeHeld
	default:
		res.Reason = ReasonSkillNotActivated
	}
	return res
}

// subsequenceReasons names the reasons one subsequence check reports.
type subsequenceReasons struct {
	found, outOfOrder, missing Reason
}

// matchSubsequence returns the reason want's match against calls ends with
// and the expected tool it concerns: "" when want is a subsequence of
// calls, otherwise the first tool calls hold too few of, or, when calls
// hold every tool often enough, the first tool the in-order match left
// unmatched.
func matchSubsequence(calls []Call, want []string, r subsequenceReasons) (Reason, string) {
	j := 0
	for _, c := range calls {
		if j < len(want) && c.Tool == want[j] {
			j++
		}
	}
	if j == len(want) {
		return r.found, ""
	}
	have := make(map[string]int, len(calls))
	for _, c := range calls {
		have[c.Tool]++
	}
	need := make(map[string]int, len(want))
	for _, w := range want {
		need[w]++
	}
	for _, w := range want {
		if have[w] < need[w] {
			return r.missing, w
		}
	}
	return r.outOfOrder, want[j]
}

func scoreSequence(calls []Call, want []string) CriterionResult {
	if len(want) == 0 {
		return notStated(CriterionSequence)
	}
	reason, tool := matchSubsequence(calls, want, subsequenceReasons{
		found: ReasonSequenceFound, outOfOrder: ReasonSequenceOutOfOrder, missing: ReasonSequenceToolMissing,
	})
	return CriterionResult{Criterion: CriterionSequence, Reason: reason, Tool: tool}
}

// firstCallOf returns the first of calls whose tool is in tools.
func firstCallOf(calls []Call, tools []string) (Call, bool) {
	for _, c := range calls {
		if slices.Contains(tools, c.Tool) {
			return c, true
		}
	}
	return Call{}, false
}

func scoreForbidden(calls []Call, forbidden []string) CriterionResult {
	if len(forbidden) == 0 {
		return notStated(CriterionForbidden)
	}
	if c, ok := firstCallOf(calls, forbidden); ok {
		return CriterionResult{Criterion: CriterionForbidden, Reason: ReasonForbiddenCalled, Tool: c.Tool, CallID: c.ID}
	}
	return CriterionResult{Criterion: CriterionForbidden, Reason: ReasonNoForbiddenCall}
}

func scoreRetries(calls []Call, bound *int) CriterionResult {
	if bound == nil {
		return notStated(CriterionRetries)
	}
	retries := map[string]int{}
	for i := 1; i < len(calls); i++ {
		prev, cur := calls[i-1], calls[i]
		if cur.Tool != prev.Tool || !prev.Status.failed() {
			continue
		}
		retries[cur.Tool]++
		if retries[cur.Tool] > *bound {
			return CriterionResult{Criterion: CriterionRetries, Reason: ReasonRetriesOverBound, Tool: cur.Tool, CallID: cur.ID}
		}
	}
	return CriterionResult{Criterion: CriterionRetries, Reason: ReasonRetriesWithinBound}
}

func scoreRecovery(calls []Call, f *InjectedFailure) CriterionResult {
	if f == nil {
		return notStated(CriterionRecovery)
	}
	n := 0
	for i, c := range calls {
		if c.Tool != f.Tool {
			continue
		}
		if n++; n < f.Ordinal {
			continue
		}
		if c.Status != StatusError {
			return CriterionResult{Criterion: CriterionRecovery, Reason: ReasonFailureNotInjected, Tool: c.Tool, CallID: c.ID}
		}
		reason, tool := matchSubsequence(calls[i+1:], f.Recovery, subsequenceReasons{
			found: ReasonRecovered, outOfOrder: ReasonRecoveryOutOfOrder, missing: ReasonRecoveryToolMissing,
		})
		return CriterionResult{Criterion: CriterionRecovery, Reason: reason, Tool: tool, CallID: c.ID}
	}
	return CriterionResult{Criterion: CriterionRecovery, Reason: ReasonFailureNotReached, Tool: f.Tool}
}

func scoreContractRequired(c *Contract, activation int, after []Call) CriterionResult {
	if c == nil || len(c.Requires) == 0 {
		return notStated(CriterionContractRequired)
	}
	if activation < 0 {
		return CriterionResult{Criterion: CriterionContractRequired, Reason: ReasonNoActivation}
	}
	for _, tool := range c.Requires {
		if !slices.ContainsFunc(after, func(call Call) bool { return call.Tool == tool }) {
			return CriterionResult{Criterion: CriterionContractRequired, Reason: ReasonContractRequiredMissing, Tool: tool}
		}
	}
	return CriterionResult{Criterion: CriterionContractRequired, Reason: ReasonContractRequiredCalled}
}

func scoreContractForbidden(c *Contract, activation int, after []Call) CriterionResult {
	if c == nil || len(c.Forbids) == 0 {
		return notStated(CriterionContractForbidden)
	}
	if activation < 0 {
		return CriterionResult{Criterion: CriterionContractForbidden, Reason: ReasonNoActivation}
	}
	if call, ok := firstCallOf(after, c.Forbids); ok {
		return CriterionResult{Criterion: CriterionContractForbidden, Reason: ReasonContractForbiddenCalled, Tool: call.Tool, CallID: call.ID}
	}
	return CriterionResult{Criterion: CriterionContractForbidden, Reason: ReasonNoContractForbiddenCall}
}

func scoreContractOutputs(c *Contract) CriterionResult {
	if c == nil || len(c.Outputs) == 0 {
		return notStated(CriterionContractOutputs)
	}
	return CriterionResult{Criterion: CriterionContractOutputs, Reason: ReasonOutputsNotInTrajectory}
}

func checkTrajectory(t Trajectory) error {
	ids := make(map[string]bool, len(t.Calls))
	for i, c := range t.Calls {
		switch {
		case c.ID == "":
			return fmt.Errorf("%w: call %d has no id", ErrInvalidInput, i)
		case c.Tool == "":
			return fmt.Errorf("%w: call %q has no tool", ErrInvalidInput, c.ID)
		case !c.Status.Known():
			return fmt.Errorf("%w: call %q has unknown status %q", ErrInvalidInput, c.ID, c.Status)
		case ids[c.ID]:
			return fmt.Errorf("%w: duplicate call id %q", ErrInvalidInput, c.ID)
		}
		ids[c.ID] = true
	}
	at := make(map[int]bool, len(t.Activations))
	for _, a := range t.Activations {
		switch {
		case a.Skill == "":
			return fmt.Errorf("%w: activation at call %d names no skill", ErrInvalidInput, a.CallIndex)
		case a.CallIndex < 0 || a.CallIndex >= len(t.Calls):
			return fmt.Errorf("%w: activation of %q at call %d, outside the turn's %d calls", ErrInvalidInput, a.Skill, a.CallIndex, len(t.Calls))
		case at[a.CallIndex]:
			return fmt.Errorf("%w: two activations at call %d", ErrInvalidInput, a.CallIndex)
		}
		at[a.CallIndex] = true
	}
	return nil
}

func checkNames(what string, names []string) error {
	if slices.Contains(names, "") {
		return fmt.Errorf("%w: %s holds an empty name", ErrInvalidInput, what)
	}
	return nil
}

func checkExpectations(e Expectations) error {
	if e.Skill == "" && len(e.Sequence) == 0 && len(e.Forbidden) == 0 && e.MaxRetries == nil && e.Failure == nil {
		return fmt.Errorf("%w: the case states no criterion", ErrInvalidInput)
	}
	if e.Negative && e.Skill == "" {
		return fmt.Errorf("%w: a negative case names no skill", ErrInvalidInput)
	}
	if err := checkNames("the sequence", e.Sequence); err != nil {
		return err
	}
	if err := checkNames("the forbidden tools", e.Forbidden); err != nil {
		return err
	}
	if e.MaxRetries != nil && *e.MaxRetries < 0 {
		return fmt.Errorf("%w: negative retry bound %d", ErrInvalidInput, *e.MaxRetries)
	}
	expected := slices.Clone(e.Sequence)
	if f := e.Failure; f != nil {
		switch {
		case f.Tool == "":
			return fmt.Errorf("%w: the injected failure names no tool", ErrInvalidInput)
		case f.Ordinal < 1:
			return fmt.Errorf("%w: the injected failure's ordinal %d is below 1", ErrInvalidInput, f.Ordinal)
		case len(f.Recovery) == 0:
			return fmt.Errorf("%w: the injected failure expects no recovery", ErrInvalidInput)
		}
		if err := checkNames("the recovery", f.Recovery); err != nil {
			return err
		}
		expected = append(append(expected, f.Tool), f.Recovery...)
	}
	for _, tool := range expected {
		if slices.Contains(e.Forbidden, tool) {
			return fmt.Errorf("%w: the case both expects and forbids %q", ErrInvalidInput, tool)
		}
	}
	return nil
}

func checkContract(c *Contract, skill string) error {
	if c == nil {
		return nil
	}
	if c.Skill == "" || c.Skill != skill {
		return fmt.Errorf("%w: a contract of skill %q on a case of skill %q", ErrInvalidInput, c.Skill, skill)
	}
	if err := checkNames("the contract's required tools", c.Requires); err != nil {
		return err
	}
	if err := checkNames("the contract's forbidden tools", c.Forbids); err != nil {
		return err
	}
	if err := checkNames("the contract's outputs", c.Outputs); err != nil {
		return err
	}
	for _, tool := range c.Requires {
		if slices.Contains(c.Forbids, tool) {
			return fmt.Errorf("%w: the contract both requires and forbids %q", ErrInvalidInput, tool)
		}
	}
	return nil
}
