package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// ReviewFindingStore is a thin, pass-through wrapper around the
// sqlc-generated review_findings queries ("sentinels +
// suggestions", §17/§22.1) -- see migrations/000046_review_findings.up.sql's
// own doc comment for the table's full design. No caching, no retries, no
// business rules -- callers (internal/adapters/inbound/httpapi/
// reviewverdict.go, reviewfindings.go, internal/app/reviewcontext) decide
// what a missing row means for their own purposes.
type ReviewFindingStore struct {
	q *sqlcgen.Queries
}

// NewReviewFindingStore builds a ReviewFindingStore backed by pool.
func NewReviewFindingStore(pool *pgxpool.Pool) *ReviewFindingStore {
	return &ReviewFindingStore{q: sqlcgen.New(pool)}
}

// WithTx returns a ReviewFindingStore whose queries run on tx instead of
// the pool this store was built with -- mirrors every other store's own
// identical WithTx convention. reviewverdict.go's own upsert-findings-
// plus-enqueue-outbox write is this store's own first WithTx caller,
// exactly the "written in the same transaction as the state change"
// discipline §5.1/§21.1 already require of every other multi-write
// sequence in this codebase.
func (s *ReviewFindingStore) WithTx(tx pgx.Tx) *ReviewFindingStore {
	return &ReviewFindingStore{q: s.q.WithTx(tx)}
}

// Upsert creates-or-updates one review_findings row for
// (repoFullName, prNumber, identityHash) -- see UpsertReviewFinding's own
// generated doc comment for exactly which columns are preserved vs.
// overwritten on a re-report of the same identity.
func (s *ReviewFindingStore) Upsert(ctx context.Context, arg sqlcgen.UpsertReviewFindingParams) (sqlcgen.ReviewFinding, error) {
	row, _, err := s.UpsertPublication(ctx, arg)
	return row, err
}

// UpsertPublication is Upsert, also reporting whether this call created
// the row (§21.5): the verdict endpoint records that as the finding's first
// publication in its history.
func (s *ReviewFindingStore) UpsertPublication(ctx context.Context, arg sqlcgen.UpsertReviewFindingParams) (sqlcgen.ReviewFinding, bool, error) {
	row, err := s.q.UpsertReviewFinding(ctx, arg)
	if err != nil {
		return sqlcgen.ReviewFinding{}, false, err
	}
	return row.ReviewFinding, row.Inserted, nil
}

// Get fetches one finding by its own (repoFullName, prNumber, identityHash)
// key -- pgx.ErrNoRows (unwrapped) means no such finding was ever posted.
func (s *ReviewFindingStore) Get(ctx context.Context, repoFullName string, prNumber int32, identityHash string) (sqlcgen.ReviewFinding, error) {
	return s.q.GetReviewFinding(ctx, sqlcgen.GetReviewFindingParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
		IdentityHash: identityHash,
	})
}

// ListOpenAndRebutted returns every 'open'/'rebutted' finding for one PR,
// oldest-first -- internal/app/reviewcontext's own re-review reconciliation
// read (§22.1).
func (s *ReviewFindingStore) ListOpenAndRebutted(ctx context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ReviewFinding, error) {
	return s.q.ListOpenAndRebuttedReviewFindings(ctx, sqlcgen.ListOpenAndRebuttedReviewFindingsParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
	})
}

// ListAllForPR returns EVERY finding ever posted for one PR, regardless of
// status, oldest-first -- the merge readout's own collapsed appendix
// (§26.1 item 5, §12.2 item 2), unlike ListOpenAndRebutted's own narrower
// re-review-reconciliation scope above.
func (s *ReviewFindingStore) ListAllForPR(ctx context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ReviewFinding, error) {
	return s.q.ListAllReviewFindingsForPR(ctx, sqlcgen.ListAllReviewFindingsForPRParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
	})
}

// ListRebuttedWithRebutter returns one pull request's dismissed findings
// (status rebutted, §26.1), oldest first, each with who rebutted it: the
// decision inbox's Merge confirmation lists them. Display data only.
func (s *ReviewFindingStore) ListRebuttedWithRebutter(ctx context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ListRebuttedReviewFindingsWithRebutterRow, error) {
	return s.q.ListRebuttedReviewFindingsWithRebutter(ctx, sqlcgen.ListRebuttedReviewFindingsWithRebutterParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
	})
}

// MarkRebuttedAt records a maintainer+'s explicit dismissal (§22.1) made
// at headSHA, the head of the pull request's latest verdict when the person
// rebutted it (review_findings.rebutted_head_sha, §26.1), nil when it had
// none. Every rebuttal rewrites the head. pgx.ErrNoRows (unwrapped) means
// no finding with this identity hash exists on this PR at all.
func (s *ReviewFindingStore) MarkRebuttedAt(ctx context.Context, repoFullName string, prNumber int32, identityHash, rebuttalText string, rebuttedBy pgtype.UUID, headSHA *string) (sqlcgen.ReviewFinding, error) {
	return s.q.MarkReviewFindingRebutted(ctx, sqlcgen.MarkReviewFindingRebuttedParams{
		RepoFullName:    repoFullName,
		PrNumber:        prNumber,
		IdentityHash:    identityHash,
		RebuttalText:    &rebuttalText,
		RebuttedBy:      rebuttedBy,
		RebuttedHeadSha: headSHA,
	})
}

// MarkRebutted is MarkRebuttedAt with no head: a rebuttal whose head is not
// known, recorded as every rebuttal made before the column was (NULL). The
// rebut endpoint always calls MarkRebuttedAt.
func (s *ReviewFindingStore) MarkRebutted(ctx context.Context, repoFullName string, prNumber int32, identityHash, rebuttalText string, rebuttedBy pgtype.UUID) (sqlcgen.ReviewFinding, error) {
	return s.MarkRebuttedAt(ctx, repoFullName, prNumber, identityHash, rebuttalText, rebuttedBy, nil)
}

// MarkFixPending records that a sentinel-auto-fix child session has been
// spawned to address this finding (§17.2) -- suppresses the manual
// apply-suggestion action for it (§17.3). Guarded (status IN ('open',
// 'fix_pending'), see MarkReviewFindingFixPending's own generated doc
// comment) -- pgx.ErrNoRows (unwrapped) now means EITHER "no such finding"
// OR "this finding already progressed past fix_pending", both a benign,
// safe-to-ignore no-op for the caller. This guard is what makes a retried
// call with the SAME fixChildSessionID safe (internal/app/outboxworker's
// own sentinelAutoFixNotifier.Deliver relies on it).
func (s *ReviewFindingStore) MarkFixPending(ctx context.Context, repoFullName string, prNumber int32, identityHash string, fixChildSessionID pgtype.UUID) (sqlcgen.ReviewFinding, error) {
	return s.q.MarkReviewFindingFixPending(ctx, sqlcgen.MarkReviewFindingFixPendingParams{
		RepoFullName:      repoFullName,
		PrNumber:          prNumber,
		IdentityHash:      identityHash,
		FixChildSessionID: fixChildSessionID,
	})
}

// MarkFixOpen records that the fix session's own fix PR has been opened.
func (s *ReviewFindingStore) MarkFixOpen(ctx context.Context, fixChildSessionID pgtype.UUID, fixPRNumber int32) (sqlcgen.ReviewFinding, error) {
	return s.q.MarkReviewFindingFixOpen(ctx, sqlcgen.MarkReviewFindingFixOpenParams{
		FixChildSessionID: fixChildSessionID,
		FixPrNumber:       &fixPRNumber,
	})
}

// MarkFixApplied records that the manual apply-suggestion endpoint (§12.2
// item 2) has directly committed this finding's own SuggestedFix, as
// commitSHA: the head the fix reached (review_findings.fixed_head_sha,
// §26.1), recorded as none when "".
func (s *ReviewFindingStore) MarkFixApplied(ctx context.Context, repoFullName string, prNumber int32, identityHash, commitSHA string) (sqlcgen.ReviewFinding, error) {
	var head *string
	if commitSHA != "" {
		head = &commitSHA
	}
	return s.q.MarkReviewFindingFixApplied(ctx, sqlcgen.MarkReviewFindingFixAppliedParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
		IdentityHash: identityHash,
		FixedHeadSha: head,
	})
}

// SetRethink records that the server asks for a rethink of a finding the
// verdict just published, and the earlier finding whose fix its defect
// class came back after (§26.1). It reports whether a row was written: none
// is when the finding's latest publication is not at params' head.
func (s *ReviewFindingStore) SetRethink(ctx context.Context, params sqlcgen.SetReviewFindingRethinkParams) (bool, error) {
	n, err := s.q.SetReviewFindingRethink(ctx, params)
	return n > 0, err
}

// MarkFixRecorded records that the manual apply-suggestion endpoint
// (§12.2 item 2) attempted to commit this finding's own SuggestedFix but
// the repository's outgoing changes are currently suppressed (platform
// shadow mode, §30.7/§30.9): nothing reached the real repository, so this
// is deliberately NOT MarkFixApplied -- see FindingStatusFixRecorded's own
// doc comment for why the distinction matters to re-review reconciliation.
func (s *ReviewFindingStore) MarkFixRecorded(ctx context.Context, repoFullName string, prNumber int32, identityHash string) (sqlcgen.ReviewFinding, error) {
	return s.q.MarkReviewFindingFixRecorded(ctx, sqlcgen.MarkReviewFindingFixRecordedParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
		IdentityHash: identityHash,
	})
}

// ListStatusesInWindow returns the status, reported source and addition
// check of every finding first seen for repoFullName after sinceTime,
// oldest-first, bounded by limit -- §21's own "Review finding outcomes"
// analytics KPI (§21.1), read per source since §26.6's amendment.
func (s *ReviewFindingStore) ListStatusesInWindow(ctx context.Context, repoFullName string, sinceTime pgtype.Timestamptz, limit int32) ([]sqlcgen.ListReviewFindingStatusesInWindowRow, error) {
	return s.q.ListReviewFindingStatusesInWindow(ctx, sqlcgen.ListReviewFindingStatusesInWindowParams{
		RepoFullName: repoFullName,
		FirstSeenAt:  sinceTime,
		Limit:        limit,
	})
}

// MarkFixMergedByFixSession transitions every finding a given fix session
// was addressing to 'fix_merged' (§17.4's own merge-gating terminal
// write).
func (s *ReviewFindingStore) MarkFixMergedByFixSession(ctx context.Context, fixChildSessionID pgtype.UUID) ([]sqlcgen.ReviewFinding, error) {
	return s.q.MarkReviewFindingsFixMergedByFixSession(ctx, fixChildSessionID)
}

// MarkFixed moves a finding to 'fixed' (technical plan §22.1.2): a later whole review confirmed it fixed at fixedHeadSHA. The
// write is guarded on the status it moves from and on the baselines the
// code change was judged against (arg.LastSeenHeadSha, arg.RebuttedHeadSha,
// nil for NULL), so it reports false and changes nothing when any of them
// moved since the decision read them.
func (s *ReviewFindingStore) MarkFixed(ctx context.Context, arg sqlcgen.MarkReviewFindingFixedParams) (bool, error) {
	n, err := s.q.MarkReviewFindingFixed(ctx, arg)
	return n == 1, err
}

// Reopen returns a finding whose fix was confirmed, applied or merged to
// 'open' (the lapse, technical plan §22.1.2), guarded on from, the
// status it moves from: it reports false and changes nothing when the
// status moved since the decision read it.
func (s *ReviewFindingStore) Reopen(ctx context.Context, repoFullName string, prNumber int32, identityHash, from string) (bool, error) {
	n, err := s.q.ReopenReviewFinding(ctx, sqlcgen.ReopenReviewFindingParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
		IdentityHash: identityHash,
		FromStatus:   from,
	})
	return n == 1, err
}
