// Package verdictwire is the one parsing path for a review verdict as a
// reviewer posts it (§8.2): the wire body, decoded into
// restdtos.PostReviewVerdictRequest, converted into
// reviewpost.VerdictInput. httpapi.PostReviewVerdict calls it on every
// request, and the review bench (internal/evalbench, §21.5) replays its
// recorded payloads through it, so a verdict the bench scores is a verdict
// production would have read the same way, byte for byte.
//
// Validation and building stay in reviewpost (ValidateVerdictInput,
// BuildVerdict, BuildFindings): this package only decodes and converts.
// The few facts the server resolves from the dispatched turn, never from
// the payload, are passed in as ServerFacts; the sub-task trace the
// handler may read afterwards (VerdictInput.CounterReviewCorroborated,
// VerdictInput.AdditionsTrace) is left at its zero value here, which is
// what the handler itself leaves when it reads no trace.
//
// A review engine run returns a run record (technical plan §26.4, D-15)
// whose verdict is today's payload byte for byte: DecodeRunRecord hands
// that member's raw bytes to Decode, ToRunRecord converts the rest into
// reviewengine.RunRecord for the reading, and RunRecordStatus maps the
// reading's refusals to their HTTP statuses (runrecord.go). The engine's
// bundle is checked here too (bundle.go): ValidateBundle against
// reviewengine's bundle limits, ServerFactsFromBundle for the facts a
// verdict is read with, and PreflightRunRecord, the host's check of a run
// record before it posts it.
package verdictwire

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

// MaxBodyBytes caps a verdict request body: 1 MiB, the cap every REST
// body of this control plane shares. The endpoint also wraps its body in
// http.MaxBytesReader with this value, so an oversized request closes its
// connection; Decode enforces it again so a replayed payload meets the
// same cap.
const MaxBodyBytes = 1 << 20

// Decode reads one verdict request body the way the verdict endpoint
// does: at most MaxBodyBytes, a single JSON value through json.Decoder,
// so the generated restdtos.PostReviewVerdictRequest.UnmarshalJSON
// enforces the schema's required fields and enums. A decode error, or a
// body over the cap (*http.MaxBytesError), is a malformed payload.
//
// A NUL the reviewer wrote, as \u0000 in a finding about one, becomes
// U+FFFD (platform.StorableJSON): Postgres refuses it, and the verdict was
// answered 500 and the review never posted.
func Decode(r io.Reader) (restdtos.PostReviewVerdictRequest, error) {
	var req restdtos.PostReviewVerdictRequest
	var body json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(nil, io.NopCloser(r), MaxBodyBytes)).Decode(&body); err != nil {
		return req, err
	}
	err := json.Unmarshal(platform.StorableJSON(body), &req)
	return req, err
}

// ServerFacts are the inputs of a VerdictInput the server resolves from
// the turn a verdict was attributed to, never from the payload.
type ServerFacts struct {
	// ReviewDepth is the dispatched turn's own resolved depth (§26.3).
	ReviewDepth reviewtriage.ReviewDepth
	// SourceInstructed reports whether that turn's stored prompt asked
	// every finding for a source (review.PromptInstructsFindingSource).
	SourceInstructed bool
	// SeverityRubric is the severity-rubric version that turn's stored
	// prompt carried (review.PromptSeverityRubricVersion), 0 before the
	// rubric existed.
	SeverityRubric int
	// DefectClassList is the class-list version that turn's stored prompt
	// carried (review.PromptDefectClassListVersion, §26.1), 0 before the
	// list existed: from 1, a medium or high finding must name a class and
	// a repair scope.
	DefectClassList int
}

// ToVerdictInput converts a decoded request into reviewpost.VerdictInput,
// the one place this conversion happens.
func ToVerdictInput(req restdtos.PostReviewVerdictRequest, facts ServerFacts) reviewpost.VerdictInput {
	input := reviewpost.VerdictInput{
		RiskLevel:         review.RiskLevel(req.RiskLevel),
		Premise:           review.PremiseState(req.Premise),
		ReviewDepth:       facts.ReviewDepth,
		FilesChanged:      req.FilesChanged,
		TestsCoverage:     review.TestsCoverageState(req.TestsCoverage),
		DocsDrift:         review.DocsDriftState(req.DocsDrift),
		ProposedShippable: review.ProposedShippable(req.ProposedShippable),
		Summary:           req.Summary,
		Digest:            digestFromWire(req.Digest),
		CounterReview:     counterReviewFromWire(req.CounterReview),
		FactCheck:         reviewpost.FactCheckStatus(req.FactCheck),
		FactCheckKilled:   req.FactCheckKilled,
		SourceInstructed:  facts.SourceInstructed,
		SeverityRubric:    facts.SeverityRubric,
		DefectClassList:   facts.DefectClassList,
	}
	// §26.6's amendment: the second fact-check run, over what the
	// counter-review added, as the reviewer reported it -- recorded apart
	// from the first run (FactCheck/FactCheckKilled above).
	if req.AdditionsFactCheck != nil {
		input.AdditionsFactCheck = reviewpost.FactCheckStatus(*req.AdditionsFactCheck)
	}
	if req.AdditionsFactCheckKilled != nil {
		input.AdditionsFactCheckKilled = *req.AdditionsFactCheckKilled
	}
	for _, tag := range req.BlastRadius {
		input.BlastRadius = append(input.BlastRadius, review.Tag(tag))
	}
	for _, f := range req.Findings {
		input.Findings = append(input.Findings, findingFromWire(f))
	}
	// §22.1.2's amendment: the outcomes the reviewer states for findings
	// its turn's already-answered block listed, forwarded as posted. Absent
	// or null converts to nil, a verdict that states none;
	// reviewpost.ValidateVerdictInput refuses a malformed list, and the
	// endpoint matches the rest against the set the turn was given.
	if req.FindingOutcomes != nil {
		for _, o := range *req.FindingOutcomes {
			input.FindingOutcomes = append(input.FindingOutcomes, reviewpost.FindingOutcome{ID: o.Id, Outcome: reviewpost.Outcome(o.Outcome)})
		}
	}
	return input
}

// findingFromWire converts one restdtos.PostedFinding into
// reviewpost.FindingInput.
func findingFromWire(f restdtos.PostedFinding) reviewpost.FindingInput {
	in := reviewpost.FindingInput{
		Severity:    review.RiskLevel(f.Severity),
		FilePath:    f.FilePath,
		Description: f.Description,
	}
	if f.SentinelKind != nil {
		k := reviewpost.SentinelKind(*f.SentinelKind)
		in.SentinelKind = &k
	}
	if f.Line != nil {
		line := int(*f.Line)
		in.Line = &line
	}
	if f.SuggestedFix != nil {
		in.SuggestedFix = f.SuggestedFix
	}
	// §26.6's amendment: absent decodes to "", reviewpost.
	// FindingSourceNotRecorded. reviewpost.ValidateVerdictInput admits it
	// only from a turn whose stored prompt predates sources, storing the
	// finding with no source recorded (findingsource.go), and refuses it,
	// like a garbled value, from any other (ErrInvalidFindingSource).
	if f.Source != nil {
		in.Source = reviewpost.FindingSource(*f.Source)
	}
	// §26.1: what the finding's claim rests on that the reviewer could not
	// read. The decoder already refused a kind the contract does not list
	// and an empty reference; reviewpost.ValidateFindingInput refuses a
	// blank or over-long one.
	if f.CouldNotRead != nil {
		in.CouldNotRead = &reviewpost.CouldNotRead{
			Kind:      reviewpost.CouldNotReadKind(f.CouldNotRead.Kind),
			Reference: f.CouldNotRead.Reference,
		}
	}
	// §26.1: what fails and how wide the fix must be. Absent decodes to "";
	// reviewpost.ValidateVerdictInput checks both against the list of the
	// version the turn's prompt carried, and requires them on a medium or
	// high finding when it carried one.
	in.DefectClass = review.DefectClass(stringField(f.DefectClass))
	in.RepairScope = review.RepairScope(stringField(f.RepairScope))
	in.RepairLocator = stringField(f.RepairLocator)
	return in
}

// digestFromWire converts one restdtos.Digest (§26.1, extended by §26.2)
// into reviewpost.Digest. Summary, DescriptionAdequacy and
// AdequacyExplanation are guaranteed present and in-enum by the generated
// decoder; ValidateVerdictInput still refuses a blank one. Every
// ArchDecision sub-field and StackRisks/UnverifiedLimits/ProposedBody/
// ContestedPoints are nullable on the wire, and a nil pointer converts to
// "".
func digestFromWire(d restdtos.Digest) reviewpost.Digest {
	out := reviewpost.Digest{
		Summary:             d.Summary,
		DescriptionAdequacy: review.DescriptionAdequacy(d.DescriptionAdequacy),
		AdequacyExplanation: d.AdequacyExplanation,
	}
	if d.StackRisks != nil {
		out.StackRisks = *d.StackRisks
	}
	if d.UnverifiedLimits != nil {
		out.UnverifiedLimits = *d.UnverifiedLimits
	}
	if d.ProposedBody != nil {
		out.ProposedBody = *d.ProposedBody
	}
	if d.ContestedPoints != nil {
		out.ContestedPoints = *d.ContestedPoints
	}
	for _, ad := range d.ArchDecisions {
		out.ArchDecisions = append(out.ArchDecisions, reviewpost.ArchDecision{
			Decision:              stringField(ad.Decision),
			RejectedAlternative:   stringField(ad.RejectedAlternative),
			ConventionConformance: stringField(ad.ConventionConformance),
		})
	}
	return out
}

// counterReviewFromWire converts the nullable counterReview field: nil
// (the field was omitted, the ordinary case on every light-path verdict,
// §26.9) converts to "", the value reviewpost.BuildVerdict's light-path
// substitution expects. A present value is forwarded verbatim;
// ValidateVerdictInput is what refuses anything other than done/skipped
// on the deep path, and the server-only uncorroborated value on any path.
func counterReviewFromWire(v restdtos.PostReviewVerdictRequestCounterReview) review.CounterReviewStatus {
	if v == nil {
		return ""
	}
	return review.CounterReviewStatus(*v)
}

// stringField nil-safely dereferences one of restdtos.ArchDecision's
// named *string field types, "" for nil.
func stringField[T ~*string](p T) string {
	if p == nil {
		return ""
	}
	return *p
}
