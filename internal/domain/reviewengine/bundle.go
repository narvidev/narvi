package reviewengine

import (
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// The bundle's limits (technical plan §26.4, D-15). A ReviewEngineBundle is
// bounded in Go, never by schema keywords: the contracts' keyword set has
// neither maxLength nor maxItems. The composer cuts each text and list to
// its bound and records what it dropped, a branch name, a model id and an
// effort excepted: cut, each would name another one, so a bundle that needs
// a longer one is not composed. An engine refuses a bundle past any of them
// (verdictwire.ValidateBundle). A text's length is its bytes as carried, a
// list's its entries. A model id and an effort take MaxModelBytes. The
// whole bundle's bound is the wire's, verdictwire.MaxBundleBytes.
const (
	// MaxDiffBytes caps diff.text at the fetch's own cap, 4 MiB
	// (githubapi.MaxPRDiffResponseBytes, held equal by a test), so a diff
	// the control plane fetched is within its bound as fetched, its cut
	// flagged as the fetch flagged it.
	MaxDiffBytes = 4 << 20

	// MaxRefBytes caps a branch name: base.ref, stack.ultimateBaseRef and
	// conventions.defaultBranch.ref. Never cut.
	MaxRefBytes = 255

	// MaxTitleBytes caps pullRequest.title, and MaxPullRequestBodyBytes
	// pullRequest.body, as their author wrote them.
	MaxTitleBytes           = 1 << 10
	MaxPullRequestBodyBytes = 256 << 10

	// MaxRequestTextBytes caps request.text, a mention's or a person's
	// words, or the platform's fixed text for its lane.
	MaxRequestTextBytes = 256 << 10

	// MaxAnsweredFindings caps alreadyAnswered at the most findings a
	// verdict may state outcomes for (reviewpost.MaxFindingOutcomes), so a
	// reviewer is never given a finding it could not answer.
	// MaxAnsweredPathBytes caps each entry's filePath, and
	// MaxAnsweredTextBytes its description and its rebuttal each.
	MaxAnsweredFindings  = reviewpost.MaxFindingOutcomes
	MaxAnsweredPathBytes = 1 << 10
	MaxAnsweredTextBytes = 4 << 10

	// MaxFalsePositivePatterns caps falsePositivePatterns, and
	// MaxFalsePositiveReasonBytes each entry's reason.
	MaxFalsePositivePatterns    = 100
	MaxFalsePositiveReasonBytes = 4 << 10

	// MaxArchDecisions caps archDecisions at the most a prompt is ever
	// shown (knowledge.MaxInjected). MaxArchDecisionFieldBytes caps each
	// entry's decision, rejected alternative and convention conformance at
	// 8000 bytes, the most a stored one takes: a verdict posts at most
	// reviewpost.MaxArchDecisionFieldBytes, 2000, and the composer reads
	// what reviewpost.SanitizeDigest stored, each '<' and '>' then 4 bytes.
	// So a stored decision is never cut.
	MaxArchDecisions          = knowledge.MaxInjected
	MaxArchDecisionFieldBytes = 4 * reviewpost.MaxArchDecisionFieldBytes

	// MaxConventionsFiles caps conventions.files: the root AGENTS.md and
	// CLAUDE.md. MaxConventionsFileBytes caps each file's content, cut at a
	// line and flagged truncated beyond.
	MaxConventionsFiles     = 2
	MaxConventionsFileBytes = 64 << 10
)

// ModeWhole is the one mode this engine runs: the pull request's whole diff
// against its immediate base. The bundle's mode is an open enum, so a later
// contract version can add a mode the generated decoder accepts and an
// engine built before it does not run; such a bundle is refused, never read
// as whole.
const ModeWhole = "whole"
