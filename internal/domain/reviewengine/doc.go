// Package reviewengine reads what one run of the review engine returns
// (technical plan §26.4, D-15): the run record, read against the attempt it
// was dispatched for and against the relay's record of the model calls made
// under each pass's sub-token, so a pass's status rests on the relay's
// count, not on the host's statement alone. A call's pass is the one whose
// sub-token the host called under; the relay cannot see what the host's
// process did with the answer.
//
// Every function here is pure per §11: no I/O, no clock, no randomness. The
// types are the package's own, so no generated contract type is imported:
// internal/adapters/inbound/verdictwire decodes the wire record
// (contracts' PostReviewRunRecordRequest) and converts it into RunRecord,
// as it converts a verdict into reviewpost.VerdictInput. The payload part of
// a record is that VerdictInput, converted from the record's verdict bytes
// by verdictwire's one parsing path.
//
// What a reading feeds is exactly what the turn's sub-task trace feeds
// today (VerdictInput.CounterReviewCorroborated and AdditionsTrace, and the
// fact-check measurement), so reviewpost.BuildVerdict and its floors stay
// as they are. The class is never read from a record: reviewpost computes
// it at ingest.
//
// It also holds the bundle's limits, the bounds the composer cuts a
// ReviewEngineBundle to and an engine refuses a bundle past
// (verdictwire.ValidateBundle checks them on the wire type), ModelProblem,
// the one check on a model's name in a bundle and in a record, and Preflight,
// the part of the reading a host runs on its own record before posting it:
// the commit, the structure and the agreement, never the digest or the
// relay's ledger, which only the ingest knows.
//
// Nothing in production calls this package yet: the composer, the engine
// and its host, the ingest that reads a record, and the relay ledger it
// reads it against come later in the technical plan's §26.4 chain.
package reviewengine
