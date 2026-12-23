package reviewpost

// This file decides, at every verdict post, which stored findings change
// status because of what the verdict says and where it was posted
// (technical plan §22.1.2): a confirmation (a later whole review found
// the fix) and its lapse (the code is back where the finding was stated).
// It is pure: the verdict endpoint reads the facts (the stored rows after
// the verdict's upserts, the verdict history, the finding's file at the
// verdict's head and at its baselines) and writes the changes, each
// guarded on what was read, in the verdict's transaction, before the tally
// the verdict's class reads.

// FileRead is one read of a finding's file at one head, through the code
// host (SourceControl.GetFileContent): whether the read was made and
// answered, whether the file exists there, and its blob sha.
type FileRead struct {
	// Read is true when the code host answered. False is a read that
	// failed, timed out, or was never made (no head to read at, GitHub
	// outbound off): an unread fact.
	Read    bool
	Exists  bool
	BlobSHA string
}

// CodeChange is whether the code under a finding changed between the
// heads where it was raised and a verdict's head, judged per file, by blob.
type CodeChange string

// The three CodeChange values.
const (
	// CodeChangeUnread is the zero value: the fact was not read, or could
	// not be told. It never confirms.
	CodeChangeUnread CodeChange = ""
	// CodeChanged: against every baseline, the file's blob differs, or the
	// file is gone at the verdict's head.
	CodeChanged CodeChange = "changed"
	// CodeUnchanged: against at least one baseline the file reads the
	// same.
	CodeUnchanged CodeChange = "unchanged"
)

// JudgeCodeChange judges a finding's code change from its file read at the
// verdict's head and at each baseline (every head where a verdict stated
// it, the head where it was last raised and, for a rebutted finding, the
// head its rebuttal recorded; the caller passes an unread FileRead for a
// baseline it has no head for or did not read). It is changed exactly
// when, against every baseline, the blob differs or the file is gone at
// the head; unchanged when one baseline reads the same, so a new commit
// that brings back the code of any head where the finding was stated (a
// revert) never confirms.
// Anything that cannot be told reads unread, which never confirms: no
// baseline, a read not answered, and a file absent at a baseline -- the
// head where the finding was raised, where its file existed, so an absence
// there is a wrong path or a commit the code host no longer serves, never
// proof of a change.
func JudgeCodeChange(head FileRead, baselines []FileRead) CodeChange {
	if !head.Read || len(baselines) == 0 {
		return CodeChangeUnread
	}
	for _, b := range baselines {
		if !b.Read || !b.Exists {
			return CodeChangeUnread
		}
	}
	for _, b := range baselines {
		if head.Exists && head.BlobSHA == b.BlobSHA {
			return CodeUnchanged
		}
	}
	return CodeChanged
}

// FindingStatusInput is what DecideFindingStatuses reads of one verdict
// post.
type FindingStatusInput struct {
	// Whole is true when the verdict is whole (review_verdicts.kind,
	// §21.1b's one rule): only a whole verdict confirms. NULL and unknown never
	// do.
	Whole bool
	// Newest is true when the verdict's attempt is the pull request's
	// newest: the verdict the latest-verdict read returns once it is
	// recorded, read under the lock every verdict post of the pull request
	// takes. Only the newest decides anything: an older attempt's verdict,
	// posted late, judges a head a newer review already judged, so it
	// neither confirms a fix the newer review restated nor ends one at a
	// head the newer review moved past.
	Newest bool
	// NewestCreated is true when no other review attempt of the pull
	// request was created since the verdict's. Only such a verdict
	// confirms: an attempt created since was given the finding as it stood
	// then, not fixed, and told to state nothing while the defect holds, so
	// its silence would keep a fix it was never told to check. A lapse does
	// not need it. The pull request's attempts are its review session's: a
	// pull request has one review session for its whole life.
	NewestCreated bool
	// Head is the verdict's head, "" when its turn recorded none.
	Head string
	// Findings is every stored finding the decision may move, in the
	// store's order.
	Findings []FindingStatusFacts
}

// FindingStatusFacts is what DecideFindingStatuses reads of one finding.
type FindingStatusFacts struct {
	IdentityHash string
	// Status is the stored status after the verdict's upserts.
	Status FindingStatus
	// Reported is true when this verdict reported the finding: the upsert
	// decided it, and nothing here moves it.
	Reported bool
	// Outcome is the outcome this verdict stated for the finding, matched
	// against the set its turn was given (MatchOutcomes); "" when none.
	Outcome Outcome
	// CodeChange is JudgeCodeChange's answer for the finding's file,
	// against every head where it was stated (and the head its rebuttal
	// recorded), so code identical to any of them never confirms.
	CodeChange CodeChange
	// StatedHeads are the heads of every earlier verdict that reported the
	// finding (the whole history, no window).
	StatedHeads []string
	// HistoryComplete is true when the finding's history holds its first
	// publication (§21.5): only then can a head be known never to have
	// stated it.
	HistoryComplete bool
}

// StatusChange is one status DecideFindingStatuses moves.
type StatusChange struct {
	IdentityHash string
	From, To     FindingStatus
}

// fixReachedHead reports whether status s claims a fix that reached the
// head: a confirmation, an applied suggestion or a merged sentinel fix. Such
// a finding returns to open at a head where it was stated, which is code
// without that fix (DecideFindingStatuses), and a finding of its class
// raised after it asks for a rethink (EscalateRepairScopes).
func fixReachedHead(s FindingStatus) bool {
	switch s {
	case FindingStatusFixed, FindingStatusFixApplied, FindingStatusFixMerged:
		return true
	default:
		return false
	}
}

// confirmableFrom reports whether a finding in status s may be confirmed
// fixed: one that still holds, or that a person answered. A fix already on
// its way or landed has its own record, and a finding already confirmed
// stays as it is.
func confirmableFrom(s FindingStatus) bool {
	switch s {
	case FindingStatusOpen, FindingStatusRebutted, FindingStatusFixRecorded:
		return true
	default:
		return false
	}
}

// DecideFindingStatuses decides which findings change status at one verdict
// post, in in.Findings' order. A verdict that is not its pull request's
// newest decides nothing. For each finding the newest verdict did not
// report (a reported one is the upsert's, which reopens a restated fixed,
// fix_applied or fix_merged finding):
//
//   - (a) a finding whose status is fixed, fix_applied or fix_merged returns
//     to open when the verdict's head is one where a verdict stated it,
//     whatever the verdict's kind: the code is back where the finding was;
//   - (b) a finding is confirmed fixed when the verdict is whole, no other
//     review attempt was created since the verdict's, the verdict stated the
//     outcome fixed for it (so its turn was given it), its status is open,
//     rebutted or fix_recorded, its code changed against every baseline,
//     its history is complete, and the verdict's head is known and not one
//     where it was stated.
//
// Everything else changes nothing: silence never counts, an unread fact
// never confirms, a finding already fixed that the verdict says nothing of
// or states fixed again stays fixed.
func DecideFindingStatuses(in FindingStatusInput) []StatusChange {
	if !in.Newest {
		return nil
	}
	var changes []StatusChange
	for _, f := range in.Findings {
		if f.Reported {
			continue
		}
		stated := false
		if in.Head != "" {
			for _, h := range f.StatedHeads {
				if h == in.Head {
					stated = true
					break
				}
			}
		}
		switch {
		case stated && fixReachedHead(f.Status):
			changes = append(changes, StatusChange{IdentityHash: f.IdentityHash, From: f.Status, To: FindingStatusOpen})
		case in.Whole && in.NewestCreated && in.Head != "" && !stated && f.Outcome == OutcomeFixed && confirmableFrom(f.Status) &&
			f.CodeChange == CodeChanged && f.HistoryComplete:
			changes = append(changes, StatusChange{IdentityHash: f.IdentityHash, From: f.Status, To: FindingStatusFixed})
		}
	}
	return changes
}
