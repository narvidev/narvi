package reviewengine

import (
	"fmt"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// RelayLedger is the relay's own count of the model calls each pass made,
// each pass calling the relay under a sub-token the relay issued for it, so
// a call's pass is the relay's record, never the host's. Read is false when
// the ledger could not be read; nothing produces a read ledger yet, so no
// record can be read until the relay keeps one.
type RelayLedger struct {
	Read  bool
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
// no call for), and the relay's call count.
type PassReading struct {
	Pass    Pass
	Claimed Status
	Read    Status
	Calls   int
}

// Reading is what ReadRunRecord concludes. Its three slots are the ones
// the turn's sub-task trace fills today, under the same conditions, so the
// caller sets VerdictInput.CounterReviewCorroborated and AdditionsTrace
// from them and stores FactCheckCorroborated on the verdict, and
// reviewpost.BuildVerdict is unchanged: a counter-review read NotRun floors
// the class through BuildVerdict's own substitution.
type Reading struct {
	Passes []PassReading
	// CounterReviewCorroborated: on the deep path with counterReview done,
	// whether counter_review reads ran; false otherwise.
	CounterReviewCorroborated bool
	// AdditionsTrace: on the deep path with additionsFactCheck done,
	// AdditionsTraceRunFound when additions_fact_check and counter_review
	// both read ran (the trace's rule: a run over the additions follows a
	// counter-review that ran), AdditionsTraceNoRunFound when not;
	// AdditionsTraceUnread otherwise.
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
// with no relayed call reading NotRun, and a primary read NotRun refuses the
// record (ErrPrimaryNotRelayed). A pass claimed skipped or failed keeps its
// claim whatever the ledger says. in is the payload as
// verdictwire.ToVerdictInput converted it; ValidateVerdictInput remains the
// caller's, after it sets the slots, as today.
func ReadRunRecord(rec RunRecord, in reviewpost.VerdictInput, at AttemptFacts, ledger RelayLedger) (Reading, error) {
	if at.Head == "" {
		return Reading{}, fmt.Errorf("%w: the attempt has no recorded head", ErrRunRecordCommit)
	}
	if rec.CheckedOutCommit != at.Head {
		if commitPattern.MatchString(rec.CheckedOutCommit) {
			return Reading{}, fmt.Errorf("%w: the record names %s, the attempt's head is %s", ErrRunRecordCommit, rec.CheckedOutCommit, at.Head)
		}
		return Reading{}, fmt.Errorf("%w: the record's commit is not 40 lowercase hexadecimal characters, the attempt's head is %s", ErrRunRecordCommit, at.Head)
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
