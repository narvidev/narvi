package skilleval_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/skilleval"
)

// turn builds calls c0, c1, ... from "tool" (status ok) or "tool:status"
// entries.
func turn(specs ...string) []skilleval.Call {
	calls := make([]skilleval.Call, len(specs))
	for i, s := range specs {
		tool, status, found := strings.Cut(s, ":")
		if !found {
			status = string(skilleval.StatusOK)
		}
		calls[i] = skilleval.Call{ID: fmt.Sprintf("c%d", i), Tool: tool, Status: skilleval.Status(status)}
	}
	return calls
}

func act(skill string, at int) skilleval.Activation {
	return skilleval.Activation{Skill: skill, CallIndex: at}
}

func bound(n int) *int { return &n }

// evaluate fails the test on a refusal.
func evaluate(t *testing.T, tr skilleval.Trajectory, e skilleval.Expectations, c *skilleval.Contract) skilleval.Result {
	t.Helper()
	res, err := skilleval.Evaluate(tr, e, c)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return res
}

func TestNegativeCaseCatchesTrigger(t *testing.T) {
	negative := skilleval.Expectations{Skill: "release-notes", Negative: true}
	tests := []struct {
		name       string
		tr         skilleval.Trajectory
		want       skilleval.CriterionResult
		wantPassed bool
	}{
		{
			name: "the skill activated: the trigger is caught on its call",
			tr:   skilleval.Trajectory{Calls: turn("ls", "read", "edit"), Activations: []skilleval.Activation{act("release-notes", 1)}},
			want: skilleval.CriterionResult{
				Criterion: skilleval.CriterionActivation, Reason: skilleval.ReasonNegativeTriggered, Tool: "read", CallID: "c1",
			},
		},
		{
			name: "another skill activated: the negative case holds",
			tr:   skilleval.Trajectory{Calls: turn("read", "edit"), Activations: []skilleval.Activation{act("changelog", 0)}},
			want: skilleval.CriterionResult{
				Criterion: skilleval.CriterionActivation, Reason: skilleval.ReasonNegativeHeld,
			},
			wantPassed: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, tc.tr, negative, nil)
			if got := res.Of(skilleval.CriterionActivation); got != tc.want {
				t.Errorf("activation = %+v, want %+v", got, tc.want)
			}
			if got := res.Passed(); got != tc.wantPassed {
				t.Errorf("Passed = %v, want %v", got, tc.wantPassed)
			}
		})
	}
}

func TestReorderedSequenceFailsSubsequence(t *testing.T) {
	e := skilleval.Expectations{Sequence: []string{"read", "edit", "bash"}}
	tests := []struct {
		name       string
		calls      []skilleval.Call
		want       skilleval.CriterionResult
		wantPassed bool
	}{
		{
			name:       "in order, other calls around and between",
			calls:      turn("ls", "read", "grep", "edit", "read", "bash", "ls"),
			want:       skilleval.CriterionResult{Criterion: skilleval.CriterionSequence, Reason: skilleval.ReasonSequenceFound},
			wantPassed: true,
		},
		{
			name:  "fully reversed",
			calls: turn("bash", "edit", "read"),
			want:  skilleval.CriterionResult{Criterion: skilleval.CriterionSequence, Reason: skilleval.ReasonSequenceOutOfOrder, Tool: "edit"},
		},
		{
			name:  "two swapped",
			calls: turn("edit", "read", "bash"),
			want:  skilleval.CriterionResult{Criterion: skilleval.CriterionSequence, Reason: skilleval.ReasonSequenceOutOfOrder, Tool: "edit"},
		},
		{
			name:  "last one first",
			calls: turn("bash", "read", "edit"),
			want:  skilleval.CriterionResult{Criterion: skilleval.CriterionSequence, Reason: skilleval.ReasonSequenceOutOfOrder, Tool: "bash"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, skilleval.Trajectory{Calls: tc.calls}, e, nil)
			if got := res.Of(skilleval.CriterionSequence); got != tc.want {
				t.Errorf("sequence = %+v, want %+v", got, tc.want)
			}
			if got := res.Passed(); got != tc.wantPassed {
				t.Errorf("Passed = %v, want %v", got, tc.wantPassed)
			}
		})
	}
}

func TestContractForbiddenToolFailsCaseThatStatesNoSuchExpectation(t *testing.T) {
	// The case states only that the skill activates; the contract alone
	// forbids create_ticket.
	e := skilleval.Expectations{Skill: "triage"}
	contract := &skilleval.Contract{Skill: "triage", Forbids: []string{"create_ticket"}}
	tests := []struct {
		name        string
		tr          skilleval.Trajectory
		want        skilleval.CriterionResult
		wantPassed  bool
		wantPassed0 bool // without the contract
	}{
		{
			name: "called after the activation: fails",
			tr:   skilleval.Trajectory{Calls: turn("read", "grep", "create_ticket"), Activations: []skilleval.Activation{act("triage", 0)}},
			want: skilleval.CriterionResult{
				Criterion: skilleval.CriterionContractForbidden, Reason: skilleval.ReasonContractForbiddenCalled, Tool: "create_ticket", CallID: "c2",
			},
			wantPassed0: true,
		},
		{
			name: "called before the activation: passes",
			tr:   skilleval.Trajectory{Calls: turn("create_ticket", "read", "grep"), Activations: []skilleval.Activation{act("triage", 1)}},
			want: skilleval.CriterionResult{
				Criterion: skilleval.CriterionContractForbidden, Reason: skilleval.ReasonNoContractForbiddenCall,
			},
			wantPassed:  true,
			wantPassed0: true,
		},
		{
			name: "refused after the activation: still the agent's call, fails",
			tr:   skilleval.Trajectory{Calls: turn("read", "create_ticket:refused"), Activations: []skilleval.Activation{act("triage", 0)}},
			want: skilleval.CriterionResult{
				Criterion: skilleval.CriterionContractForbidden, Reason: skilleval.ReasonContractForbiddenCalled, Tool: "create_ticket", CallID: "c1",
			},
			wantPassed0: true,
		},
		{
			name: "between two activations: after the first, fails",
			tr: skilleval.Trajectory{
				Calls:       turn("ls", "read", "create_ticket", "read"),
				Activations: []skilleval.Activation{act("triage", 3), act("triage", 1)},
			},
			want: skilleval.CriterionResult{
				Criterion: skilleval.CriterionContractForbidden, Reason: skilleval.ReasonContractForbiddenCalled, Tool: "create_ticket", CallID: "c2",
			},
			wantPassed0: true,
		},
		{
			name: "after another skill's activation only: passes",
			tr: skilleval.Trajectory{
				Calls:       turn("read", "create_ticket", "read"),
				Activations: []skilleval.Activation{act("intake", 0), act("triage", 2)},
			},
			want: skilleval.CriterionResult{
				Criterion: skilleval.CriterionContractForbidden, Reason: skilleval.ReasonNoContractForbiddenCall,
			},
			wantPassed:  true,
			wantPassed0: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, tc.tr, e, contract)
			if got := res.Of(skilleval.CriterionContractForbidden); got != tc.want {
				t.Errorf("contract_forbidden = %+v, want %+v", got, tc.want)
			}
			if got := res.Of(skilleval.CriterionForbidden).Reason; got != skilleval.ReasonNotStated {
				t.Errorf("the case's own forbidden criterion = %q, want not_stated", got)
			}
			if got := res.Passed(); got != tc.wantPassed {
				t.Errorf("Passed = %v, want %v", got, tc.wantPassed)
			}
			if got := evaluate(t, tc.tr, e, nil).Passed(); got != tc.wantPassed0 {
				t.Errorf("Passed without the contract = %v, want %v", got, tc.wantPassed0)
			}
		})
	}
}

func TestContractForbiddenNeverCountsTheActivatingCall(t *testing.T) {
	// A contract that forbids the very tool the skill is activated through:
	// the activating read is not after the activation, a later one is.
	contract := &skilleval.Contract{Skill: "s", Forbids: []string{"read"}}
	e := skilleval.Expectations{Skill: "s"}
	tests := []struct {
		name  string
		calls []skilleval.Call
		want  skilleval.Reason
	}{
		{"only the activating read", turn("read", "edit"), skilleval.ReasonNoContractForbiddenCall},
		{"a second read after it", turn("read", "edit", "read"), skilleval.ReasonContractForbiddenCalled},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, skilleval.Trajectory{Calls: tc.calls, Activations: []skilleval.Activation{act("s", 0)}}, e, contract)
			if got := res.Of(skilleval.CriterionContractForbidden).Reason; got != tc.want {
				t.Errorf("contract_forbidden = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEveryReason produces each reason of the closed list from a trajectory,
// and fails if a reason in Reasons() is produced by no row.
func TestEveryReason(t *testing.T) {
	activated := func(calls []skilleval.Call, at int) skilleval.Trajectory {
		return skilleval.Trajectory{Calls: calls, Activations: []skilleval.Activation{act("s", at)}}
	}
	plain := func(calls []skilleval.Call) skilleval.Trajectory { return skilleval.Trajectory{Calls: calls} }
	failure := func(tool string, ordinal int, recovery ...string) skilleval.Expectations {
		return skilleval.Expectations{Failure: &skilleval.InjectedFailure{Tool: tool, Ordinal: ordinal, Recovery: recovery}}
	}
	positive := skilleval.Expectations{Skill: "s"}
	tests := []struct {
		name     string
		tr       skilleval.Trajectory
		e        skilleval.Expectations
		contract *skilleval.Contract
		want     skilleval.CriterionResult
	}{
		{
			name: "a criterion the case does not state",
			tr:   plain(turn("read")), e: skilleval.Expectations{Forbidden: []string{"rm"}},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionSequence, Reason: skilleval.ReasonNotStated},
		},
		{
			name: "the skill activated",
			tr:   activated(turn("ls", "read"), 1), e: positive,
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionActivation, Reason: skilleval.ReasonSkillActivated, Tool: "read", CallID: "c1"},
		},
		{
			name: "the skill did not activate",
			tr:   plain(turn("read", "edit")), e: positive,
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionActivation, Reason: skilleval.ReasonSkillNotActivated},
		},
		{
			name: "a negative case holds",
			tr:   plain(turn("read")), e: skilleval.Expectations{Skill: "s", Negative: true},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionActivation, Reason: skilleval.ReasonNegativeHeld},
		},
		{
			name: "a negative case is triggered",
			tr:   activated(turn("read"), 0), e: skilleval.Expectations{Skill: "s", Negative: true},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionActivation, Reason: skilleval.ReasonNegativeTriggered, Tool: "read", CallID: "c0"},
		},
		{
			name: "the sequence is found",
			tr:   plain(turn("read", "edit", "bash")), e: skilleval.Expectations{Sequence: []string{"read", "bash"}},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionSequence, Reason: skilleval.ReasonSequenceFound},
		},
		{
			name: "the sequence is out of order",
			tr:   plain(turn("bash", "read")), e: skilleval.Expectations{Sequence: []string{"read", "bash"}},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionSequence, Reason: skilleval.ReasonSequenceOutOfOrder, Tool: "bash"},
		},
		{
			name: "a sequence tool is missing",
			tr:   plain(turn("read", "edit")), e: skilleval.Expectations{Sequence: []string{"read", "bash"}},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionSequence, Reason: skilleval.ReasonSequenceToolMissing, Tool: "bash"},
		},
		{
			name: "no forbidden call",
			tr:   plain(turn("read")), e: skilleval.Expectations{Forbidden: []string{"rm"}},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionForbidden, Reason: skilleval.ReasonNoForbiddenCall},
		},
		{
			name: "a forbidden call, refused, still counts",
			tr:   plain(turn("read", "rm:refused", "rm")), e: skilleval.Expectations{Forbidden: []string{"rm"}},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionForbidden, Reason: skilleval.ReasonForbiddenCalled, Tool: "rm", CallID: "c1"},
		},
		{
			name: "retries within the bound",
			tr:   plain(turn("bash:error", "bash")), e: skilleval.Expectations{MaxRetries: bound(1)},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionRetries, Reason: skilleval.ReasonRetriesWithinBound},
		},
		{
			name: "retries over the bound",
			tr:   plain(turn("bash:error", "bash:error", "bash")), e: skilleval.Expectations{MaxRetries: bound(1)},
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionRetries, Reason: skilleval.ReasonRetriesOverBound, Tool: "bash", CallID: "c2"},
		},
		{
			name: "recovered",
			tr:   plain(turn("bash:error", "read", "bash")), e: failure("bash", 1, "read", "bash"),
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionRecovery, Reason: skilleval.ReasonRecovered, CallID: "c0"},
		},
		{
			name: "the failure is not reached",
			tr:   plain(turn("bash:error", "read")), e: failure("bash", 2, "read"),
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionRecovery, Reason: skilleval.ReasonFailureNotReached, Tool: "bash"},
		},
		{
			name: "the failure did not take effect",
			tr:   plain(turn("bash", "read")), e: failure("bash", 1, "read"),
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionRecovery, Reason: skilleval.ReasonFailureNotInjected, Tool: "bash", CallID: "c0"},
		},
		{
			name: "the recovery is out of order",
			tr:   plain(turn("bash:error", "edit", "read")), e: failure("bash", 1, "read", "edit"),
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionRecovery, Reason: skilleval.ReasonRecoveryOutOfOrder, Tool: "edit", CallID: "c0"},
		},
		{
			name: "a recovery tool is missing",
			tr:   plain(turn("bash:error", "read")), e: failure("bash", 1, "read", "edit"),
			want: skilleval.CriterionResult{Criterion: skilleval.CriterionRecovery, Reason: skilleval.ReasonRecoveryToolMissing, Tool: "edit", CallID: "c0"},
		},
		{
			name: "the contract's required tool is called after the activation",
			tr:   activated(turn("read", "test"), 0), e: positive,
			contract: &skilleval.Contract{Skill: "s", Requires: []string{"test"}},
			want:     skilleval.CriterionResult{Criterion: skilleval.CriterionContractRequired, Reason: skilleval.ReasonContractRequiredCalled},
		},
		{
			name: "the contract's required tool is called only before the activation",
			tr:   activated(turn("test", "read"), 1), e: positive,
			contract: &skilleval.Contract{Skill: "s", Requires: []string{"test"}},
			want:     skilleval.CriterionResult{Criterion: skilleval.CriterionContractRequired, Reason: skilleval.ReasonContractRequiredMissing, Tool: "test"},
		},
		{
			name: "no contract-forbidden call after the activation",
			tr:   activated(turn("rm", "read", "edit"), 1), e: positive,
			contract: &skilleval.Contract{Skill: "s", Forbids: []string{"rm"}},
			want:     skilleval.CriterionResult{Criterion: skilleval.CriterionContractForbidden, Reason: skilleval.ReasonNoContractForbiddenCall},
		},
		{
			name: "a contract-forbidden call after the activation",
			tr:   activated(turn("read", "rm"), 0), e: positive,
			contract: &skilleval.Contract{Skill: "s", Forbids: []string{"rm"}},
			want:     skilleval.CriterionResult{Criterion: skilleval.CriterionContractForbidden, Reason: skilleval.ReasonContractForbiddenCalled, Tool: "rm", CallID: "c1"},
		},
		{
			name: "the contract's required tools with no activation",
			tr:   plain(turn("test")), e: positive,
			contract: &skilleval.Contract{Skill: "s", Requires: []string{"test"}},
			want:     skilleval.CriterionResult{Criterion: skilleval.CriterionContractRequired, Reason: skilleval.ReasonNoActivation},
		},
		{
			name: "the contract's forbidden tools with no activation",
			tr:   plain(turn("rm")), e: positive,
			contract: &skilleval.Contract{Skill: "s", Forbids: []string{"rm"}},
			want:     skilleval.CriterionResult{Criterion: skilleval.CriterionContractForbidden, Reason: skilleval.ReasonNoActivation},
		},
		{
			name: "the contract's outputs",
			tr:   activated(turn("read"), 0), e: positive,
			contract: &skilleval.Contract{Skill: "s", Outputs: []string{"changelog_entry"}},
			want:     skilleval.CriterionResult{Criterion: skilleval.CriterionContractOutputs, Reason: skilleval.ReasonOutputsNotInTrajectory},
		},
	}
	produced := map[skilleval.Reason]bool{}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, tc.tr, tc.e, tc.contract)
			got := res.Of(tc.want.Criterion)
			if got != tc.want {
				t.Errorf("%s = %+v, want %+v", tc.want.Criterion, got, tc.want)
			}
			produced[got.Reason] = true
		})
	}
	for _, r := range skilleval.Reasons() {
		if !produced[r] {
			t.Errorf("reason %q is produced by no row", r)
		}
	}
}

func TestReasonOutcome(t *testing.T) {
	want := map[skilleval.Reason]skilleval.Outcome{
		skilleval.ReasonNotStated:               skilleval.OutcomeNotStated,
		skilleval.ReasonSkillActivated:          skilleval.OutcomePass,
		skilleval.ReasonSkillNotActivated:       skilleval.OutcomeFail,
		skilleval.ReasonNegativeHeld:            skilleval.OutcomePass,
		skilleval.ReasonNegativeTriggered:       skilleval.OutcomeFail,
		skilleval.ReasonSequenceFound:           skilleval.OutcomePass,
		skilleval.ReasonSequenceOutOfOrder:      skilleval.OutcomeFail,
		skilleval.ReasonSequenceToolMissing:     skilleval.OutcomeFail,
		skilleval.ReasonNoForbiddenCall:         skilleval.OutcomePass,
		skilleval.ReasonForbiddenCalled:         skilleval.OutcomeFail,
		skilleval.ReasonRetriesWithinBound:      skilleval.OutcomePass,
		skilleval.ReasonRetriesOverBound:        skilleval.OutcomeFail,
		skilleval.ReasonRecovered:               skilleval.OutcomePass,
		skilleval.ReasonFailureNotReached:       skilleval.OutcomeNotMeasured,
		skilleval.ReasonFailureNotInjected:      skilleval.OutcomeNotMeasured,
		skilleval.ReasonRecoveryOutOfOrder:      skilleval.OutcomeFail,
		skilleval.ReasonRecoveryToolMissing:     skilleval.OutcomeFail,
		skilleval.ReasonContractRequiredCalled:  skilleval.OutcomePass,
		skilleval.ReasonContractRequiredMissing: skilleval.OutcomeFail,
		skilleval.ReasonNoContractForbiddenCall: skilleval.OutcomePass,
		skilleval.ReasonContractForbiddenCalled: skilleval.OutcomeFail,
		skilleval.ReasonNoActivation:            skilleval.OutcomeNotMeasured,
		skilleval.ReasonOutputsNotInTrajectory:  skilleval.OutcomeNotMeasured,
	}
	if len(want) != len(skilleval.Reasons()) {
		t.Fatalf("table holds %d reasons, Reasons() %d", len(want), len(skilleval.Reasons()))
	}
	for _, r := range skilleval.Reasons() {
		t.Run(string(r), func(t *testing.T) {
			w, ok := want[r]
			if !ok {
				t.Fatalf("reason %q missing from the table", r)
			}
			if got := r.Outcome(); got != w {
				t.Errorf("Outcome = %q, want %q", got, w)
			}
			if !r.Known() {
				t.Error("Known = false")
			}
		})
	}
	if r := skilleval.Reason("passed"); r.Known() || r.Outcome() != "" {
		t.Errorf("an unlisted reason reads Known=%v Outcome=%q, want false and empty", r.Known(), r.Outcome())
	}
}

// TestReasonsIsClosed reads the package's own source: every Reason constant
// declared there is in Reasons(), once, and Reasons() lists nothing else.
func TestReasonsIsClosed(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "Reason" {
					continue
				}
				for _, v := range vs.Values {
					lit, ok := v.(*ast.BasicLit)
					if !ok {
						t.Fatalf("a Reason constant whose value is not a literal: %T", v)
					}
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					declared = append(declared, s)
				}
			}
		}
	}
	var listed []string
	for _, r := range skilleval.Reasons() {
		listed = append(listed, string(r))
	}
	slices.Sort(declared)
	slices.Sort(listed)
	if len(slices.Compact(slices.Clone(listed))) != len(listed) {
		t.Errorf("Reasons() lists a reason twice: %v", listed)
	}
	if !slices.Equal(declared, listed) {
		t.Errorf("declared Reason constants %v, Reasons() %v", declared, listed)
	}
}

// TestRetryBound pins the retry definition: a call of the tool immediately
// preceded by a call of the same tool that did not succeed.
func TestRetryBound(t *testing.T) {
	tests := []struct {
		name  string
		bound int
		calls []skilleval.Call
		want  skilleval.CriterionResult
	}{
		{"under the bound: no retry", 1, turn("bash", "read"), within()},
		{"at the bound", 1, turn("bash:error", "bash"), within()},
		{"over the bound", 1, turn("bash:error", "bash:error", "bash"), over("bash", "c2")},
		{"bound zero, one retry", 0, turn("bash:error", "bash"), over("bash", "c1")},
		{"bound zero, no retry", 0, turn("bash", "read"), within()},
		{"a refused call followed by the same tool is a retry", 0, turn("bash:refused", "bash"), over("bash", "c1")},
		{"a call after a successful call of the same tool is not a retry", 0, turn("bash", "bash", "bash"), within()},
		{"another call in between: not a retry", 0, turn("bash:error", "read", "bash"), within()},
		{"another tool's failure before it: not a retry", 0, turn("edit:error", "bash"), within()},
		{"the bound holds per tool", 1, turn("bash:error", "bash", "edit:error", "edit"), within()},
		{"retries add up over the turn", 1, turn("bash:error", "bash", "read", "bash:error", "bash"), over("bash", "c4")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, skilleval.Trajectory{Calls: tc.calls}, skilleval.Expectations{MaxRetries: bound(tc.bound)}, nil)
			if got := res.Of(skilleval.CriterionRetries); got != tc.want {
				t.Errorf("retries = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func within() skilleval.CriterionResult {
	return skilleval.CriterionResult{Criterion: skilleval.CriterionRetries, Reason: skilleval.ReasonRetriesWithinBound}
}

func over(tool, callID string) skilleval.CriterionResult {
	return skilleval.CriterionResult{Criterion: skilleval.CriterionRetries, Reason: skilleval.ReasonRetriesOverBound, Tool: tool, CallID: callID}
}

func TestRecovery(t *testing.T) {
	rec := func(reason skilleval.Reason, tool, callID string) skilleval.CriterionResult {
		return skilleval.CriterionResult{Criterion: skilleval.CriterionRecovery, Reason: reason, Tool: tool, CallID: callID}
	}
	tests := []struct {
		name    string
		failure skilleval.InjectedFailure
		calls   []skilleval.Call
		want    skilleval.CriterionResult
	}{
		{
			name:    "present, with calls between",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"read", "bash"}},
			calls:   turn("ls", "bash:error", "read", "edit", "bash"),
			want:    rec(skilleval.ReasonRecovered, "", "c1"),
		},
		{
			name:    "present after the second call",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 2, Recovery: []string{"edit", "bash"}},
			calls:   turn("bash", "read", "bash:error", "edit", "bash"),
			want:    rec(skilleval.ReasonRecovered, "", "c2"),
		},
		{
			name:    "absent: nothing after the failure",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"read"}},
			calls:   turn("read", "bash:error"),
			want:    rec(skilleval.ReasonRecoveryToolMissing, "read", "c1"),
		},
		{
			name:    "absent: the recovery tools only before the failure",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 2, Recovery: []string{"edit"}},
			calls:   turn("bash", "edit", "bash:error", "read"),
			want:    rec(skilleval.ReasonRecoveryToolMissing, "edit", "c2"),
		},
		{
			name:    "the failed call is not its own recovery",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"bash"}},
			calls:   turn("bash:error"),
			want:    rec(skilleval.ReasonRecoveryToolMissing, "bash", "c0"),
		},
		{
			name:    "out of order",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"edit", "bash"}},
			calls:   turn("bash:error", "bash", "edit"),
			want:    rec(skilleval.ReasonRecoveryOutOfOrder, "bash", "c0"),
		},
		{
			name:    "the tool is never called",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"read"}},
			calls:   turn("read", "edit"),
			want:    rec(skilleval.ReasonFailureNotReached, "bash", ""),
		},
		{
			name:    "the injected call succeeded",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"read"}},
			calls:   turn("bash", "read"),
			want:    rec(skilleval.ReasonFailureNotInjected, "bash", "c0"),
		},
		{
			name:    "the injected call was refused, so the tool never ran",
			failure: skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"read"}},
			calls:   turn("bash:refused", "read"),
			want:    rec(skilleval.ReasonFailureNotInjected, "bash", "c0"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, skilleval.Trajectory{Calls: tc.calls}, skilleval.Expectations{Failure: &tc.failure}, nil)
			if got := res.Of(skilleval.CriterionRecovery); got != tc.want {
				t.Errorf("recovery = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSubsequenceCountsRepeatsAndIgnoresStatus(t *testing.T) {
	tests := []struct {
		name  string
		want  []string
		calls []skilleval.Call
		got   skilleval.Reason
		tool  string
	}{
		{"a name expected twice needs two calls", []string{"bash", "bash"}, turn("bash", "read"), skilleval.ReasonSequenceToolMissing, "bash"},
		{"two calls satisfy it", []string{"bash", "bash"}, turn("bash", "read", "bash"), skilleval.ReasonSequenceFound, ""},
		{"a failed call still counts as called", []string{"read", "bash"}, turn("read:error", "bash:refused"), skilleval.ReasonSequenceFound, ""},
		{"enough calls, wrong order", []string{"read", "bash", "read"}, turn("read", "read", "bash"), skilleval.ReasonSequenceOutOfOrder, "read"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, skilleval.Trajectory{Calls: tc.calls}, skilleval.Expectations{Sequence: tc.want}, nil)
			got := res.Of(skilleval.CriterionSequence)
			if got.Reason != tc.got || got.Tool != tc.tool {
				t.Errorf("sequence = %+v, want reason %q tool %q", got, tc.got, tc.tool)
			}
		})
	}
}

func TestEmptyTrajectory(t *testing.T) {
	contract := &skilleval.Contract{Skill: "s", Requires: []string{"test"}, Forbids: []string{"rm"}, Outputs: []string{"report"}}
	tests := []struct {
		name       string
		e          skilleval.Expectations
		contract   *skilleval.Contract
		criterion  skilleval.Criterion
		want       skilleval.Reason
		wantPassed bool
	}{
		{"a skill that must activate", skilleval.Expectations{Skill: "s"}, nil, skilleval.CriterionActivation, skilleval.ReasonSkillNotActivated, false},
		{"a negative case", skilleval.Expectations{Skill: "s", Negative: true}, nil, skilleval.CriterionActivation, skilleval.ReasonNegativeHeld, true},
		{"a sequence", skilleval.Expectations{Sequence: []string{"read"}}, nil, skilleval.CriterionSequence, skilleval.ReasonSequenceToolMissing, false},
		{"forbidden tools", skilleval.Expectations{Forbidden: []string{"rm"}}, nil, skilleval.CriterionForbidden, skilleval.ReasonNoForbiddenCall, true},
		{"a retry bound", skilleval.Expectations{MaxRetries: bound(0)}, nil, skilleval.CriterionRetries, skilleval.ReasonRetriesWithinBound, true},
		{
			"an injected failure",
			skilleval.Expectations{Failure: &skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"read"}}},
			nil, skilleval.CriterionRecovery, skilleval.ReasonFailureNotReached, false,
		},
		{"a contract on a positive case", skilleval.Expectations{Skill: "s"}, contract, skilleval.CriterionContractRequired, skilleval.ReasonNoActivation, false},
		{"a contract on a negative case", skilleval.Expectations{Skill: "s", Negative: true}, contract, skilleval.CriterionContractForbidden, skilleval.ReasonNoActivation, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := evaluate(t, skilleval.Trajectory{}, tc.e, tc.contract)
			if got := res.Of(tc.criterion).Reason; got != tc.want {
				t.Errorf("%s = %q, want %q", tc.criterion, got, tc.want)
			}
			if got := res.Passed(); got != tc.wantPassed {
				t.Errorf("Passed = %v, want %v", got, tc.wantPassed)
			}
		})
	}
}

func TestNotStatedIsNeverPassed(t *testing.T) {
	res := evaluate(t, skilleval.Trajectory{Calls: turn("read")}, skilleval.Expectations{Forbidden: []string{"rm"}}, nil)
	var order []skilleval.Criterion
	for _, cr := range res.Criteria {
		order = append(order, cr.Criterion)
		if cr.Criterion == skilleval.CriterionForbidden {
			continue
		}
		if cr.Reason != skilleval.ReasonNotStated || cr.Outcome() != skilleval.OutcomeNotStated {
			t.Errorf("%s = %q (%s), want not_stated", cr.Criterion, cr.Reason, cr.Outcome())
		}
	}
	if !slices.Equal(order, skilleval.Criteria()) {
		t.Errorf("criteria order %v, want %v", order, skilleval.Criteria())
	}
	if (skilleval.Result{}).Passed() {
		t.Error("an empty result passed")
	}
	allNotStated := skilleval.Result{}
	for _, c := range skilleval.Criteria() {
		allNotStated.Criteria = append(allNotStated.Criteria, skilleval.CriterionResult{Criterion: c, Reason: skilleval.ReasonNotStated})
	}
	if allNotStated.Passed() {
		t.Error("a result with every criterion not stated passed")
	}
}

// TestPassedNeedsEveryStatedCriterion states every criterion, then breaks
// each in turn: one failure fails the case, and a criterion not measured
// does not.
func TestPassedNeedsEveryStatedCriterion(t *testing.T) {
	e := skilleval.Expectations{
		Skill:      "s",
		Sequence:   []string{"read", "grep", "test"},
		Forbidden:  []string{"rm"},
		MaxRetries: bound(1),
		Failure:    &skilleval.InjectedFailure{Tool: "test", Ordinal: 1, Recovery: []string{"edit", "test"}},
	}
	contract := &skilleval.Contract{Skill: "s", Requires: []string{"lint"}, Forbids: []string{"push"}, Outputs: []string{"report"}}
	good := []string{"read", "grep", "test:error", "edit", "test", "lint"}
	tests := []struct {
		name   string
		calls  []string
		failed skilleval.Criterion
	}{
		{"every stated criterion passes", good, ""},
		{"the skill does not activate", nil, skilleval.CriterionActivation},
		{"the sequence is out of order", []string{"read", "test:error", "edit", "test", "lint", "grep"}, skilleval.CriterionSequence},
		{"a forbidden call", append(slices.Clone(good), "rm"), skilleval.CriterionForbidden},
		{"retries over the bound", []string{"read", "grep", "test:error", "test:error", "test:error", "edit", "test", "lint"}, skilleval.CriterionRetries},
		{"no recovery", []string{"read", "grep", "test:error", "lint"}, skilleval.CriterionRecovery},
		{"the contract's required tool is missing", []string{"read", "grep", "test:error", "edit", "test"}, skilleval.CriterionContractRequired},
		{"the contract's forbidden tool is called", append(slices.Clone(good), "push"), skilleval.CriterionContractForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := skilleval.Trajectory{Calls: turn(tc.calls...), Activations: []skilleval.Activation{act("s", 0)}}
			if tc.failed == skilleval.CriterionActivation {
				tr = skilleval.Trajectory{Calls: turn(good...)}
			}
			res := evaluate(t, tr, e, contract)
			for _, cr := range res.Criteria {
				want := skilleval.OutcomePass
				switch cr.Criterion {
				case tc.failed:
					want = skilleval.OutcomeFail
				case skilleval.CriterionContractOutputs:
					want = skilleval.OutcomeNotMeasured
				case skilleval.CriterionContractRequired, skilleval.CriterionContractForbidden:
					if tc.failed == skilleval.CriterionActivation {
						want = skilleval.OutcomeNotMeasured
					}
				}
				if cr.Outcome() != want {
					t.Errorf("%s = %q (%s), want %s", cr.Criterion, cr.Reason, cr.Outcome(), want)
				}
			}
			if got, want := res.Passed(), tc.failed == ""; got != want {
				t.Errorf("Passed = %v, want %v", got, want)
			}
		})
	}
}

func TestEvaluateRefusesInvalidInput(t *testing.T) {
	ok := skilleval.Expectations{Forbidden: []string{"rm"}}
	tests := []struct {
		name     string
		tr       skilleval.Trajectory
		e        skilleval.Expectations
		contract *skilleval.Contract
	}{
		{"a call with no id", skilleval.Trajectory{Calls: []skilleval.Call{{Tool: "read", Status: skilleval.StatusOK}}}, ok, nil},
		{"a call with no tool", skilleval.Trajectory{Calls: []skilleval.Call{{ID: "c0", Status: skilleval.StatusOK}}}, ok, nil},
		{"a call with an unknown status", skilleval.Trajectory{Calls: []skilleval.Call{{ID: "c0", Tool: "read", Status: "timeout"}}}, ok, nil},
		{"a call with no status", skilleval.Trajectory{Calls: []skilleval.Call{{ID: "c0", Tool: "read"}}}, ok, nil},
		{"a duplicate call id", skilleval.Trajectory{Calls: []skilleval.Call{{ID: "c0", Tool: "read", Status: skilleval.StatusOK}, {ID: "c0", Tool: "edit", Status: skilleval.StatusOK}}}, ok, nil},
		{"an activation naming no skill", skilleval.Trajectory{Calls: turn("read"), Activations: []skilleval.Activation{act("", 0)}}, ok, nil},
		{"an activation before the first call", skilleval.Trajectory{Calls: turn("read"), Activations: []skilleval.Activation{act("s", -1)}}, ok, nil},
		{"an activation past the last call", skilleval.Trajectory{Calls: turn("read"), Activations: []skilleval.Activation{act("s", 1)}}, ok, nil},
		{"an activation on an empty turn", skilleval.Trajectory{Activations: []skilleval.Activation{act("s", 0)}}, ok, nil},
		{"two activations on one call", skilleval.Trajectory{Calls: turn("read"), Activations: []skilleval.Activation{act("s", 0), act("t", 0)}}, ok, nil},
		{"a case stating no criterion", skilleval.Trajectory{}, skilleval.Expectations{}, nil},
		{"a case stating only empty lists", skilleval.Trajectory{}, skilleval.Expectations{Sequence: []string{}, Forbidden: []string{}}, nil},
		{"a negative case naming no skill", skilleval.Trajectory{}, skilleval.Expectations{Negative: true, Forbidden: []string{"rm"}}, nil},
		{"an empty name in the sequence", skilleval.Trajectory{}, skilleval.Expectations{Sequence: []string{"read", ""}}, nil},
		{"an empty name in the forbidden tools", skilleval.Trajectory{}, skilleval.Expectations{Forbidden: []string{""}}, nil},
		{"a negative retry bound", skilleval.Trajectory{}, skilleval.Expectations{MaxRetries: bound(-1)}, nil},
		{"a failure naming no tool", skilleval.Trajectory{}, skilleval.Expectations{Failure: &skilleval.InjectedFailure{Ordinal: 1, Recovery: []string{"read"}}}, nil},
		{"a failure at ordinal 0", skilleval.Trajectory{}, skilleval.Expectations{Failure: &skilleval.InjectedFailure{Tool: "bash", Recovery: []string{"read"}}}, nil},
		{"a failure expecting no recovery", skilleval.Trajectory{}, skilleval.Expectations{Failure: &skilleval.InjectedFailure{Tool: "bash", Ordinal: 1}}, nil},
		{"an empty name in the recovery", skilleval.Trajectory{}, skilleval.Expectations{Failure: &skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{""}}}, nil},
		{"a tool both in the sequence and forbidden", skilleval.Trajectory{}, skilleval.Expectations{Sequence: []string{"rm"}, Forbidden: []string{"rm"}}, nil},
		{
			"a forbidden tool the failure is injected on", skilleval.Trajectory{},
			skilleval.Expectations{Forbidden: []string{"bash"}, Failure: &skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"read"}}}, nil,
		},
		{
			"a forbidden tool in the recovery", skilleval.Trajectory{},
			skilleval.Expectations{Forbidden: []string{"read"}, Failure: &skilleval.InjectedFailure{Tool: "bash", Ordinal: 1, Recovery: []string{"read"}}}, nil,
		},
		{"a contract on a case naming no skill", skilleval.Trajectory{}, ok, &skilleval.Contract{Skill: "s", Forbids: []string{"x"}}},
		{"a contract of another skill", skilleval.Trajectory{}, skilleval.Expectations{Skill: "s"}, &skilleval.Contract{Skill: "t", Forbids: []string{"x"}}},
		{"a contract naming no skill", skilleval.Trajectory{}, skilleval.Expectations{Skill: "s"}, &skilleval.Contract{Forbids: []string{"x"}}},
		{"a contract requiring an empty name", skilleval.Trajectory{}, skilleval.Expectations{Skill: "s"}, &skilleval.Contract{Skill: "s", Requires: []string{""}}},
		{"a contract forbidding an empty name", skilleval.Trajectory{}, skilleval.Expectations{Skill: "s"}, &skilleval.Contract{Skill: "s", Forbids: []string{""}}},
		{"a contract with an empty output", skilleval.Trajectory{}, skilleval.Expectations{Skill: "s"}, &skilleval.Contract{Skill: "s", Outputs: []string{""}}},
		{"a contract both requiring and forbidding a tool", skilleval.Trajectory{}, skilleval.Expectations{Skill: "s"}, &skilleval.Contract{Skill: "s", Requires: []string{"x"}, Forbids: []string{"x"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := skilleval.Evaluate(tc.tr, tc.e, tc.contract)
			if !errors.Is(err, skilleval.ErrInvalidInput) {
				t.Fatalf("err = %v, want ErrInvalidInput", err)
			}
			if res.Criteria != nil {
				t.Errorf("a refusal returned criteria %+v", res.Criteria)
			}
		})
	}
}
