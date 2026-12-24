package verdictwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

// MaxBundleBytes caps a whole bundle as encoding/json encodes it:
// platform.MaxPromptFrameBytes, 32 MiB, the bound a review's prompt has
// today, so the two move together. Encoding grows text: '<', '>', '&' and
// most control characters take six bytes each, so a diff at its own bound
// takes at most 24 MiB and never passes this one by itself. When every text
// and list is within its bound and only the whole is past this one, nothing
// more is cut: the bundle is refused and the attempt is not composed, as a
// prompt over its frame fails its turn.
const MaxBundleBytes = platform.MaxPromptFrameBytes

// ErrBundleInvalid wraps every refusal of a review engine bundle by
// ValidateBundle. Its message names the field and the bound, never a value
// the bundle carries.
var ErrBundleInvalid = errors.New("invalid review engine bundle")

var (
	bundleCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	answeredIDPattern   = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

// ValidateBundle refuses a bundle an engine must not run on (technical plan
// §26.4, D-15). The composer runs it on the value it built, before it
// stores it; an engine runs it on the value it decoded, before anything
// else, and refuses the attempt on an error. A bundle it passes for the
// composer decodes, and passes it again, on the engine's side.
//
// It checks, in this order, and returns the first refusal, wrapping
// ErrBundleInvalid:
//   - the mode, reviewengine.ModeWhole alone, and the depth, light or deep;
//   - the head, and base.sha and stack.ultimateBaseSha when they are not
//     null: 40 lowercase hexadecimal characters. The generated decoder
//     checks no pattern on a nullable field;
//   - each model by reviewengine.ModelProblem, a run record's own check;
//   - each list: present, never nil, which encodes as the null the contract
//     refuses, and within its bound;
//   - each text: within its bound, in bytes, and valid UTF-8, since
//     encoding/json replaces each invalid byte by three and a text within
//     its bound here could be past it once decoded;
//   - each already-answered id, which a verdict's findingOutcomes are
//     matched on;
//   - the encoded bundle against MaxBundleBytes, then decoded again with
//     the generated type, which checks the rest of the contract: the
//     required texts, the other patterns, the enums and the minimums. That
//     refusal names the part of the bundle, not why, because the decoder's
//     error can quote a value.
func ValidateBundle(b restdtos.ReviewEngineBundle) error {
	if string(b.Mode) != reviewengine.ModeWhole {
		return bundleInvalid("mode", "not a mode this engine runs")
	}
	switch reviewtriage.ReviewDepth(b.Depth) {
	case reviewtriage.DepthLight, reviewtriage.DepthDeep:
	default:
		return bundleInvalid("depth", "neither light nor deep")
	}
	if err := checkBundleCommits(b); err != nil {
		return err
	}
	if err := checkBundleModels(b); err != nil {
		return err
	}
	if err := checkBundleLists(b); err != nil {
		return err
	}
	for _, t := range bundleTexts(b) {
		if t.limit != 0 && len(t.value) > t.limit {
			return bundleInvalid(t.field, fmt.Sprintf("over %d bytes", t.limit))
		}
		if !utf8.ValidString(t.value) {
			return bundleInvalid(t.field, "not valid UTF-8")
		}
	}
	for i, f := range b.AlreadyAnswered {
		if !answeredIDPattern.MatchString(f.Id) {
			return bundleInvalid(fmt.Sprintf("alreadyAnswered[%d].id", i), "not 12 lowercase hexadecimal characters")
		}
	}
	encoded, err := json.Marshal(b)
	if err != nil {
		return bundleInvalid("the bundle", "does not encode as JSON")
	}
	if len(encoded) > MaxBundleBytes {
		return bundleInvalid("the bundle", fmt.Sprintf("encodes past %d bytes", MaxBundleBytes))
	}
	var decoded restdtos.ReviewEngineBundle
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return bundleInvalid(refusedField(b), "the contract's decoder refuses it")
	}
	return nil
}

// refusedField names the part of b the contract's decoder refuses, each
// decoded on its own: the decoder's own error can quote a value.
func refusedField(b restdtos.ReviewEngineBundle) string {
	for _, part := range []struct {
		field          string
		value, decoded any
	}{
		{"request.trigger", b.Request.Trigger, new(restdtos.ReviewEngineInvocationTrigger)},
		{"request", b.Request, new(restdtos.ReviewEngineInvocation)},
		{"pullRequest", b.PullRequest, new(restdtos.ReviewEnginePullRequest)},
		{"base", b.Base, new(restdtos.ReviewEngineBase)},
		{"stack", b.Stack, new(*restdtos.ReviewEngineBundleStack)},
		{"diff", b.Diff, new(*restdtos.ReviewEngineBundleDiff)},
		{"models", b.Models, new(restdtos.ReviewEngineModels)},
		{"budget", b.Budget, new(restdtos.ReviewEngineBudget)},
		{"alreadyAnswered", b.AlreadyAnswered, new([]restdtos.ReviewEngineAnsweredFinding)},
		{"falsePositivePatterns", b.FalsePositivePatterns, new([]restdtos.ReviewEngineFalsePositivePattern)},
		{"archDecisions", b.ArchDecisions, new([]restdtos.ReviewEngineArchDecision)},
		{"conventions.defaultBranch", b.Conventions.DefaultBranch, new(restdtos.ReviewEngineBranch)},
		{"conventions.files", b.Conventions.Files, new([]restdtos.ReviewEngineConventionsFile)},
	} {
		raw, err := json.Marshal(part.value)
		if err == nil {
			err = json.Unmarshal(raw, part.decoded)
		}
		if err != nil {
			return part.field
		}
	}
	return "the bundle"
}

// checkBundleCommits checks the head, and the two commits that may be null.
func checkBundleCommits(b restdtos.ReviewEngineBundle) error {
	commits := []struct {
		field string
		sha   *string
	}{{"head", &b.Head}, {"base.sha", b.Base.Sha}}
	if b.Stack != nil {
		commits = append(commits, struct {
			field string
			sha   *string
		}{"stack.ultimateBaseSha", b.Stack.UltimateBaseSha})
	}
	for _, c := range commits {
		if c.sha != nil && !bundleCommitPattern.MatchString(*c.sha) {
			return bundleInvalid(c.field, "not 40 lowercase hexadecimal characters")
		}
	}
	return nil
}

// checkBundleModels checks each model's name.
func checkBundleModels(b restdtos.ReviewEngineBundle) error {
	if why := reviewengine.ModelProblem(b.Models.Primary.Model); why != "" {
		return bundleInvalid("models.primary.model", why)
	}
	if c := b.Models.CounterReviewer; c != nil {
		if why := reviewengine.ModelProblem(c.Model); why != "" {
			return bundleInvalid("models.counterReviewer.model", why)
		}
	}
	return nil
}

// checkBundleLists checks that each list is present and within its bound.
func checkBundleLists(b restdtos.ReviewEngineBundle) error {
	for _, l := range []struct {
		field  string
		absent bool
		n      int
		limit  int
	}{
		{"alreadyAnswered", b.AlreadyAnswered == nil, len(b.AlreadyAnswered), reviewengine.MaxAnsweredFindings},
		{"falsePositivePatterns", b.FalsePositivePatterns == nil, len(b.FalsePositivePatterns), reviewengine.MaxFalsePositivePatterns},
		{"archDecisions", b.ArchDecisions == nil, len(b.ArchDecisions), reviewengine.MaxArchDecisions},
		{"conventions.files", b.Conventions.Files == nil, len(b.Conventions.Files), reviewengine.MaxConventionsFiles},
	} {
		if l.absent {
			return bundleInvalid(l.field, "absent, not an empty list")
		}
		if l.n > l.limit {
			return bundleInvalid(l.field, fmt.Sprintf("over %d entries", l.limit))
		}
	}
	return nil
}

// boundedText is one of a bundle's texts and its bound in bytes, 0 for a
// text only the whole bundle's bound holds.
type boundedText struct {
	field string
	value string
	limit int
}

// bundleTexts lists every free text of b, in the schema's order. The other
// strings are the models (checkBundleModels), the ids, the commits, and the
// enums and blob ids the generated decoder checks.
func bundleTexts(b restdtos.ReviewEngineBundle) []boundedText {
	texts := []boundedText{
		{"base.ref", b.Base.Ref, reviewengine.MaxRefBytes},
		{"models.primary.effort", stringField(b.Models.Primary.Effort), reviewengine.MaxModelBytes},
		{"pullRequest.repository", b.PullRequest.Repository, 0},
		{"pullRequest.title", b.PullRequest.Title, reviewengine.MaxTitleBytes},
		{"pullRequest.body", b.PullRequest.Body, reviewengine.MaxPullRequestBodyBytes},
		{"request.text", b.Request.Text, reviewengine.MaxRequestTextBytes},
	}
	if b.Diff != nil {
		texts = append(texts, boundedText{"diff.text", b.Diff.Text, reviewengine.MaxDiffBytes})
	}
	if b.Stack != nil {
		texts = append(texts, boundedText{"stack.ultimateBaseRef", b.Stack.UltimateBaseRef, reviewengine.MaxRefBytes})
	}
	for i, f := range b.AlreadyAnswered {
		field := fmt.Sprintf("alreadyAnswered[%d]", i)
		texts = append(texts,
			boundedText{field + ".kind", f.Kind, 0},
			boundedText{field + ".filePath", f.FilePath, reviewengine.MaxAnsweredPathBytes},
			boundedText{field + ".description", f.Description, reviewengine.MaxAnsweredTextBytes},
			boundedText{field + ".rebuttal", stringField(f.Rebuttal), reviewengine.MaxAnsweredTextBytes},
		)
	}
	for i, p := range b.FalsePositivePatterns {
		texts = append(texts, boundedText{fmt.Sprintf("falsePositivePatterns[%d].reason", i), p.Reason, reviewengine.MaxFalsePositiveReasonBytes})
	}
	for i, d := range b.ArchDecisions {
		field := fmt.Sprintf("archDecisions[%d]", i)
		texts = append(texts,
			boundedText{field + ".decision", d.Decision, reviewengine.MaxArchDecisionFieldBytes},
			boundedText{field + ".rejectedAlternative", d.RejectedAlternative, reviewengine.MaxArchDecisionFieldBytes},
			boundedText{field + ".conventionConformance", d.ConventionConformance, reviewengine.MaxArchDecisionFieldBytes},
		)
	}
	texts = append(texts, boundedText{"conventions.defaultBranch.ref", b.Conventions.DefaultBranch.Ref, reviewengine.MaxRefBytes})
	for i, f := range b.Conventions.Files {
		field := fmt.Sprintf("conventions.files[%d]", i)
		texts = append(texts,
			boundedText{field + ".path", f.Path, 0},
			boundedText{field + ".content", f.Content, reviewengine.MaxConventionsFileBytes},
		)
	}
	return texts
}

func bundleInvalid(field, why string) error {
	return fmt.Errorf("%w: %s: %s", ErrBundleInvalid, field, why)
}

// ServerFactsFromBundle is the server's facts for a verdict an engine run
// on b returns, the one place they are taken from a bundle: the host's
// preflight reads them here, and the ingest starts from them on the bundle
// stored on the attempt's turn. The depth is the bundle's. Sources are
// always instructed: the engine's instruction asks every finding for one.
//
// The class list is the one this build renders into every review
// instruction, the version review.PromptDefectClassListVersion reads back
// from such a prompt, so a medium or high finding must name its class and
// its scope here as at the verdict endpoint. An engine of another build may
// carry another version, so the ingest takes that version too from the
// engine digest's manifest.
//
// The severity rubric is 0 here, and the ingest must replace it with the
// version the engine digest's manifest names. It changes no check
// (reviewpost.VerdictInput.SeverityRubric), so the preflight does not need
// it, but it is stored on each finding, and at 0 an open low finding blocks
// the merge (reviewpost.StoredFinding.Standing) where from version 1 on it
// is optional: an ingest that kept the 0 would make every low finding of an
// engine run blocking.
func ServerFactsFromBundle(b restdtos.ReviewEngineBundle) ServerFacts {
	return ServerFacts{
		ReviewDepth:      reviewtriage.ReviewDepth(b.Depth),
		SourceInstructed: true,
		DefectClassList:  review.DefectClassListVersion,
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
