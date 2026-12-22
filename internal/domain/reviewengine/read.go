package reviewengine

import (
	"fmt"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// RelayLedger is the relay's own record of an attempt's model calls, by
// pass: each pass calls the relay under a sub-token the relay issued for
// that pass alone, so a call counts for the pass whose sub-token it was made
// under. That is the pass the host chose when it called, not proof of what
// its process did with the answer: a pass's reading rests on the relay's
// count, not on the host's statement alone. Read is false when the ledger
// could not be read whole; nothing produces a read ledger yet, so no record
// can be read until the relay keeps one.
type RelayLedger struct {
	Read bool
	// Calls counts, for each pass, the calls made under its sub-token that
	// the provider answered: a call the relay refused, the provider failed
	// or left unanswered counts for none. A pass absent from the map made
	// no such call.
	Calls map[Pass]int
}

// AttemptFacts are what the server knows of the attempt a record is posted
// for, never from the record. The attempt's depth is the payload's
// VerdictInput.ReviewDepth, which verdictwire.ToVerdictInput takes from the
// same turn, so it has one source.
type AttemptFacts struct {
	// Head is the attempt's turns.review_head_sha, "" when none was
	// recorded.
	Head string
	// ExpectedDigest is the engine digest the attempt expects, "" when the
	// caller knows none, in which case the record's is not compared.
	ExpectedDigest string
}

// PassReading is one pass as the reading concludes: what the host claimed,
// what is read (the claim, or NotRun for a claimed run the relay recorded
// no answered call for), and the relay's count of answered calls.
type PassReading struct {
	Pass    Pass
	Claimed Status
	Read    Status
	Calls   int
}

// Reading is what ReadRunRecord concludes. Its three slots are the ones
// the turn's sub-task trace fills today, set under the same conditions, so
// the caller sets VerdictInput.CounterReviewCorroborated and AdditionsTrace
// from them and stores FactCheckCorroborated on the verdict, and
// reviewpost.BuildVerdict is unchanged: a counter-review read NotRun floors
// the class through BuildVerdict's own substitution. A pass reads ran on
// one answered call under its sub-token, where the trace asks for a
// sub-agent that completed: a host that states a pass ran after one
// answered call and a failure is read as having run, which can lift the
// class from needs_human to auto when that pass is the counter-review.
type Reading struct {
	Passes []PassReading
	// CounterReviewCorroborated: on the deep path with counterReview done,
	// whether counter_review reads ran; false otherwise.
	CounterReviewCorroborated bool
	// AdditionsTrace: on the deep path with additionsFactCheck done,
	// AdditionsTraceRunFound when additions_fact_check and counter_review
	// both read ran, both passes relayed, AdditionsTraceNoRunFound when
	// not; AdditionsTraceUnread otherwise. A count per pass carries no
	// order: unlike the trace, which asks for a fact-check started after
	// every counter-reviewer event, the reading cannot see a counter-review
	// run again after the additions' fact-check.
	AdditionsTrace reviewpost.AdditionsTrace
	// FactCheckCorroborated: with factCheck done, whether fact_check reads
	// ran; nil otherwise.
	FactCheckCorroborated *bool
}

// ReadRunRecord reads a record against its attempt and the relay's ledger,
// in this order: the commit must be the attempt's head, and an attempt with
// no recorded head refuses every record (ErrRunRecordCommit); the engine
// digest must be the expected one when one is known (ErrRunRecordEngine);
// the record's structure and its agreement with the payload
// (ValidateRunRecord, CheckAgreement: ErrRunRecordInvalid); the ledger must
// have been read (ErrRelayUnread); then each pass is read, a claimed run
// with no answered relayed call reading NotRun, and a primary read NotRun refuses the
// record (ErrPrimaryNotRelayed). A pass claimed skipped or failed keeps its
// claim whatever the ledger says. in is the payload as
// verdictwire.ToVerdictInput converted it; ValidateVerdictInput remains the
// caller's, after it sets the slots, as today.
func ReadRunRecord(rec RunRecord, in reviewpost.VerdictInput, at AttemptFacts, ledger RelayLedger) (Reading, error) {
	if err := checkCommit(rec.CheckedOutCommit, at.Head); err != nil {
		return Reading{}, err
	}
	if at.ExpectedDigest != "" && rec.EngineDigest != at.ExpectedDigest {
		if digestPattern.MatchString(rec.EngineDigest) {
			return Reading{}, fmt.Errorf("%w: the record names %s, the attempt expects %s", ErrRunRecordEngine, rec.EngineDigest, at.ExpectedDigest)
		}
		return Reading{}, fmt.Errorf("%w: the record's digest is malformed, the attempt expects %s", ErrRunRecordEngine, at.ExpectedDigest)
	}
	if err := ValidateRunRecord(rec, in.ReviewDepth); err != nil {
		return Reading{}, err
	}
	if err := CheckAgreement(rec, in); err != nil {
		return Reading{}, err
	}
	if !ledger.Read {
		return Reading{}, ErrRelayUnread
	}

	reading := Reading{Passes: make([]PassReading, 0, len(rec.Passes))}
	read := make(map[Pass]Status, len(rec.Passes))
	for _, p := range rec.Passes {
		calls := ledger.Calls[p.Pass]
		status := p.Status
		if status == StatusRan && calls < 1 {
			status = NotRun
		}
		read[p.Pass] = status
		reading.Passes = append(reading.Passes, PassReading{Pass: p.Pass, Claimed: p.Status, Read: status, Calls: calls})
	}
	if read[PassPrimary] == NotRun {
		return Reading{}, ErrPrimaryNotRelayed
	}

	deep := in.ReviewDepth == reviewtriage.DepthDeep
	if deep && in.CounterReview == review.CounterReviewDone {
		reading.CounterReviewCorroborated = read[PassCounterReview] == StatusRan
	}
	if deep && in.AdditionsFactCheck == reviewpost.FactCheckDone {
		reading.AdditionsTrace = reviewpost.AdditionsTraceNoRunFound
		if read[PassAdditionsFactCheck] == StatusRan && read[PassCounterReview] == StatusRan {
			reading.AdditionsTrace = reviewpost.AdditionsTraceRunFound
		}
	}
	if in.FactCheck == reviewpost.FactCheckDone {
		corroborated := read[PassFactCheck] == StatusRan
		reading.FactCheckCorroborated = &corroborated
	}
	return reading, nil
}

// checkCommit refuses a record's commit unless it is head, the attempt's,
// and refuses every commit when head is "" (ErrRunRecordCommit). The
// record's commit is named only when it is 40 lowercase hexadecimal
// characters, never otherwise quoted.
func checkCommit(commit, head string) error {
	if head == "" {
		return fmt.Errorf("%w: the attempt has no recorded head", ErrRunRecordCommit)
	}
	if commit != head {
		if commitPattern.MatchString(commit) {
			return fmt.Errorf("%w: the record names %s, the attempt's head is %s", ErrRunRecordCommit, commit, head)
		}
		return fmt.Errorf("%w: the record's commit is not 40 lowercase hexadecimal characters, the attempt's head is %s", ErrRunRecordCommit, head)
	}
	return nil
}

// Preflight is what a host checks of its own record before posting it,
// against the bundle it ran on, whose head is the attempt's: the commit,
// then ValidateRunRecord and CheckAgreement, in ReadRunRecord's order, so
// the host meets the first refusal the ingest would give, the engine's
// digest and the relay's ledger aside. The host knows neither the digest
// the attempt expects nor the relay's count, so a record Preflight passes
// can still be refused at ingest (ErrRunRecordEngine, ErrRelayUnread,
// ErrPrimaryNotRelayed), and a pass is never read from it. in is the
// payload as verdictwire.ToVerdictInput converted it with the bundle's
// facts; ValidateVerdictInput is the caller's, after, as at ingest.
func Preflight(rec RunRecord, in reviewpost.VerdictInput, head string) error {
	if err := checkCommit(rec.CheckedOutCommit, head); err != nil {
		return err
	}
	if err := ValidateRunRecord(rec, in.ReviewDepth); err != nil {
		return err
	}
	return CheckAgreement(rec, in)
}
