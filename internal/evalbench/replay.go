package evalbench

import (
	"bytes"
	"strings"

	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// Payload states, as the shared parsing path read a recorded payload.
const (
	PayloadAccepted = "accepted"
	PayloadRefused  = "refused"
	PayloadNone     = "none"
)

// CaseReplay is one recorded run replayed.
type CaseReplay struct {
	CaseID string
	// Payload is PayloadAccepted, PayloadRefused or PayloadNone, whatever
	// the stamp: every payload goes through the parsing path, so one the
	// harness can no longer read shows on every pull request.
	Payload string
	// Refusal is the parsing path's reason when Payload is PayloadRefused.
	Refusal string
	// Passes is the number of pass outputs the run recorded.
	Passes int
	// Run is what scoring reads: OutcomeStampDiffers when the set as a
	// whole cannot measure the code (NotMeasuredReasons),
	// OutcomeCaseChanged when this run's case changed since, and
	// OutcomeDepthChanged when the current triage gives the case another
	// depth than the run's.
	Run evalscore.Run
}

// NotMeasuredReasons says why set, as a whole, cannot measure the code
// the current values describe; empty when it can.
func NotMeasuredReasons(set RecordedSet, current CurrentValues) []string {
	var reasons []string
	if len(current.Unnamed) > 0 {
		reasons = append(reasons, "the target (evals/target.json) does not name its "+strings.Join(current.Unnamed, ", ")+" yet")
	}
	if set.Source != SourceLive {
		reasons = append(reasons, "the set is a seed of hand-written payloads, which no reviewer produced")
	}
	if d := set.Stamp.Differences(current.Stamp); len(d) > 0 {
		reasons = append(reasons, "its stamp differs from the current values on "+strings.Join(d, ", "))
	}
	return reasons
}

// Replay parses every run of set through the shared parsing path and
// returns one CaseReplay per run, in the set's order. cases are the
// bench's current cases; a run whose case is not among them keeps its
// outcome and is refused by scoring.
func Replay(set RecordedSet, current CurrentValues, cases []Case) []CaseReplay {
	setMeasures := len(NotMeasuredReasons(set, current)) == 0
	byID := make(map[string]Case, len(cases))
	for _, c := range cases {
		byID[c.ID] = c
	}
	out := make([]CaseReplay, 0, len(set.Runs))
	for _, r := range set.Runs {
		cr := CaseReplay{CaseID: r.CaseID, Passes: len(r.Passes)}
		var outcome evalscore.Outcome
		var findings []evalscore.Finding
		if r.Verdict == nil {
			cr.Payload = PayloadNone
			outcome = evalscore.OutcomeNoVerdict
		} else {
			parsed, err := ParseVerdict(r.Verdict, ReplayFacts(r.ReviewDepth))
			if err != nil {
				cr.Payload = PayloadRefused
				cr.Refusal = err.Error()
				outcome = evalscore.OutcomeRefused
			} else {
				cr.Payload = PayloadAccepted
				outcome = evalscore.OutcomeAccepted
				findings = parsed
			}
		}
		c, known := byID[r.CaseID]
		switch {
		case !setMeasures:
			outcome, findings = evalscore.OutcomeStampDiffers, nil
		case known && (r.CaseHash != CaseHash(c) || r.Head != c.Head):
			outcome, findings = evalscore.OutcomeCaseChanged, nil
		case known && r.ReviewDepth != c.ExpectedDepth():
			outcome, findings = evalscore.OutcomeDepthChanged, nil
		}
		cr.Run = evalscore.Run{CaseID: r.CaseID, Outcome: outcome, Depth: string(r.ReviewDepth), Findings: findings}
		out = append(out, cr)
	}
	return out
}

// ReplayFacts are the server facts a replayed payload is read under. The
// endpoint reads SourceInstructed, SeverityRubric and DefectClassList off
// the dispatched turn's stored prompt (review.PromptInstructsFindingSource,
// review.PromptSeverityRubricVersion, review.PromptDefectClassListVersion);
// a recorded run measures only under the current prompts' hash, so replay
// reads all three off the current rendering of the instruction at the
// run's depth.
func ReplayFacts(depth reviewtriage.ReviewDepth) verdictwire.ServerFacts {
	prompt := review.RenderTurnPrompt("", review.PreFetchedContext{DeepPath: depth == reviewtriage.DepthDeep})
	return verdictwire.ServerFacts{ReviewDepth: depth, SourceInstructed: review.PromptInstructsFindingSource(prompt), SeverityRubric: review.PromptSeverityRubricVersion(prompt), DefectClassList: review.PromptDefectClassListVersion(prompt)}
}

// ParseVerdict reads one posted payload the way the verdict endpoint does
// (verdictwire.Decode, body cap included, verdictwire.ToVerdictInput,
// reviewpost.ValidateVerdictInput, reviewpost.BuildFindings) and returns
// its findings as scoring reads them. An error is a payload the endpoint
// would have refused with a 400.
func ParseVerdict(payload []byte, facts verdictwire.ServerFacts) ([]evalscore.Finding, error) {
	req, err := verdictwire.Decode(bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	input := verdictwire.ToVerdictInput(req, facts)
	if err := reviewpost.ValidateVerdictInput(input); err != nil {
		return nil, err
	}
	built := reviewpost.BuildFindings(input)
	findings := make([]evalscore.Finding, 0, len(built))
	for _, f := range built {
		findings = append(findings, evalscore.Finding{Path: f.FilePath, Line: f.Line})
	}
	return findings, nil
}
