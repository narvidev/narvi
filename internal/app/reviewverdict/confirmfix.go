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

// CodeRead is what the reads before the verdict's transaction found for
// one finding: the change judged, the status it was judged for, and the
// baselines it was judged against, so the transaction can tell whether
// any of them moved since.
type CodeRead struct {
	Change    reviewpost.CodeChange
	Status    reviewpost.FindingStatus
	Baselines []string
}

// baselinesOf is the heads a finding's code change is judged against: the
// head where it was last raised and, for a rebutted finding, the head its
// rebuttal recorded. "" stands for a head not recorded (NULL).
func baselinesOf(f reviewpost.StoredFinding) []string {
	b := []string{f.LastSeenHeadSHA}
	if f.Status == reviewpost.FindingStatusRebutted {
		b = append(b, f.RebuttedHeadSHA)
	}
	return b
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
// baselines, through reader with token, each read bounded by timeout, at
// most codeReadConcurrency at once, and judges the change
// (reviewpost.JudgeCodeChange). stored is the pull request's findings read
// before the transaction. A finding with a baseline not recorded, a read
// that fails or times out, an empty head, no reader or no token reads
// unread, which never confirms; nothing here fails the verdict. Reads of
// one file at one head are made once.
func ReadCodeChanges(ctx context.Context, logger *slog.Logger, reader FileContentReader, timeout time.Duration, owner, repo, token, head string, stored []reviewpost.StoredFinding, matched []reviewpost.MatchedOutcome) map[string]CodeRead {
	fixed := make(map[string]bool, len(matched))
	for _, m := range matched {
		if m.Outcome == reviewpost.OutcomeFixed {
			fixed[m.IdentityHash] = true
		}
	}
	if len(fixed) == 0 {
		return nil
	}
	type key struct{ path, ref string }
	out := make(map[string]CodeRead, len(fixed))
	wanted := map[key]bool{}
	var candidates []reviewpost.StoredFinding
	for _, f := range stored {
		if !fixed[f.IdentityHash] || !confirmable(f.Status) {
			continue
		}
		read := CodeRead{Status: f.Status, Baselines: baselinesOf(f)}
		out[f.IdentityHash] = read
		if head == "" || reader == nil || token == "" || slices.Contains(read.Baselines, "") {
			continue
		}
		candidates = append(candidates, f)
		wanted[key{f.FilePath, head}] = true
		for _, b := range read.Baselines {
			wanted[key{f.FilePath, b}] = true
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
// after its upserts and before the tally its class reads, which findings
// change status (reviewpost.DecideFindingStatuses): the confirmations this
// verdict makes and the lapses its head causes. stored is the pull
// request's findings read in the transaction after the upserts; reported
// the identities the verdict reported; matched its outcomes matched
// against its turn's set; reads what ReadCodeChanges found before the
// transaction, a read whose status or baselines moved since reading
// unread. It reads the verdict history only when a finding could change.
// Each write is guarded on what the decision read, and a write that
// matches no row changes nothing; the changes written are returned, in
// the store's order. A store error is returned as is: the caller fails the
// verdict, as it does on every store error in its transaction.
func ApplyFindingStatuses(ctx context.Context, findings *postgres.ReviewFindingStore, verdicts *postgres.ReviewVerdictStore, repoFullName string, prNumber int32, whole bool, head string, stored []reviewpost.StoredFinding, reported map[string]bool, matched []reviewpost.MatchedOutcome, reads map[string]CodeRead) ([]reviewpost.StatusChange, error) {
	if head == "" {
		return nil, nil
	}
	outcomeOf := make(map[string]reviewpost.Outcome, len(matched))
	for _, m := range matched {
		outcomeOf[m.IdentityHash] = m.Outcome
	}
	var candidates []reviewpost.StoredFinding
	var hashes []string
	for _, f := range stored {
		switch {
		case f.Status == reviewpost.FindingStatusFixed || f.Status == reviewpost.FindingStatusFixApplied || f.Status == reviewpost.FindingStatusFixMerged:
		case whole && outcomeOf[f.IdentityHash] == reviewpost.OutcomeFixed && confirmable(f.Status):
		default:
			continue
		}
		candidates = append(candidates, f)
		hashes = append(hashes, f.IdentityHash)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	rows, err := verdicts.ListFindingStatementHistory(ctx, repoFullName, prNumber, hashes)
	if err != nil {
		return nil, fmt.Errorf("reviewverdict: read the findings' statement history: %w", err)
	}
	history := make(map[string]sqlcgen.ListFindingStatementHistoryRow, len(rows))
	for _, r := range rows {
		history[r.IdentityHash] = r
	}
	in := reviewpost.FindingStatusInput{Whole: whole, Head: head}
	byHash := make(map[string]reviewpost.StoredFinding, len(candidates))
	for _, f := range candidates {
		byHash[f.IdentityHash] = f
		change := reviewpost.CodeChangeUnread
		if read, ok := reads[f.IdentityHash]; ok && read.Status == f.Status && slices.Equal(read.Baselines, baselinesOf(f)) {
			change = read.Change
		}
		h := history[f.IdentityHash]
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
