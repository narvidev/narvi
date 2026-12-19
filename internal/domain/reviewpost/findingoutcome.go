package reviewpost

import "errors"

// Outcome is what a review states, after checking at its head, about a
// finding its turn's already-answered block listed (§22.1.2's amendment,
// §21.5): a typed per-finding outcome of the verdict payload
// (PostReviewVerdictRequest.findingOutcomes), never read from free text.
// The list is closed; the payload is client-to-platform, so a later value
// is a MINOR of the contract.
type Outcome string

// OutcomeFixed states that the defect a listed finding describes is gone at
// the verdict's head. A finding still present takes no outcome: the review
// says nothing about it, and the finding stays as it is.
const OutcomeFixed Outcome = "fixed"

// FindingOutcome is one entry of a verdict payload's findingOutcomes, as
// posted: the identifier the already-answered block showed the finding with
// (the first FindingOutcomeIDLen characters of its identity hash) and the
// outcome. The server never takes an identity from the model: the
// identifier only selects among the identities the turn was given
// (MatchOutcomes).
type FindingOutcome struct {
	ID      string
	Outcome Outcome
}

// FindingOutcomeIDLen is the length of the identifier a finding is listed
// with in the already-answered block (shortIdentity), and the only length a
// posted identifier may have.
const FindingOutcomeIDLen = shortIdentityLen

// MaxFindingOutcomes caps findingOutcomes: no turn is given that many
// findings, and a longer list is refused as malformed rather than read.
const MaxFindingOutcomes = 200

// The errors ValidateVerdictInput returns for a malformed findingOutcomes,
// each a 400 at the verdict endpoint. An absent or empty list is never
// refused: a model that states no outcome posts as before.
var (
	// ErrTooManyFindingOutcomes: more than MaxFindingOutcomes entries.
	ErrTooManyFindingOutcomes = errors.New("reviewpost: findingOutcomes holds more than 200 entries")
	// ErrInvalidFindingOutcomeID: an id that is not 12 lowercase
	// hexadecimal characters, the identifier the already-answered block
	// lists a finding with.
	ErrInvalidFindingOutcomeID = errors.New("reviewpost: findingOutcomes id must be the 12 lowercase hexadecimal characters an already-answered finding is listed with")
	// ErrInvalidFindingOutcome: an outcome other than fixed.
	ErrInvalidFindingOutcome = errors.New("reviewpost: findingOutcomes outcome must be fixed")
	// ErrDuplicateFindingOutcome: one id named twice.
	ErrDuplicateFindingOutcome = errors.New("reviewpost: findingOutcomes names an id more than once")
)

// validateFindingOutcomes refuses a malformed findingOutcomes, in a fixed
// order: the count, then each entry in payload order (its id, then its
// outcome, then whether an earlier entry named the same id).
func validateFindingOutcomes(outcomes []FindingOutcome) error {
	if len(outcomes) > MaxFindingOutcomes {
		return ErrTooManyFindingOutcomes
	}
	seen := make(map[string]bool, len(outcomes))
	for _, o := range outcomes {
		if !isFindingOutcomeID(o.ID) {
			return ErrInvalidFindingOutcomeID
		}
		switch o.Outcome {
		case OutcomeFixed:
		default:
			return ErrInvalidFindingOutcome
		}
		if seen[o.ID] {
			return ErrDuplicateFindingOutcome
		}
		seen[o.ID] = true
	}
	return nil
}

// isFindingOutcomeID reports whether id is FindingOutcomeIDLen lowercase
// hexadecimal characters.
func isFindingOutcomeID(id string) bool {
	if len(id) != FindingOutcomeIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// MatchedOutcome is a posted outcome resolved to the identity of the one
// finding the turn was given that it names.
type MatchedOutcome struct {
	IdentityHash string
	Outcome      Outcome
}

// MatchOutcomes resolves outcomes against given, the identity hashes the
// turn's already-answered block listed (turns.review_given_findings, the
// reminded turn's for a reminder). An outcome matches when its id is
// exactly FindingOutcomeIDLen characters long and is the leading part of
// exactly one given identity; an id of another length, one that names no
// given identity, and one that names two are ignored, and returned in
// ignored, in payload order, for the caller to log. A turn given nothing
// (given nil or empty: a turn inserted before the record, or one whose
// block listed no finding) matches nothing. matched is in given's order,
// one entry per identity. Pure: it reads no store and decides nothing; the
// caller records the matches in the verdict's history.
func MatchOutcomes(outcomes []FindingOutcome, given []string) (matched []MatchedOutcome, ignored []string) {
	if len(outcomes) == 0 {
		return nil, nil
	}
	byID := make(map[string][]string, len(given))
	seenGiven := make(map[string]bool, len(given))
	for _, hash := range given {
		if seenGiven[hash] || len(hash) < FindingOutcomeIDLen {
			continue
		}
		seenGiven[hash] = true
		id := hash[:FindingOutcomeIDLen]
		byID[id] = append(byID[id], hash)
	}
	resolved := make(map[string]Outcome, len(outcomes))
	for _, o := range outcomes {
		hashes := byID[o.ID]
		if len(o.ID) != FindingOutcomeIDLen || len(hashes) != 1 {
			ignored = append(ignored, o.ID)
			continue
		}
		if _, dup := resolved[hashes[0]]; dup {
			ignored = append(ignored, o.ID)
			continue
		}
		resolved[hashes[0]] = o.Outcome
	}
	seen := make(map[string]bool, len(resolved))
	for _, hash := range given {
		outcome, ok := resolved[hash]
		if !ok || seen[hash] {
			continue
		}
		seen[hash] = true
		matched = append(matched, MatchedOutcome{IdentityHash: hash, Outcome: outcome})
	}
	return matched, ignored
}
