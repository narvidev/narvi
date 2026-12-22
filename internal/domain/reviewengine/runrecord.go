package reviewengine

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"unicode"
	"unicode/utf8"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// Pass names one pass of an engine run: the contract's closed list.
type Pass string

const (
	// PassPrimary is the primary review, the one pass every run makes.
	PassPrimary Pass = "primary"
	// PassFactCheck is the diff-only fact-check of the primary's findings.
	PassFactCheck Pass = "fact_check"
	// PassArchitectureRecap is the architecture recap (deep path).
	PassArchitectureRecap Pass = "architecture_recap"
	// PassCounterReview is the adversarial counter-review (deep path).
	PassCounterReview Pass = "counter_review"
	// PassAdditionsFactCheck is the fact-check of what the counter-review
	// added (deep path).
	PassAdditionsFactCheck Pass = "additions_fact_check"
	// PassSynthesis writes the verdict.
	PassSynthesis Pass = "synthesis"
)

// Passes lists every pass, in the order an engine runs them.
func Passes() []Pass {
	return []Pass{PassPrimary, PassFactCheck, PassArchitectureRecap, PassCounterReview, PassAdditionsFactCheck, PassSynthesis}
}

// deepOnly reports whether a pass belongs to the deep path alone, so the
// light path lists it skipped with ReasonLightPath, or not at all.
func (p Pass) deepOnly() bool {
	return p == PassArchitectureRecap || p == PassCounterReview || p == PassAdditionsFactCheck
}

// checksFindings reports whether a pass is given findings to check, so it
// reports how many (InputFindings) and how many it removed (Killed).
func (p Pass) checksFindings() bool {
	return p == PassFactCheck || p == PassCounterReview || p == PassAdditionsFactCheck
}

func (p Pass) known() bool {
	for _, q := range Passes() {
		if p == q {
			return true
		}
	}
	return false
}

// Status is what a host states of a pass, or, for NotRun, what the reading
// concludes.
type Status string

const (
	// StatusRan is a pass the host states it ran.
	StatusRan Status = "ran"
	// StatusSkipped is a pass the host states it did not run, by design.
	StatusSkipped Status = "skipped"
	// StatusFailed is a pass the host states it started and could not
	// finish.
	StatusFailed Status = "failed"
	// NotRun is the reading's own status: a pass the host states as run
	// with no model call the relay recorded for it. A host never posts it
	// (ValidateRunRecord refuses it), as a reviewer never posts
	// review.CounterReviewUncorroborated.
	NotRun Status = "not_run"
)

// Reason says why a pass was skipped or failed: the closed list the
// platform checks, the contract's field being a string with no schema enum.
type Reason string

const (
	// ReasonLightPath is a pass the light path does not run.
	ReasonLightPath Reason = "light_path"
	// ReasonBudget is the optional passes' cost ceiling, reached.
	ReasonBudget Reason = "budget"
	// ReasonNoInput is a pass with nothing to work on.
	ReasonNoInput Reason = "no_input"
	// ReasonDeadline is the attempt's deadline, come first.
	ReasonDeadline Reason = "deadline"
	// ReasonModelError is an error the model returned.
	ReasonModelError Reason = "model_error"
	// ReasonInvalidOutput is model output the engine could not read.
	ReasonInvalidOutput Reason = "invalid_output"
)

// Reasons lists every reason a record may state.
func Reasons() []Reason {
	return []Reason{ReasonLightPath, ReasonBudget, ReasonNoInput, ReasonDeadline, ReasonModelError, ReasonInvalidOutput}
}

func knownReason(s string) bool {
	for _, r := range Reasons() {
		if Reason(s) == r {
			return true
		}
	}
	return false
}

// PassRecord is one pass as the host states it. A nil pointer is a field
// the record left absent or null.
type PassRecord struct {
	Pass          Pass
	Status        Status
	Reason        *string
	Model         *string
	InputSha256   *string
	InputFindings *int
	Killed        *int
	Added         *int
}

// RunRecord is a run record without its payload: the payload is the
// reviewpost.VerdictInput every function here takes beside it.
type RunRecord struct {
	CheckedOutCommit string
	EngineDigest     string
	PromptHashes     map[string]string
	Passes           []PassRecord
}

const (
	// MaxPromptHashes bounds the prompt units a record may name.
	MaxPromptHashes = 64
	// MaxPromptUnitNameBytes bounds one prompt unit's name.
	MaxPromptUnitNameBytes = 64
	// MaxModelBytes bounds a model's name, a bundle's or the one a pass
	// states it ran on (ModelProblem): room for a provider, a slash and an
	// added model's id of 128 characters.
	MaxModelBytes = 200
)

var (
	commitPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	sha256HexPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	promptUnitPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// The refusals a reading can return, each wrapped with what it names.
// verdictwire.RunRecordStatus maps each to its HTTP status.
var (
	// ErrRunRecordInvalid: the record is malformed or disagrees with its
	// own payload. The wrapped text names the field, never a value the host
	// wrote.
	ErrRunRecordInvalid = errors.New("invalid run record")
	// ErrRunRecordCommit: the record names another commit than the
	// attempt's head, or the attempt has no recorded head.
	ErrRunRecordCommit = errors.New("the run record's commit is not the attempt's head")
	// ErrRunRecordEngine: the record names another engine than the one the
	// attempt expects.
	ErrRunRecordEngine = errors.New("the run record's engine is not the one the attempt expects")
	// ErrRelayUnread: the relay's record of the attempt's model calls was
	// not read, so no pass can be read. Retryable.
	ErrRelayUnread = errors.New("the relay's record of the attempt's model calls was not read")
	// ErrPrimaryNotRelayed: the primary pass, claimed run, made no model
	// call the relay recorded, so the verdict rests on no relayed call.
	ErrPrimaryNotRelayed = errors.New("the primary pass made no model call the relay recorded")
)

func invalid(field, why string) error {
	return fmt.Errorf("%w: %s: %s", ErrRunRecordInvalid, field, why)
}

// ValidateRunRecord checks a record's own structure at the attempt's depth,
// without its payload: the engine digest's and the prompt hashes' format; a
// pass's model non-empty printable text of at most MaxModelBytes;
// each pass known, listed once, with a status a host may post, and a reason
// exactly when it did not run, from the closed list; the primary present
// and run; on the light path, each deep-path pass absent or skipped with
// ReasonLightPath, a reason no other pass or path may give; the counts on
// the passes that check findings only, required when such a pass ran, never
// negative, Killed never over InputFindings, Added the counter-review's
// alone. Any depth other than light is read with the deep path's rules.
// The first refusal is returned, wrapping ErrRunRecordInvalid.
func ValidateRunRecord(rec RunRecord, depth reviewtriage.ReviewDepth) error {
	if !digestPattern.MatchString(rec.EngineDigest) {
		return invalid("engineDigest", "not sha256: and 64 lowercase hexadecimal characters")
	}
	if err := validatePromptHashes(rec.PromptHashes); err != nil {
		return err
	}
	if len(rec.Passes) == 0 {
		return invalid("passes", "empty")
	}
	light := depth == reviewtriage.DepthLight
	seen := make(map[Pass]bool, len(rec.Passes))
	for i, p := range rec.Passes {
		if !p.Pass.known() {
			return invalid(fmt.Sprintf("passes[%d].pass", i), "not a pass this platform knows")
		}
		if seen[p.Pass] {
			return invalid(fmt.Sprintf("passes[%d] (%s)", i, p.Pass), "listed twice")
		}
		seen[p.Pass] = true
		if err := validatePass(fmt.Sprintf("passes[%d] (%s)", i, p.Pass), p, light); err != nil {
			return err
		}
	}
	if !seen[PassPrimary] {
		return invalid("passes", "no primary pass")
	}
	return nil
}

func validatePromptHashes(hashes map[string]string) error {
	if len(hashes) > MaxPromptHashes {
		return invalid("promptHashes", fmt.Sprintf("more than %d entries", MaxPromptHashes))
	}
	names := make([]string, 0, len(hashes))
	for name := range hashes {
		names = append(names, name)
	}
	sort.Strings(names)
	// A refusal names a unit by its index in name order, never by the name
	// the host chose.
	for i, name := range names {
		field := fmt.Sprintf("promptHashes, unit %d in name order", i)
		if len(name) > MaxPromptUnitNameBytes || !promptUnitPattern.MatchString(name) {
			return invalid(field, fmt.Sprintf("name not lowercase letters, digits and hyphens of at most %d bytes", MaxPromptUnitNameBytes))
		}
		if !digestPattern.MatchString(hashes[name]) {
			return invalid(field, "hash not sha256: and 64 lowercase hexadecimal characters")
		}
	}
	return nil
}

func validatePass(field string, p PassRecord, light bool) error {
	switch p.Status {
	case StatusRan, StatusSkipped, StatusFailed:
	default:
		return invalid(field+".status", "not ran, skipped or failed")
	}
	if p.Status == StatusRan {
		if p.Reason != nil {
			return invalid(field+".reason", "set on a pass that ran")
		}
	} else {
		if p.Reason == nil {
			return invalid(field+".reason", "required on a pass that did not run")
		}
		if !knownReason(*p.Reason) {
			return invalid(field+".reason", "not a reason this platform knows")
		}
	}
	if p.Reason != nil && Reason(*p.Reason) == ReasonLightPath {
		switch {
		case !p.Pass.deepOnly():
			return invalid(field+".reason", "light_path on a pass the light path runs")
		case !light:
			return invalid(field+".reason", "light_path on the deep path")
		case p.Status != StatusSkipped:
			return invalid(field+".reason", "light_path on a pass that failed")
		}
	}
	if light && p.Pass.deepOnly() && (p.Reason == nil || Reason(*p.Reason) != ReasonLightPath) {
		return invalid(field, "a deep-path pass on the light path, not skipped with light_path")
	}
	if p.Pass == PassPrimary && p.Status != StatusRan {
		return invalid(field+".status", "the primary pass did not run")
	}
	if p.Model != nil {
		if why := ModelProblem(*p.Model); why != "" {
			return invalid(field+".model", why)
		}
	}
	if p.InputSha256 != nil && !sha256HexPattern.MatchString(*p.InputSha256) {
		return invalid(field+".inputSha256", "not 64 lowercase hexadecimal characters")
	}
	return validateCounts(field, p)
}

// ModelProblem says why name is not one a bundle or a run record may carry,
// "" when it is: empty, over MaxModelBytes, or not printable text. One check
// for both, so a model a bundle names can always be stated back by the pass
// that ran on it. It never quotes name.
func ModelProblem(name string) string {
	switch {
	case name == "":
		return "empty"
	case len(name) > MaxModelBytes:
		return fmt.Sprintf("over %d bytes", MaxModelBytes)
	case !printable(name):
		return "not printable text"
	default:
		return ""
	}
}

// printable reports whether s is valid UTF-8 made of printable runes
// (unicode.IsPrint: letters, marks, numbers, punctuation, symbols and the
// ASCII space).
func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func validateCounts(field string, p PassRecord) error {
	counts := []struct {
		name string
		v    *int
	}{{"inputFindings", p.InputFindings}, {"killed", p.Killed}, {"added", p.Added}}
	for _, c := range counts {
		if c.v != nil && *c.v < 0 {
			return invalid(field+"."+c.name, "negative")
		}
	}
	if !p.Pass.checksFindings() {
		if p.InputFindings != nil {
			return invalid(field+".inputFindings", "set on a pass that checks no findings")
		}
		if p.Killed != nil {
			return invalid(field+".killed", "set on a pass that checks no findings")
		}
	}
	if p.Added != nil && p.Pass != PassCounterReview {
		return invalid(field+".added", "set on a pass other than the counter-review")
	}
	if p.Status != StatusRan {
		if p.Killed != nil {
			return invalid(field+".killed", "set on a pass that did not run")
		}
		if p.Added != nil {
			return invalid(field+".added", "set on a pass that did not run")
		}
		return nil
	}
	if p.Pass.checksFindings() {
		if p.InputFindings == nil {
			return invalid(field+".inputFindings", "required on a pass that ran")
		}
		if p.Killed == nil {
			return invalid(field+".killed", "required on a pass that ran")
		}
		if *p.Killed > *p.InputFindings {
			return invalid(field+".killed", "more than inputFindings")
		}
	}
	if p.Pass == PassCounterReview && p.Added == nil {
		return invalid(field+".added", "required on a counter-review that ran")
	}
	return nil
}

// CheckAgreement checks that a record's passes and its payload state the
// same run: factCheck is done exactly when the fact_check pass ran, with
// factCheckKilled equal to that pass's Killed; additionsFactCheck likewise
// with additions_fact_check; off the light path, counterReview is done
// exactly when counter_review ran. The light path's counterReview is not
// compared: BuildVerdict ignores it there, and ValidateRunRecord already
// refuses a counter-review run on that path. The first disagreement is
// returned, wrapping ErrRunRecordInvalid.
func CheckAgreement(rec RunRecord, in reviewpost.VerdictInput) error {
	byPass := make(map[Pass]PassRecord, len(rec.Passes))
	for _, p := range rec.Passes {
		byPass[p.Pass] = p
	}
	ran := func(p Pass) bool {
		r, ok := byPass[p]
		return ok && r.Status == StatusRan
	}

	if (in.FactCheck == reviewpost.FactCheckDone) != ran(PassFactCheck) {
		return invalid("passes (fact_check)", "factCheck is done exactly when the fact_check pass ran")
	}
	if ran(PassFactCheck) && intOrZero(byPass[PassFactCheck].Killed) != in.FactCheckKilled {
		return invalid("passes (fact_check).killed", "differs from factCheckKilled")
	}
	if in.ReviewDepth != reviewtriage.DepthLight && (in.CounterReview == review.CounterReviewDone) != ran(PassCounterReview) {
		return invalid("passes (counter_review)", "counterReview is done exactly when the counter_review pass ran")
	}
	if (in.AdditionsFactCheck == reviewpost.FactCheckDone) != ran(PassAdditionsFactCheck) {
		return invalid("passes (additions_fact_check)", "additionsFactCheck is done exactly when the additions_fact_check pass ran")
	}
	if ran(PassAdditionsFactCheck) && intOrZero(byPass[PassAdditionsFactCheck].Killed) != in.AdditionsFactCheckKilled {
		return invalid("passes (additions_fact_check).killed", "differs from additionsFactCheckKilled")
	}
	return nil
}

func intOrZero(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
