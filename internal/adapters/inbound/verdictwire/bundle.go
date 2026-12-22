package verdictwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// ErrBundleInvalid wraps every refusal of a review engine bundle by
// ValidateBundle. Its message names the field and the bound, never a value
// the bundle carries.
var ErrBundleInvalid = errors.New("invalid review engine bundle")

var (
	bundleHeadPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	answeredIDPattern = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

// ValidateBundle refuses a bundle an engine must not run on (technical plan
// §26.4, D-15): a mode other than reviewengine.ModeWhole, a depth other
// than light or deep, a head or an already-answered id off its pattern, a
// text or a list past its bound (reviewengine's bundle limits), or a bundle
// past reviewengine.MaxBundleBytes as encoding/json encodes it. The composer
// cuts to the bounds before it stores a bundle; an engine runs
// this before anything else and refuses the attempt on an error. The other
// patterns, enums and minimums are the generated decoder's, as for every
// contract; the head and the ids are checked here too because a run record's
// commit and a verdict's findingOutcomes are matched on them, whoever built
// the bundle. The first refusal is returned, wrapping ErrBundleInvalid.
func ValidateBundle(b restdtos.ReviewEngineBundle) error {
	if string(b.Mode) != reviewengine.ModeWhole {
		return bundleInvalid("mode", "not a mode this engine runs")
	}
	switch reviewtriage.ReviewDepth(b.Depth) {
	case reviewtriage.DepthLight, reviewtriage.DepthDeep:
	default:
		return bundleInvalid("depth", "neither light nor deep")
	}
	if !bundleHeadPattern.MatchString(b.Head) {
		return bundleInvalid("head", "not 40 lowercase hexadecimal characters")
	}
	if err := checkBundleTexts(b); err != nil {
		return err
	}
	if err := checkBundleLists(b); err != nil {
		return err
	}
	encoded, err := json.Marshal(b)
	if err != nil {
		return bundleInvalid("the bundle", "does not encode as JSON")
	}
	if len(encoded) > reviewengine.MaxBundleBytes {
		return fmt.Errorf("%w: the bundle encodes past %d bytes", ErrBundleInvalid, reviewengine.MaxBundleBytes)
	}
	return nil
}

// boundedText is one of a bundle's texts and its bound.
type boundedText struct {
	field string
	value string
	limit int
}

// checkBundleTexts checks the bundle's single texts against their bounds,
// in the schema's order.
func checkBundleTexts(b restdtos.ReviewEngineBundle) error {
	texts := []boundedText{
		{"base.ref", b.Base.Ref, reviewengine.MaxRefBytes},
		{"models.primary.model", b.Models.Primary.Model, reviewengine.MaxModelBytes},
		{"models.primary.effort", stringField(b.Models.Primary.Effort), reviewengine.MaxModelBytes},
	}
	if b.Models.CounterReviewer != nil {
		texts = append(texts, boundedText{"models.counterReviewer.model", b.Models.CounterReviewer.Model, reviewengine.MaxModelBytes})
	}
	texts = append(texts,
		boundedText{"pullRequest.title", b.PullRequest.Title, reviewengine.MaxTitleBytes},
		boundedText{"pullRequest.body", b.PullRequest.Body, reviewengine.MaxPullRequestBodyBytes},
		boundedText{"request.text", b.Request.Text, reviewengine.MaxRequestTextBytes},
	)
	if b.Diff != nil {
		texts = append(texts, boundedText{"diff.text", b.Diff.Text, reviewengine.MaxDiffBytes})
	}
	if b.Stack != nil {
		texts = append(texts, boundedText{"stack.ultimateBaseRef", b.Stack.UltimateBaseRef, reviewengine.MaxRefBytes})
	}
	texts = append(texts, boundedText{"conventions.defaultBranch.ref", b.Conventions.DefaultBranch.Ref, reviewengine.MaxRefBytes})
	for _, t := range texts {
		if len(t.value) > t.limit {
			return overBytes(t.field, t.limit)
		}
	}
	return nil
}

// checkBundleLists checks each list's length, then each entry's texts.
func checkBundleLists(b restdtos.ReviewEngineBundle) error {
	if len(b.AlreadyAnswered) > reviewengine.MaxAnsweredFindings {
		return overEntries("alreadyAnswered", reviewengine.MaxAnsweredFindings)
	}
	for i, f := range b.AlreadyAnswered {
		field := fmt.Sprintf("alreadyAnswered[%d]", i)
		switch {
		case !answeredIDPattern.MatchString(f.Id):
			return bundleInvalid(field+".id", "not 12 lowercase hexadecimal characters")
		case len(f.FilePath) > reviewengine.MaxAnsweredPathBytes:
			return overBytes(field+".filePath", reviewengine.MaxAnsweredPathBytes)
		case len(f.Description) > reviewengine.MaxAnsweredTextBytes:
			return overBytes(field+".description", reviewengine.MaxAnsweredTextBytes)
		case len(stringField(f.Rebuttal)) > reviewengine.MaxAnsweredTextBytes:
			return overBytes(field+".rebuttal", reviewengine.MaxAnsweredTextBytes)
		}
	}
	if len(b.FalsePositivePatterns) > reviewengine.MaxFalsePositivePatterns {
		return overEntries("falsePositivePatterns", reviewengine.MaxFalsePositivePatterns)
	}
	for i, p := range b.FalsePositivePatterns {
		if len(p.Reason) > reviewengine.MaxFalsePositiveReasonBytes {
			return overBytes(fmt.Sprintf("falsePositivePatterns[%d].reason", i), reviewengine.MaxFalsePositiveReasonBytes)
		}
	}
	if len(b.ArchDecisions) > reviewengine.MaxArchDecisions {
		return overEntries("archDecisions", reviewengine.MaxArchDecisions)
	}
	for i, d := range b.ArchDecisions {
		field := fmt.Sprintf("archDecisions[%d]", i)
		switch {
		case len(d.Decision) > reviewengine.MaxArchDecisionFieldBytes:
			return overBytes(field+".decision", reviewengine.MaxArchDecisionFieldBytes)
		case len(d.RejectedAlternative) > reviewengine.MaxArchDecisionFieldBytes:
			return overBytes(field+".rejectedAlternative", reviewengine.MaxArchDecisionFieldBytes)
		case len(d.ConventionConformance) > reviewengine.MaxArchDecisionFieldBytes:
			return overBytes(field+".conventionConformance", reviewengine.MaxArchDecisionFieldBytes)
		}
	}
	if len(b.Conventions.Files) > reviewengine.MaxConventionsFiles {
		return overEntries("conventions.files", reviewengine.MaxConventionsFiles)
	}
	for i, f := range b.Conventions.Files {
		if len(f.Content) > reviewengine.MaxConventionsFileBytes {
			return overBytes(fmt.Sprintf("conventions.files[%d].content", i), reviewengine.MaxConventionsFileBytes)
		}
	}
	return nil
}

func bundleInvalid(field, why string) error {
	return fmt.Errorf("%w: %s: %s", ErrBundleInvalid, field, why)
}

func overBytes(field string, limit int) error {
	return fmt.Errorf("%w: %s: over %d bytes", ErrBundleInvalid, field, limit)
}

func overEntries(field string, limit int) error {
	return fmt.Errorf("%w: %s: over %d entries", ErrBundleInvalid, field, limit)
}

// ServerFactsFromBundle is the server's facts for a verdict an engine run
// on b returns, the one place they are taken from a bundle: the host's
// preflight reads them here, and the ingest reads them from the bundle
// stored on the attempt's turn, so the two never disagree. The
// depth is the bundle's. Sources are always instructed: the engine's
// instruction asks every finding for one. The severity rubric is 0 here:
// it changes no check (reviewpost.VerdictInput.SeverityRubric), and the
// ingest reads it from the engine digest's manifest.
func ServerFactsFromBundle(b restdtos.ReviewEngineBundle) ServerFacts {
	return ServerFacts{
		ReviewDepth:      reviewtriage.ReviewDepth(b.Depth),
		SourceInstructed: true,
	}
}

// PreflightRunRecord is the host's check of a run record body before it
// posts it, against the bundle it ran on (technical plan §26.4, D-15): the
// body decoded as the ingest decodes it (DecodeRunRecord), the payload
// converted with ServerFactsFromBundle, then reviewengine.Preflight (the
// commit against b's head, the record's structure, its agreement with the
// payload) and reviewpost.ValidateVerdictInput, in the ingest's order. It
// never reads the relay's ledger or the expected digest, so passing it is
// not acceptance: the ingest can still refuse the record (409 on the
// engine, 503 or 422 on the relay). Its refusals wrap the errors the
// ingest's would, so RunRecordStatus maps them alike; a payload refused by
// ValidateVerdictInput keeps that package's error, the verdict endpoint's
// 400. b is a bundle ValidateBundle passed.
func PreflightRunRecord(b restdtos.ReviewEngineBundle, body []byte) error {
	rec, _, err := DecodeRunRecord(bytes.NewReader(body))
	if err != nil {
		return err
	}
	in := ToVerdictInput(rec.Verdict, ServerFactsFromBundle(b))
	if err := reviewengine.Preflight(ToRunRecord(rec), in, b.Head); err != nil {
		return err
	}
	return reviewpost.ValidateVerdictInput(in)
}
