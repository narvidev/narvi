package reviewverdict

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// This file is the verdict endpoint's half of the confirmed fix and
// its lapse (technical plan §22.1.2): the code-host reads before the
// verdict's transaction, and the decision and its guarded writes inside it.
// reviewpost.JudgeCodeChange and reviewpost.DecideFindingStatuses decide;
// this file only reads and writes.

// FileContentReader is the slice of ports.SourceControl the confirmation
// reads a finding's file through: its blob at one head.
type FileContentReader interface {
	GetFileContent(ctx context.Context, spec ports.GetFileContentSpec) (content, sha string, exists bool, err error)
}

// codeReadConcurrency bounds the code-host reads one verdict post makes at
// once: a verdict states at most reviewpost.MaxFindingOutcomes outcomes.
const codeReadConcurrency = 4

// maxBaselineHeads bounds the heads one finding's code is compared against
// (baselinesOf): a finding stated at more heads reads unread, which never
// confirms; its next restatement or a rebuttal still ends it.
const maxBaselineHeads = 8

// maxCodeReads bounds the code-host reads one verdict post makes in all:
// a finding whose reads would pass it reads unread, which never confirms.
const maxCodeReads = 64

// CodeRead is what the reads before the verdict's transaction found for
// one finding: the change judged, the status it was judged for, and the
// baselines it was judged against, so the transaction can tell whether
// any of them moved since.
type CodeRead struct {
	Change    reviewpost.CodeChange
	Status    reviewpost.FindingStatus
	Baselines []string
}

// baselinesOf is the heads a finding's code change is judged against,
// sorted, each once: every head where a verdict stated it (stated, from
// its statement history), the head where it was last raised and, for a
// rebutted finding, the head its rebuttal recorded. Comparing against
// every stated head means a new commit that brings back the code of any of
// them (a revert) reads unchanged, which never confirms. "" stands for a
// head not recorded (NULL).
func baselinesOf(f reviewpost.StoredFinding, stated []string) []string {
	b := append([]string{f.LastSeenHeadSHA}, stated...)
	if f.Status == reviewpost.FindingStatusRebutted {
		b = append(b, f.RebuttedHeadSHA)
	}
	slices.Sort(b)
	return slices.Compact(b)
}

// fixedCandidates is the identities of stored whose outcome in matched is
// fixed and whose status could be confirmed: the findings worth a
// code-host read.
func fixedCandidates(stored []reviewpost.StoredFinding, matched []reviewpost.MatchedOutcome) []string {
	fixed := make(map[string]bool, len(matched))
	for _, m := range matched {
		if m.Outcome == reviewpost.OutcomeFixed {
			fixed[m.IdentityHash] = true
		}
	}
	var hashes []string
	for _, f := range stored {
		if fixed[f.IdentityHash] && confirmable(f.Status) {
			hashes = append(hashes, f.IdentityHash)
		}
	}
	return hashes
}

// ReadStatedHeads reads, before the verdict's transaction, the heads where
// a verdict stated each finding ReadCodeChanges will read (stored's
// findings whose outcome in matched is fixed, in a status that could be
// confirmed), keyed by identity; nil, with no query, when there is none.
// The transaction reads the history again and compares.
func ReadStatedHeads(ctx context.Context, verdicts *postgres.ReviewVerdictStore, repoFullName string, prNumber int32, stored []reviewpost.StoredFinding, matched []reviewpost.MatchedOutcome) (map[string][]string, error) {
	hashes := fixedCandidates(stored, matched)
	if len(hashes) == 0 {
		return nil, nil
	}
	rows, err := verdicts.ListFindingStatementHistory(ctx, repoFullName, prNumber, hashes)
	if err != nil {
		return nil, fmt.Errorf("reviewverdict: read the findings' statement history: %w", err)
	}
	stated := make(map[string][]string, len(rows))
	for _, r := range rows {
		stated[r.IdentityHash] = r.StatedHeads
	}
	return stated, nil
}

// confirmable reports whether a finding in status s may be confirmed fixed,
// as reviewpost.DecideFindingStatuses reads it: only such a finding is
// worth a code-host read.
func confirmable(s reviewpost.FindingStatus) bool {
	switch s {
	case reviewpost.FindingStatusOpen, reviewpost.FindingStatusRebutted, reviewpost.FindingStatusFixRecorded:
		return true
	default:
		return false
	}
}

// ReadCodeChanges reads, before the verdict's transaction, the file of each
// finding the verdict stated fixed (matched, MatchOutcomes) whose stored
// status could be confirmed, at head (the verdict's) and at each of its
// baselines (baselinesOf, with the heads stated holds for it), through
// reader with token, each read bounded by timeout, at most
// codeReadConcurrency at once, and judges the change
// (reviewpost.JudgeCodeChange). stored is the pull request's findings and
// stated their statement history, both read before the transaction. A
// finding with a baseline not recorded or more than maxBaselineHeads of
// them, one whose reads would pass maxCodeReads, a read that fails or
// times out, an empty head, no reader or no token reads unread, which
// never confirms; nothing here fails the verdict. Reads of one file at one
// head are made once.
func ReadCodeChanges(ctx context.Context, logger *slog.Logger, reader FileContentReader, timeout time.Duration, owner, repo, token, head string, stored []reviewpost.StoredFinding, stated map[string][]string, matched []reviewpost.MatchedOutcome) map[string]CodeRead {
	hashes := fixedCandidates(stored, matched)
	if len(hashes) == 0 {
		return nil
	}
	isCandidate := make(map[string]bool, len(hashes))
	for _, h := range hashes {
		isCandidate[h] = true
	}
	type key struct{ path, ref string }
	out := make(map[string]CodeRead, len(hashes))
	wanted := map[key]bool{}
	var candidates []reviewpost.StoredFinding
	for _, f := range stored {
		if !isCandidate[f.IdentityHash] {
			continue
		}
		read := CodeRead{Status: f.Status, Baselines: baselinesOf(f, stated[f.IdentityHash])}
		out[f.IdentityHash] = read
		if head == "" || reader == nil || token == "" || slices.Contains(read.Baselines, "") {
			continue
		}
		if len(read.Baselines) > maxBaselineHeads {
			logger.Warn("reviewverdict: a confirmed fix's finding was stated at more heads than are compared; the fix stays unconfirmed",
				"repo", owner+"/"+repo, "path", f.FilePath, "heads", len(read.Baselines), "bound", maxBaselineHeads)
			continue
		}
		var added []key
		for _, ref := range append([]string{head}, read.Baselines...) {
			if k := (key{f.FilePath, ref}); !wanted[k] && !slices.Contains(added, k) {
				added = append(added, k)
			}
		}
		if len(wanted)+len(added) > maxCodeReads {
			logger.Warn("reviewverdict: a confirmed fix's reads would pass the verdict's read budget; the fix stays unconfirmed",
				"repo", owner+"/"+repo, "path", f.FilePath, "budget", maxCodeReads)
			continue
		}
		candidates = append(candidates, f)
		for _, k := range added {
			wanted[k] = true
		}
	}
	if len(candidates) == 0 {
		return out
	}

	var mu sync.Mutex
	reads := make(map[key]reviewpost.FileRead, len(wanted))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(codeReadConcurrency)
	for k := range wanted {
		g.Go(func() error {
			readCtx, cancel := context.WithTimeout(gctx, timeout)
			defer cancel()
			_, sha, exists, err := reader.GetFileContent(readCtx, ports.GetFileContentSpec{Owner: owner, Repo: repo, Path: k.path, Ref: k.ref, Token: token})
			r := reviewpost.FileRead{Read: err == nil, Exists: exists, BlobSHA: sha}
			if err != nil {
				logger.Warn("reviewverdict: read a finding's file for a confirmed fix failed; the fix stays unconfirmed",
					"error", err, "repo", owner+"/"+repo, "path", k.path, "ref", k.ref)
				r = reviewpost.FileRead{}
			}
			mu.Lock()
			reads[k] = r
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait() // every read reports its own failure as unread

	for _, f := range candidates {
		read := out[f.IdentityHash]
		baselines := make([]reviewpost.FileRead, 0, len(read.Baselines))
		for _, b := range read.Baselines {
			baselines = append(baselines, reads[key{f.FilePath, b}])
		}
		read.Change = reviewpost.JudgeCodeChange(reads[key{f.FilePath, head}], baselines)
		out[f.IdentityHash] = read
	}
	return out
}

// ApplyFindingStatuses decides and writes, in the verdict's transaction,
// under its per-pull-request lock, after its upserts and before the tally
// its class reads, which findings change status
// (reviewpost.DecideFindingStatuses): the confirmations this verdict makes
// and the lapses its head causes, only when it is the pull request's
// newest (attempt, the turn that produced it, ranks above every verdict
// already recorded), and the confirmations only when no other review
// attempt was created since attempt (turns.ReviewAttemptCreatedSince).
// stored is the pull request's findings read in the transaction after the
// upserts; reported the identities the verdict reported; matched its
// outcomes matched against its turn's set; reads what ReadCodeChanges
// found before the transaction, a read whose status or baselines (the
// stated heads included) moved since reading unread. It reads whether the
// verdict is the newest and the verdict history only when a finding could
// change, and the attempts created since only when one could be
// confirmed. Each write is guarded on what the decision
// read, and a write that matches no row changes nothing; the changes
// written are returned, in the store's order. A store error is returned as
// is: the caller fails the verdict, as it does on every store error in its
// transaction.
func ApplyFindingStatuses(ctx context.Context, findings *postgres.ReviewFindingStore, verdicts *postgres.ReviewVerdictStore, turns *postgres.TurnStore, repoFullName string, prNumber int32, attempt sqlcgen.Turn, whole bool, head string, stored []reviewpost.StoredFinding, reported map[string]bool, matched []reviewpost.MatchedOutcome, reads map[string]CodeRead) ([]reviewpost.StatusChange, error) {
	if head == "" {
		return nil, nil
	}
	outcomeOf := make(map[string]reviewpost.Outcome, len(matched))
	for _, m := range matched {
		outcomeOf[m.IdentityHash] = m.Outcome
	}
	var candidates []reviewpost.StoredFinding
	var hashes []string
	confirming := false
	for _, f := range stored {
		switch {
		case f.Status == reviewpost.FindingStatusFixed || f.Status == reviewpost.FindingStatusFixApplied || f.Status == reviewpost.FindingStatusFixMerged:
		case whole && outcomeOf[f.IdentityHash] == reviewpost.OutcomeFixed && confirmable(f.Status):
			confirming = true
		default:
			continue
		}
		candidates = append(candidates, f)
		hashes = append(hashes, f.IdentityHash)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	newest, err := verdicts.IsNewestAttempt(ctx, repoFullName, prNumber, attempt.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("reviewverdict: read whether the verdict is the newest: %w", err)
	}
	newestCreated := false
	if confirming {
		createdSince, err := turns.ReviewAttemptCreatedSince(ctx, attempt)
		if err != nil {
			return nil, fmt.Errorf("reviewverdict: read whether a review attempt was created since the verdict's: %w", err)
		}
		newestCreated = !createdSince
	}
	rows, err := verdicts.ListFindingStatementHistory(ctx, repoFullName, prNumber, hashes)
	if err != nil {
		return nil, fmt.Errorf("reviewverdict: read the findings' statement history: %w", err)
	}
	history := make(map[string]sqlcgen.ListFindingStatementHistoryRow, len(rows))
	for _, r := range rows {
		history[r.IdentityHash] = r
	}
	in := reviewpost.FindingStatusInput{Whole: whole, Newest: newest, NewestCreated: newestCreated, Head: head}
	byHash := make(map[string]reviewpost.StoredFinding, len(candidates))
	for _, f := range candidates {
		byHash[f.IdentityHash] = f
		h := history[f.IdentityHash]
		change := reviewpost.CodeChangeUnread
		if read, ok := reads[f.IdentityHash]; ok && read.Status == f.Status && slices.Equal(read.Baselines, baselinesOf(f, h.StatedHeads)) {
			change = read.Change
		}
		in.Findings = append(in.Findings, reviewpost.FindingStatusFacts{
			IdentityHash:    f.IdentityHash,
			Status:          f.Status,
			Reported:        reported[f.IdentityHash],
			Outcome:         outcomeOf[f.IdentityHash],
			CodeChange:      change,
			StatedHeads:     h.StatedHeads,
			HistoryComplete: h.HistoryComplete,
		})
	}
	var applied []reviewpost.StatusChange
	for _, c := range reviewpost.DecideFindingStatuses(in) {
		f := byHash[c.IdentityHash]
		var moved bool
		switch c.To {
		case reviewpost.FindingStatusFixed:
			fixedHead := head
			moved, err = findings.MarkFixed(ctx, sqlcgen.MarkReviewFindingFixedParams{
				RepoFullName:    repoFullName,
				PrNumber:        prNumber,
				IdentityHash:    c.IdentityHash,
				FixedHeadSha:    &fixedHead,
				FromStatus:      string(c.From),
				LastSeenHeadSha: nonEmptyStringPtr(f.LastSeenHeadSHA),
				RebuttedHeadSha: nonEmptyStringPtr(f.RebuttedHeadSHA),
			})
		default:
			moved, err = findings.Reopen(ctx, repoFullName, prNumber, c.IdentityHash, string(c.From))
		}
		if err != nil {
			return nil, fmt.Errorf("reviewverdict: move finding %s from %s to %s: %w", c.IdentityHash, c.From, c.To, err)
		}
		if moved {
			applied = append(applied, c)
		}
	}
	return applied, nil
}
