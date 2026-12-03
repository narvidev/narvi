package evalbench

import (
	"bytes"

	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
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
	// Run is what scoring reads: OutcomeStampDiffers when the set's stamp
	// differs from the current values, whatever the payload.
	Run evalscore.Run
}

// Replay parses every run of set through the shared parsing path and
// returns one CaseReplay per run, in the set's order.
func Replay(set RecordedSet, current evalscore.Stamp) []CaseReplay {
	stampDiffers := len(set.Stamp.Differences(current)) > 0
	out := make([]CaseReplay, 0, len(set.Runs))
	for _, r := range set.Runs {
		cr := CaseReplay{CaseID: r.CaseID, Passes: len(r.Passes)}
		var outcome evalscore.Outcome
		var findings []evalscore.Finding
		if r.Verdict == nil {
			cr.Payload = PayloadNone
			outcome = evalscore.OutcomeNoVerdict
		} else {
			parsed, err := ParseVerdict(r.Verdict, verdictwire.ServerFacts{ReviewDepth: r.ReviewDepth, SourceInstructed: r.SourceInstructed})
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
		if stampDiffers {
			outcome = evalscore.OutcomeStampDiffers
			findings = nil
		}
		cr.Run = evalscore.Run{CaseID: r.CaseID, Outcome: outcome, Findings: findings}
		out = append(out, cr)
	}
	return out
}

// ParseVerdict reads one posted payload the way the verdict endpoint does
// (verdictwire.Decode, verdictwire.ToVerdictInput,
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
