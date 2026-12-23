package reviewpost

import (
	"fmt"
	"slices"
	"strings"

	"github.com/narvidev/narvi/internal/domain/review"
)

// RenderVerdictComment renders v's own typed fields (the ONLY source of
// truth -- nothing here is ever parsed back out of this rendering
// afterward, review/doc.go's own "nothing here even imports a markdown
// parser, on principle" stance) into the markdown body the verdict-
// posting tool submits, either as an issue comment or as a formal
// review's own body (the SAME rendering either way -- ComputeFormalReviewEvent,
// formalreview.go, decides only which SUBMISSION MECHANISM carries this
// text, never a different text for each). summary is the agent's own
// free-text narrative (VerdictInput.Summary, already validated non-empty
// by ValidateVerdictInput); syncedLabel is the review:*-risk label
// ComputeLabelSync (label.go) just applied, rendered here purely for
// visibility (mirrors docs/design/mockups.html's own verdict-foot "labels
// synced: `review:medium-risk`" line); botHandle feeds RerunGuidance.
// findings (§8.2, additive) is v's own already-built []Finding (nil/
// empty for a verdict reporting none -- every verdict posted before this
// Step) -- rendered inside the collapsed appendix below, EXACTLY the same
// "typed fields -> rendered text, never parsed back" discipline as every
// other field this function renders (review/doc.go's own top-level
// stance): a finding's own IdentityHash is deliberately NOT rendered on its
// line (an internal reconciliation key, not something a PR reader needs to
// see). A short form of it is surfaced in two places: to a re-reviewing
// agent (RenderAlreadyAnsweredFacts, reconcile.go), and here for the earlier
// finding an escalated one names (rethinkNote), whose own line this comment
// may not carry.
//
// # (§26.1): restructured into a merge readout
//
// digest (digest.go, VerdictInput.Digest, already validated -- Digest.
// Summary non-empty, per ValidateVerdictInput) supplies the new content
// this Step inserts BETWEEN the header and the appendix. The rendering
// below follows §26.1's own five-part shape (that section's own numbered
// list) exactly:
//
//  1. Header -- risk badge (Risk/Premise), why-line (summary, the SAME
//     pre-existing free-text parameter this function has always taken,
//     rendered in the SAME position immediately under the header
//     bullets), and shippable class (Shippable). §26.1 item 1 names
//     exactly these three; TestsCoverage/DocsDrift/FilesChanged/
//     BlastRadius, previously also rendered as flat bullets here, MOVE
//     out of the header in §26.1 -- items 4 and 5 below name new, more
//     specific homes for each of them. §26.2 adds ONE further
//     header bullet -- "Description adequacy" (digest.DescriptionAdequacy
//     + digest.AdequacyExplanation) -- immediately after Premise: the
//     SAME structural role Premise already plays (a closed-vocabulary
//     assessment that floors Shippable, §26.2's own third raise-only
//     floor), so it belongs beside it, not buried in a later section.
//  2. "What this PR does" -- digest.Summary, verbatim. §26.2
//     additionally renders a "Suggested PR description" block here, when
//     digest.ProposedBody is non-blank -- see renderProposedBody's own
//     doc comment below for why this renders for EVERY PR regardless of
//     authorship, unconditionally on ProposedBody alone.
//  3. "Architecture choices" -- one block per digest.ArchDecisions
//     element (renderArchDecision below); an honest "none reported"
//     sentence when empty, so the readout's own section skeleton stays
//     the same shape across every verdict rather than a heading
//     appearing and disappearing based on what one particular review
//     happened to report.
//  4. "Risks to the stack" -- v.BlastRadius (v's own pre-existing,
//     server-typed fixed vocabulary, MOVED here from the old flat bullet
//     list -- §26.1 item 4 names it as part of THIS section) plus
//     digest.StackRisks (coupling/deployment risks, reversibility) and
//     digest.UnverifiedLimits (honest "not verified" limits); the same
//     "none reported" fallback as item 3 when all three are
//     empty/blank.
//  5. Collapsed appendix (a GitHub-native `<details>` block -- rendered
//     unconditionally, so TestsCoverage/DocsDrift/FilesChanged are always
//     visible on expand even for a verdict reporting zero findings) --
//     TestsCoverage/DocsDrift/FilesChanged (MOVED here from the old flat
//     bullet list) and Findings (present only when non-empty), RETAINED
//     INTACT -- exactly the same per-finding rendering this function has
//     always produced, §26.1's own words: "demoted to supporting
//     evidence", never restructured or dropped.
//
// # (§26.4): "Contested points"
//
// digest.ContestedPoints (digest.go, the deep path's own inter-agent
// disagreement narrative -- populated by counter-review synthesis, empty
// on every light-path review since there is no counter-reviewer there to
// disagree with anything) renders as its own "### Contested points"
// section, immediately after "Risks to the stack" and before the
// collapsed appendix -- visible without expanding anything, matching
// §26.4's own "agent disagreement is precisely the signal that a human
// must decide" framing. Rendered ONLY when non-blank, with no "none
// reported" fallback (unlike Architecture choices/Risks to the stack
// above) -- see renderContestedPoints' own doc comment for why, the SAME
// reasoning renderProposedBody already established for ProposedBody.
//
// TestsCoverage/DocsDrift/FilesChanged/BlastRadius are v's own PRE-
// EXISTING fields (review.Verdict, unchanged here -- no new field is added
// to that closed, seven-field type, digest.go's own doc
// comment) -- this function only ever changes WHERE they render, never
// what they are or how internal/app/reviewverdict.Insert persists them.
//
// # (§26.1): what keeps the class above auto
//
// shippable is BuildVerdict's second result, the assessment v.Shippable
// was set from. The header's Shippable bullet renders its Class, and
// under it, as nested bullets, its Blockers: a lead-in saying the server
// decided them rather than the reviewer asserting them, then one line per
// input that on its own keeps the class above auto (see
// renderShippableBlockers). The class and its reasons are rendered from
// one value, so the readout cannot state a class its reasons do not
// account for. An auto verdict has no blockers and renders exactly the
// header it did before blockers existed; every other line of the comment
// is unchanged by them.
//
// # (§26.6's amendment): counter-review additions
//
// A finding whose Source is the counter-review and whose AdditionCheck is
// not checked (Finding.UnverifiedAddition) is never rendered among the
// findings: it goes under its own heading after them, which carries their
// count, and each line says why the server could not count it as checked
// (unverifiedAdditionReason). A checked addition stays among the findings,
// marked as the counter-review's. Every other finding -- primary, or with
// no source recorded -- renders as before, its description on one line
// (below). An unverified addition raises the Shippable class exactly as
// much as any other open finding does: it is counted among the open
// findings (TallyOpenFindings), whose blocker the header names.
//
// # (§26.1): the open findings the class counts
//
// findings is the FindingsView BuildFindingsView built in the verdict's
// own transaction: the verdict's reported findings, the stored status of
// each one the tally does not count, and the findings still open from
// earlier verdicts. The header's blockers name the open findings by
// severity (the open-findings blocker) and, when the digest carries any,
// contested points as "present" -- never the reviewer's text. So that the
// comment shows every finding its blocker counts, the appendix lists the
// findings carried over from earlier verdicts under their own heading
// (carriedOverHeading), and marks a reported finding the tally does not
// count with its stored status (notCountedNote). For a comment delivered
// live, a carried-over finding no live verdict has reported is one line of
// counts, never its text (FindingsView.ForLiveDelivery, §30.8). The Risk
// bullet names the reported risk beside the verdict's when an open finding
// raised it (riskLine). A verdict with nothing carried over, nothing uncounted and a
// risk no finding raised renders byte for byte as before.
//
// # The header's reviewer text cannot open a list item there
//
// The header list is the server's: its four bullets and the blocker lines
// under Shippable. Two reviewer-authored fields are rendered in that
// region -- the adequacy explanation on the Description adequacy bullet,
// and the why-line summary right after the list -- and neither may put a
// line of its own into that list, or the reviewer could write a Shippable
// bullet or a "decided by the server" block indistinguishable from the
// real one. So the adequacy explanation, a one-line field (§26.2), has its
// line breaks folded to spaces (foldLineBreaks), and every line of the
// why-line that would open a list item has its marker escaped
// (escapeListItemOpeners). Text with neither renders byte for byte as
// before. Every later reviewer field sits under a heading of its own, so
// none can place a line in the header list.
//
// # A finding's description is one line, and the server's note stays visible
//
// The findings appendix carries server-decided text: the "Findings"
// heading, the unverified additions' heading with their count, and the
// note on each addition (checkedAdditionNote, or the unverified reason).
// Each finding's description is reviewer text rendered on its bullet,
// before that note, so its line breaks are folded to spaces
// (renderFindingLine), primary and counter-review alike, the way the
// header's adequacy explanation already is. With no line break left, nothing
// in a description can begin a line: it can open no list item, heading or
// paragraph that copies the server's, and no code fence -- a fence opens
// only at the start of a line -- so an unclosed one cannot swallow the
// note after it, or the rest of the comment. A backtick run left open on
// the line stays literal text, since nothing the server appends to that
// line contains a backtick to close it: a note that does (a pattern's
// locator, a could-not-read reference, an unknown stored status) goes on a
// nested item of its own, under the finding. A code span never crosses
// from one item to another, so this holds whatever the description
// contains. A description with no line break, under a note with no code
// span, renders byte for byte as before.
//
// # (§45.2): a counter-review that was not cross-family
//
// counterReview carries what the posting gen recorded of its
// counter-reviewer. A deep review whose reviewer reported the
// counter-review done, on a gen whose record says no model of another
// family was runnable there (CounterReviewFamily.NotCrossFamily), says so
// in one server-written line, after "Risks to the stack" and before
// "Contested points", the counter-review's own section: the review never
// passes a same-family counter-review off as an opposed one. Every other
// verdict -- the counter-review skipped, the light path, an opposed pin,
// nothing recorded -- renders byte for byte as before.
//
// # No text leaves a code block open
//
// Left open, a code block swallows every section after its text, the
// server's included. Text balanced on its own can leave one open where it is
// rendered: after a label, or once its list marker is escaped, a first line
// of backticks opens nothing and the closing one opens a block. So every
// text rendered on several lines -- the why-line, the digest's sections and
// each field of a decision -- is read where it stands, and the block it
// leaves open is closed on a line of its own (closeCodeBlock). Text that
// leaves none open renders byte for byte as before.
//
// # The comment fits GitHub's limit
//
// GitHub refuses a comment longer than MaxCommentBytes, and the review was
// then never posted: nothing bounds the summary, a finding's description or
// the number of findings, and escaping can lengthen the digest's bounded
// fields fourfold. A review that fits renders whole; one that does not is
// rendered again with a commentCut (commentcut.go), which leaves out what
// matters least and says what is missing.
func RenderVerdictComment(v review.Verdict, shippable review.ShippableAssessment, findings FindingsView, digest Digest, summary, botHandle, syncedLabel string, counterReview CounterReviewFamily) string {
	render := func(cut *commentCut) string {
		return renderVerdictComment(cut, v, shippable, findings, digest, summary, botHandle, syncedLabel, counterReview)
	}
	if whole := render(nil); len(whole) <= MaxCommentBytes {
		return whole
	}
	return render(&commentCut{})
}

// renderVerdictComment is RenderVerdictComment's rendering: whole with a nil
// cut, else cut to MaxCommentBytes, with cut recording what was left out.
func renderVerdictComment(cut *commentCut, v review.Verdict, shippable review.ShippableAssessment, findings FindingsView, digest Digest, summary, botHandle, syncedLabel string, counterReview CounterReviewFamily) string {
	var b strings.Builder

	// --- 1. Header (§26.1 item 1, §26.2 item 1) -- risk badge, why-line,
	// shippable class, PLUS §26.2's own "Description adequacy"
	// bullet (immediately after Premise -- the same structural role: a
	// closed-vocabulary assessment that floors Shippable).
	b.WriteString("### Code review verdict\n\n")
	b.WriteString(riskLine(v))
	fmt.Fprintf(&b, "- **Premise**: %s\n", v.Premise)
	fmt.Fprintf(&b, "- **Description adequacy**: %s -- %s\n", digest.DescriptionAdequacy, escapeFindingDescription(cut.line(foldLineBreaks(strings.TrimSpace(digest.AdequacyExplanation)))))
	fmt.Fprintf(&b, "- **Shippable**: %s (server-computed)\n", shippable.Class())
	b.WriteString(renderShippableBlockers(shippable.Blockers()))
	b.WriteString("\n")
	// What a cut comment leaves out is said here, right under the header,
	// once the rest is rendered and it is known.
	header := b.String()
	b.Reset()

	b.WriteString(escapeFindingDescription(escapeListItemOpeners(cut.text(strings.TrimSpace(summary), escapeListItemOpeners))))
	b.WriteString("\n\n")

	// --- 2. "What this PR does" (§26.1 item 2).
	b.WriteString("### What this PR does\n\n")
	b.WriteString(escapeFindingDescription(cut.text(strings.TrimSpace(digest.Summary), nil)))
	b.WriteString("\n\n")

	// --- §26.2: "Suggested PR description", when the agent
	// proposed one -- see renderProposedBody's own doc comment for why
	// this renders unconditionally on ProposedBody alone, for every PR
	// regardless of authorship (graduated remediation, §26.2, decides
	// only whether a REAL WRITE also happens, never whether this
	// rendered suggestion is visible).
	b.WriteString(cut.proposedBody(renderProposedBody(digest.ProposedBody)))

	// --- 3. "Architecture choices" (§26.1 item 3).
	b.WriteString("### Architecture choices\n\n")
	if len(digest.ArchDecisions) > 0 {
		for _, line := range cut.archDecisions(digest.ArchDecisions) {
			b.WriteString(line)
		}
	} else {
		b.WriteString("_No architecture decisions reported for this review._\n")
	}
	b.WriteString("\n")

	// --- 4. "Risks to the stack" (§26.1 item 4).
	b.WriteString("### Risks to the stack\n\n")
	stackRisks := escapeFindingDescription(cut.text(strings.TrimSpace(digest.StackRisks), after("- **Stack risks**: ")))
	unverifiedLimits := escapeFindingDescription(cut.text(strings.TrimSpace(digest.UnverifiedLimits), after("- **Not verified**: ")))
	if len(v.BlastRadius) > 0 {
		// Each once: the vocabulary is closed, but a verdict may repeat a tag.
		var tags []string
		for _, t := range v.BlastRadius {
			if !slices.Contains(tags, string(t)) {
				tags = append(tags, string(t))
			}
		}
		fmt.Fprintf(&b, "- **Blast radius**: %s\n", strings.Join(tags, ", "))
	}
	if stackRisks != "" {
		fmt.Fprintf(&b, "- **Stack risks**: %s\n", stackRisks)
	}
	if unverifiedLimits != "" {
		fmt.Fprintf(&b, "- **Not verified**: %s\n", unverifiedLimits)
	}
	if len(v.BlastRadius) == 0 && stackRisks == "" && unverifiedLimits == "" {
		b.WriteString("_No stack risks reported for this review._\n")
	}
	b.WriteString("\n")

	// --- (§45.2): the counter-review's family, when it was not opposed
	// to the authoring model's -- see renderNotCrossFamily.
	b.WriteString(renderNotCrossFamily(counterReview))

	// --- (§26.4): "Contested points" -- rendered only when the
	// deep path's counter-review synthesis actually produced one; see
	// renderContestedPoints' own doc comment for why an empty value
	// renders no section at all.
	b.WriteString(renderContestedPoints(cut.text(strings.TrimSpace(digest.ContestedPoints), nil)))

	// --- 5. Collapsed appendix (§26.1 item 5) -- findings, coverage,
	// docs-drift, files changed: retained intact, demoted to supporting
	// evidence. Rendered UNCONDITIONALLY (never gated on len(findings) >
	// 0) so TestsCoverage/DocsDrift/FilesChanged are always available on
	// expand, even for a verdict reporting zero findings -- GitHub renders
	// markdown inside <details>/<summary> only when a blank line separates
	// the </summary> tag from the content that follows it.
	b.WriteString("<details>\n<summary>Findings, coverage &amp; docs-drift (supporting evidence)</summary>\n\n")
	fmt.Fprintf(&b, "- **Test coverage**: %s\n", v.TestsCoverage)
	fmt.Fprintf(&b, "- **Docs drift**: %s\n", v.DocsDrift)
	fmt.Fprintf(&b, "- **Files changed**: %d\n", v.FilesChanged)

	// §26.6's amendment: a counter-review addition the server could not
	// count as checked is listed apart, under its own heading carrying the
	// count, and never among the findings; a checked addition stays in the
	// list, marked as the counter-review's. A finding with any other source,
	// or none recorded, renders as it always did, its description folded
	// onto its one line (renderFindingLine).
	var listed, unverified []Finding
	for _, f := range findings.Reported {
		if f.UnverifiedAddition() {
			unverified = append(unverified, f)
		} else {
			listed = append(listed, f)
		}
	}
	var lists []findingList
	if len(listed) > 0 {
		list := findingList{heading: "\n**Findings:**\n\n"}
		for _, f := range listed {
			note := ""
			if f.Source == FindingSourceCounterReview {
				note = checkedAdditionNote
			}
			list.add(f, note+findings.repairNote(f)+findings.notCountedNote(f), findings.notCounted(f))
		}
		lists = append(lists, list)
	}
	if len(unverified) > 0 {
		list := findingList{heading: fmt.Sprintf("\n"+unverifiedAdditionsHeading+"\n\n", len(unverified))}
		for _, f := range unverified {
			list.add(f, " _(unverified: "+unverifiedAdditionReason(f.AdditionCheck)+")_"+findings.repairNote(f)+findings.notCountedNote(f), findings.notCounted(f))
		}
		lists = append(lists, list)
	}
	// §26.1: the open findings earlier verdicts reported, which the
	// open-findings blocker counts and this verdict did not re-report --
	// on a live delivery, those only shadow reviews recorded as one line
	// of counts, never their text (§30.8, FindingsView.ForLiveDelivery).
	// Those resting on what the reviewer could not read (§26.1) get a line
	// of their own, saying a person decides them, as their quoted
	// counterparts' note does.
	withheld := findings.Withheld.High + findings.Withheld.Medium + findings.Withheld.Low
	cnr := findings.Withheld.CouldNotRead
	withheldCouldNotRead := cnr.High + cnr.Medium + cnr.Low
	if len(findings.CarriedOver) > 0 || withheld > 0 || withheldCouldNotRead > 0 {
		list := findingList{heading: fmt.Sprintf("\n"+carriedOverHeading+"\n\n", len(findings.CarriedOver)+withheld+withheldCouldNotRead)}
		for _, f := range findings.CarriedOver {
			list.add(f.Finding, carriedOverNote(f, findings.repairNote(f.Finding)), false)
		}
		if withheld > 0 {
			list.after += fmt.Sprintf(withheldLine+"\n", withheld, severityCounts(findings.Withheld))
		}
		if withheldCouldNotRead > 0 {
			list.after += fmt.Sprintf(withheldCouldNotReadLine+"\n", withheldCouldNotRead, severityCounts(review.OpenFindings{High: cnr.High, Medium: cnr.Medium, Low: cnr.Low}))
		}
		lists = append(lists, list)
	}
	// §26.1: the rebutted findings, dismissed by a person (StandingDismissed),
	// are in no count; one line gives their number, never their text, so it
	// reads the same on a live delivery.
	if dismissed := len(findings.Tally.Dismissed); dismissed > 0 {
		lists = append(lists, findingList{heading: fmt.Sprintf("\n"+dismissedLine+"\n", dismissed)})
	}
	// §22.1.2: the findings this review confirmed fixed, which no longer
	// count; on a live delivery, those only shadow reviews reported as a
	// count, never their text (FindingsView.ForLiveDelivery).
	if confirmed := len(findings.ConfirmedFixed) + findings.ConfirmedFixedWithheld; confirmed > 0 {
		list := findingList{heading: fmt.Sprintf("\n"+confirmedFixedHeading+"\n\n", confirmed)}
		for _, f := range findings.ConfirmedFixed {
			list.add(f.Finding, "", true)
		}
		if findings.ConfirmedFixedWithheld > 0 {
			list.after = fmt.Sprintf(confirmedFixedWithheldLine+"\n", findings.ConfirmedFixedWithheld)
		}
		lists = append(lists, list)
	}
	// §22.1.2: the outcomes this review stated that named no finding its
	// turn was given, which changed nothing.
	if findings.IgnoredOutcomes > 0 {
		lists = append(lists, findingList{heading: fmt.Sprintf("\n"+ignoredOutcomesLine+"\n", findings.IgnoredOutcomes)})
	}

	body := b.String()
	end := "\n</details>\n\n" +
		fmt.Sprintf("_Posted via Narvi's server-side verdict tool_ · labels synced: `%s`\n\n", syncedLabel) +
		RerunGuidance(botHandle)
	rendered := cut.findingLists(lists, len(header)+len(body)+len(end))
	return header + cut.notice() + body + rendered + end
}

// renderFindingLine renders one finding as its appendix bullet, then
// note ("" for none, else starting with a space) after its description. The
// description's line breaks are folded to spaces, so it is exactly one line
// and nothing in it can begin a line of its own (RenderVerdictComment's "A
// finding's description is one line").
//
// A note holding a code span is rendered on a nested item instead: on the
// description's own line, a backtick the description leaves open would pair
// with the one opening the span, and the text meant to be inside it would
// be read as markdown. Working out which backticks of the description are
// open is not enough, since a link or a URL can take one in.
//
// §22.1.1: StartLine/EndLine (server-computed, content-anchored --
// position.go) are the ONLY position ever rendered here once they exist.
// f.Line (the model's own self-reported, UNVERIFIED pointer) is
// deliberately never used as a rendering fallback when StartLine is 0
// (unanchored): rendering it anyway would hand a maintainer exactly the
// "plausible-looking wrong answer" §22.1.1 says is worse than no position
// at all -- StartLine==0 renders as no line reference whatsoever, an
// honest "position not found", never a guess dressed up as a real one.
func renderFindingLine(f Finding, note string) string {
	kind := findingIdentityGeneralKind
	if f.SentinelKind != nil {
		kind = string(*f.SentinelKind)
	}
	description := escapeFindingDescription(foldLineBreaks(f.Description))
	filePath := escapeFilePathForCodeSpan(f.FilePath)
	if strings.Contains(note, "`") {
		note = "\n  -" + note
	}
	switch {
	case f.StartLine != 0 && f.StartLine == f.EndLine:
		return fmt.Sprintf("- [%s/%s] `%s:%d`: %s%s\n", kind, f.Severity, filePath, f.StartLine, description, note)
	case f.StartLine != 0:
		return fmt.Sprintf("- [%s/%s] `%s:%d-%d`: %s%s\n", kind, f.Severity, filePath, f.StartLine, f.EndLine, description, note)
	default:
		return fmt.Sprintf("- [%s/%s] `%s`: %s%s\n", kind, f.Severity, filePath, description, note)
	}
}

// riskLine renders the header's Risk bullet: the verdict's risk, and,
// when an open finding raised it above what the reviewer reported, the
// reported risk beside it. Both are closed enum values, so the bullet is
// server text alone (BuildVerdict derives the one, and the other passed
// ValidateVerdictInput's closed enum). A Verdict with no ReportedRiskLevel
// recorded reads as unraised.
func riskLine(v review.Verdict) string {
	if v.ReportedRiskLevel == "" || v.ReportedRiskLevel == v.RiskLevel {
		return fmt.Sprintf("- **Risk**: %s\n", v.RiskLevel)
	}
	return fmt.Sprintf("- **Risk**: %s (reported %s by the reviewer; raised by its open findings)\n", v.RiskLevel, v.ReportedRiskLevel)
}

// carriedOverHeading opens the list of open findings earlier verdicts
// reported and this one did not, with their count (§26.1): the
// open-findings blocker counts them, so the comment lists them.
const carriedOverHeading = "**Still open from earlier reviews (%d):**"

// withheldLine is the one line a live comment gives, in place of their text,
// for the carried-over findings it counts without quoting (§30.8): server
// text built from counts alone.
const withheldLine = "- %d more counted in this verdict (%s); their text is not shown in this comment."

// withheldCouldNotReadLine is withheldLine for carried-over findings resting
// on what the reviewer could not read (§26.1): counted under their own
// blocker, and decided by a person, as their note says when quoted.
const withheldCouldNotReadLine = "- %d more resting on what the reviewer could not read (%s), counted in this verdict for a person to decide; their text is not shown in this comment."

// confirmedFixedHeading opens the list of findings this verdict confirmed
// fixed (§22.1.2), with their count: server text, which says what a
// confirmation is and that it can lapse.
const confirmedFixedHeading = "**Confirmed fixed by this review (%d):** listed by an earlier review, checked at this head and found fixed after its file changed since it was raised; no longer counted. The next review checks it again, and it counts again if the defect is back."

// confirmedFixedWithheldLine is the one line a live comment gives, in place
// of their text, for the confirmed findings only shadow reviews reported
// (§30.8): server text built from a count alone.
const confirmedFixedWithheldLine = "- %d more confirmed fixed; their text is not shown in this comment."

// ignoredOutcomesLine counts the outcomes the verdict stated that named no
// finding its turn was given, or two (§22.1.2): server text built from a
// count alone, never the identifiers the reviewer wrote.
const ignoredOutcomesLine = "**Outcomes ignored (%d):** this review stated an outcome for a finding it was not given; nothing changed for it."

// dismissedLine is the comment's one line for the pull request's dismissed
// findings (StandingDismissed, §26.1), with their number: server text built
// from a count alone. It says what they hold: the merge criterion
// dismissed_findings keeps the pull request from the auto-merge worker, and
// a person's Merge click merges it by naming each one.
const dismissedLine = "**Dismissed (%d):** rebutted by a person; not counted in this verdict. The auto-merge worker will not merge this pull request; a person merges it naming them."

// severityCounts renders counts as their non-zero tiers, highest first
// ("1 high, 2 low").
func severityCounts(c review.OpenFindings) string {
	var parts []string
	for _, tier := range []struct {
		n    int
		name review.RiskLevel
	}{{c.High, review.RiskLevelHigh}, {c.Medium, review.RiskLevelMedium}, {c.Low, review.RiskLevelLow}} {
		if tier.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", tier.n, tier.name))
		}
	}
	return strings.Join(parts, ", ")
}

// carriedOverNote is the server's note on a carried-over finding: whether
// a fix was recorded without reaching the head, whether it is a
// counter-review addition, checked or not, how wide its fix must be
// (repair, FindingsView.repairNote's answer) and what it rests on that the
// reviewer could not read. An ordinary open finding gets none.
func carriedOverNote(f StoredFinding, repair string) string {
	note := ""
	if f.Source == FindingSourceCounterReview {
		if f.UnverifiedAddition() {
			note = " _(added by the counter-review; unverified)_"
		} else {
			note = checkedAdditionNote
		}
	}
	if f.Status == FindingStatusFixRecorded {
		note += " _(a fix was recorded and has not reached the head; still counted)_"
	}
	note += repair
	if f.Standing() == StandingCouldNotRead {
		note += couldNotReadNote(f.CouldNotRead)
	}
	return note
}

// storedAngleBracketDecoder undoes the one escaping SanitizeWhyLine applies
// to stored reviewer text ('<' and '>' as entities, escapeFindingDescription).
var storedAngleBracketDecoder = strings.NewReplacer("&lt;", "<", "&gt;", ">")

// StoredTextAsWritten is stored reviewer text that names something to
// search or read (a pattern's locator, a could-not-read reference) with the
// angle brackets its storage escaped restored, for a reader that renders it
// as text and never as markup: `rg -n '<-done'` read as `&lt;-done` would,
// copied, find nothing.
func StoredTextAsWritten(stored string) string {
	return storedAngleBracketDecoder.Replace(stored)
}

// storedTextInCodeSpan renders stored reviewer text that names something
// to search or read (a pattern's locator, a could-not-read reference)
// inside a code span, as it was written. Such text is stored with '<' and
// '>' entity-escaped, which a code span shows literally: a locator such as
// `rg -n '<-done'` would read `&lt;-done` and, copied, find nothing. A code
// span is inert, so the brackets are restored; escapeFilePathForCodeSpan
// still replaces backticks and folds line breaks, so nothing in the text
// can close the span or start a line of its own, and renderFindingLine
// keeps the span off the description's line, so nothing before it can take
// its opening backtick. A literal "&lt;" the
// reviewer typed reads as "<": the one ambiguity of decoding stored text.
func storedTextInCodeSpan(s string) string {
	return escapeFilePathForCodeSpan(StoredTextAsWritten(s))
}

// repairNote says how wide a finding's fix must be (§26.1) when it reaches
// past the cited place: every place the same cause shows, with the
// locator that finds them, or the approach itself, naming the earlier
// finding when it is the server that asks for it (v.Rethink, whatever the
// reviewer's scope). A local finding, or one naming no scope, gets none.
// The locator is reviewer text, stored sanitized, and shown in a code span
// that nothing in it can close or break.
func (v FindingsView) repairNote(f Finding) string {
	if cause, ok := v.Rethink[f.IdentityHash]; ok {
		return rethinkNote(f, cause)
	}
	switch f.RepairScope {
	case review.RepairScopePattern:
		return " _(repair every place the same cause shows: `" + storedTextInCodeSpan(f.RepairLocator) + "`)_"
	case review.RepairScopeRethink:
		return " _(repair: rethink the approach, not this place)_"
	default:
		return ""
	}
}

// notCounted reports whether no blocker counts the reported finding f. One
// resting on what the reviewer could not read is outside the author's
// count, but has a blocker of its own.
func (v FindingsView) notCounted(f Finding) bool {
	row, ok := v.NotCounted[f.IdentityHash]
	return ok && row.Standing() != StandingCouldNotRead
}

// notCountedNote marks a reported finding outside the author's blocking
// count with its standing (§26.1), so a reader sees why the
// open-findings blocker leaves it out: rebutted earlier (dismissed) or a fix
// already on its way, a test suggestion, an optional finding, or a claim
// resting on what the reviewer could not read, which a person decides. A
// finding in the author's count gets no mark.
func (v FindingsView) notCountedNote(f Finding) string {
	row, ok := v.NotCounted[f.IdentityHash]
	if !ok {
		return ""
	}
	switch row.Standing() {
	case StandingSuggestion:
		return " _(a test that may help; not counted)_"
	case StandingOptional:
		return " _(optional; not counted)_"
	case StandingCouldNotRead:
		return couldNotReadNote(row.CouldNotRead)
	default:
		return " _(" + notCountedReason(row.Status) + "; not counted)_"
	}
}

// couldNotReadNote says what a finding's claim rests on that the reviewer
// could not read, and that a person decides it (§26.1). The reference is
// reviewer text: it is rendered in a code span, escaped as a file path is,
// and a kind this build does not know is shown the same way.
func couldNotReadNote(c *CouldNotRead) string {
	if c == nil {
		return ""
	}
	return " _(rests on `" + storedTextInCodeSpan(c.Reference) + "`, " + couldNotReadKindLabel(c.Kind) + ", which the reviewer could not read; a person decides)_"
}

// couldNotReadKindLabel names a CouldNotReadKind in the comment's words.
func couldNotReadKindLabel(k CouldNotReadKind) string {
	switch k {
	case CouldNotReadOtherRepository:
		return "in another repository"
	case CouldNotReadDependencySource:
		return "a dependency's source"
	case CouldNotReadRuntimeSetting:
		return "a runtime setting"
	case CouldNotReadExternalService:
		return "an external service"
	default:
		return "`" + escapeFilePathForCodeSpan(string(k)) + "`"
	}
}

// notCountedReason names a stored status the tally does not count.
func notCountedReason(s FindingStatus) string {
	switch s {
	case FindingStatusRebutted:
		return "rebutted earlier"
	case FindingStatusFixPending:
		return "an automatic fix is in progress"
	case FindingStatusFixOpen:
		return "an automatic fix pull request is open"
	case FindingStatusFixMerged:
		return "fixed by a merged automatic fix"
	case FindingStatusFixApplied:
		return "its suggested fix was applied"
	case FindingStatusFixed:
		return "confirmed fixed by an earlier review"
	default:
		return "stored status `" + escapeFilePathForCodeSpan(string(s)) + "`"
	}
}

// checkedAdditionNote marks a counter-review addition the server counted
// as checked (§26.6's amendment): it stays among the findings, and says
// which pass produced it.
const checkedAdditionNote = " _(added by the counter-review; fact-checked after it)_"

// unverifiedAdditionsHeading opens the list of counter-review additions
// the server could not count as checked, with their count (§26.6's
// amendment): listed apart from the findings and counted apart.
const unverifiedAdditionsHeading = "**Unverified -- added by the counter-review and not fact-checked (%d, counted apart from the findings):**"

// unverifiedAdditionReason says why an addition is unverified, from the
// server's resolution. It says only what the server found when the
// verdict was posted: "not found" is a statement about the trace as read
// then, and a trace not read in full yields "could not be confirmed",
// never a claim about what it holds (§26.1's lesson on the uncorroborated
// counter-review).
func unverifiedAdditionReason(c AdditionCheck) string {
	switch c {
	case AdditionNotRun:
		return "no fact-check run over it after the counter-review was reported"
	case AdditionNotFound:
		return "a fact-check run over it was reported, but none that started after the counter-review and completed was found in this turn's trace when the verdict was posted"
	case AdditionUnconfirmed:
		return "whether a fact-check ran over it could not be confirmed: this turn's trace could not be read in full when the verdict was posted"
	default:
		return "no fact-check run over it was confirmed"
	}
}

// shippableBlockersLeadIn opens the blocker lines under the Shippable
// bullet (§26.1). It is what marks them as the server's decision, computed
// from the verdict's inputs, rather than something the reviewer asserted.
const shippableBlockersLeadIn = "  - Kept above auto by (decided by the server, not asserted by the reviewer):\n"

// uncorroboratedCounterReviewNote says, on the blocker line, what the
// server-resolved review.CounterReviewUncorroborated means, since the
// reviewer's own payload said "done". It says only what the server knows:
// that it could not confirm the claim when the verdict was posted. It
// does not say what the trace holds, because the same value also comes
// from paths where the trace was never read or only partly read (no
// dispatched gen or event id on the turn, a failed corroboration query, a
// malformed row that was skipped) and from the accepted race where the
// counter-reviewer's finish event lands after the verdict (httpapi's
// readSubTaskTrace, reviewpost.BuildVerdict).
const uncorroboratedCounterReviewNote = " -- reported done, but the server could not confirm it from this turn's trace when the verdict was posted"

// renderShippableBlockers renders blockers as nested bullets under the
// Shippable header bullet: shippableBlockersLeadIn, then one line per
// blocker naming the input, its value, and the class that input alone
// forces, in review.ComputeShippable's parameter order. No blockers (an
// auto verdict) renders nothing at all.
//
// A blocker's Value is one of its input's closed-enum values on every
// verdict ValidateVerdictInput admits, but it is rendered through the
// code-span escaper anyway: an input that reaches the fail-conservative
// default carries its value verbatim (review.Blocker), and a backtick or
// newline in it must not be able to leave the code span it is rendered in.
func renderShippableBlockers(blockers []review.Blocker) string {
	if len(blockers) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(shippableBlockersLeadIn)
	for _, bl := range blockers {
		value := bl.Value
		if value == "" {
			value = "unset"
		}
		note := ""
		if bl.Input == review.ShippableInputCounterReview && bl.Value == string(review.CounterReviewUncorroborated) {
			note = uncorroboratedCounterReviewNote
		}
		fmt.Fprintf(&b, "    - %s `%s`%s (%s)\n", shippableInputLabel(bl.Input), escapeFilePathForCodeSpan(value), note, bl.Level)
	}
	return b.String()
}

// lineBreakFolder folds every CommonMark line ending (LF, CR, CRLF) into
// one space.
var lineBreakFolder = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")

// foldLineBreaks keeps a one-line reviewer field on the one line it is
// rendered on -- the header's adequacy explanation (RenderVerdictComment's
// "The header's reviewer text cannot open a list item there") and each
// finding's description in the appendix ("A finding's description is one line"): with
// no line break left, nothing in it can begin a line, so nothing in it can
// open a list item, a heading or a code fence.
func foldLineBreaks(s string) string {
	return lineBreakFolder.Replace(s)
}

// escapeListItemOpeners backslash-escapes the marker of every line of s
// that could open a list item: after any indentation of spaces and tabs,
// a bullet (-, + or *) or an ordered marker (one to nine digits, then . or
// )), followed by a space, a tab or the end of the line. Both LF and CR
// end a line, as they do for CommonMark. Whether a deeply indented marker
// would open an item depends on the blocks around it, so this does not
// try to tell: it escapes every one, and the only cost is a visible
// backslash should such a line sit in an indented code block. An escaped
// marker renders as the literal character and opens nothing; every other
// byte of s is kept as it was, so text with no such line comes back
// unchanged.
func escapeListItemOpeners(s string) string {
	var b strings.Builder
	lineStart := true
	for i := 0; i < len(s); {
		if lineStart {
			lineStart = false
			j := i
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if k, ok := listMarkerAt(s, j); ok {
				b.WriteString(s[i:k])
				b.WriteByte('\\')
				i = k
				continue
			}
		}
		c := s[i]
		b.WriteByte(c)
		if c == '\n' || c == '\r' {
			lineStart = true
		}
		i++
	}
	return b.String()
}

// listMarkerAt reports whether a list-item marker starts at s[j], and if
// so the index of the marker's punctuation byte -- the bullet itself, or
// the . or ) after an ordered marker's digits -- which is the byte a
// backslash escapes.
func listMarkerAt(s string, j int) (int, bool) {
	if j >= len(s) {
		return 0, false
	}
	if c := s[j]; c == '-' || c == '+' || c == '*' {
		return j, endsListMarker(s, j+1)
	}
	d := j
	for d < len(s) && d-j < 9 && s[d] >= '0' && s[d] <= '9' {
		d++
	}
	if d == j || d >= len(s) || (s[d] != '.' && s[d] != ')') {
		return 0, false
	}
	return d, endsListMarker(s, d+1)
}

// endsListMarker reports whether what follows a list-item marker at s[p]
// lets it open an item: a space, a tab, a line ending or the end of s.
func endsListMarker(s string, p int) bool {
	return p >= len(s) || s[p] == ' ' || s[p] == '\t' || s[p] == '\n' || s[p] == '\r'
}

// shippableInputLabel is the readout's name for one of
// review.ComputeShippable's inputs, matching the wording the rest of the
// comment already uses for the same field (the header's "Risk" and
// "Premise", the appendix's "Test coverage").
func shippableInputLabel(input review.ShippableInput) string {
	switch input {
	case review.ShippableInputRiskLevel:
		return "risk level"
	case review.ShippableInputTestsCoverage:
		return "test coverage"
	case review.ShippableInputPremise:
		return "premise"
	case review.ShippableInputDescriptionAdequacy:
		return "description adequacy"
	case review.ShippableInputCounterReview:
		return "counter-review"
	case review.ShippableInputOpenFindings:
		return "open findings"
	case review.ShippableInputCouldNotRead:
		return "findings resting on what the reviewer could not read"
	case review.ShippableInputContestedPoints:
		return "contested points"
	default:
		return escapeFindingDescription(string(input))
	}
}

// renderProposedBody renders proposedBody (digest.ProposedBody, the
// agent's own optional PR-body rewrite proposal, §26.2) as a
// collapsed "Suggested PR description" block -- an empty/blank
// proposedBody renders NOTHING at all (not even a "none reported"
// sentence, unlike Architecture choices/Risks to the stack above): most
// reviews propose no rewrite at all (only a review that itself found the
// description drifting or misleading has any reason to), so an empty
// section header on every ordinary review would be pure noise, unlike
// those other two sections, which are meant to appear on every review
// with SOMETHING to say about them.
//
// Rendered UNCONDITIONALLY on authorship or the repo's own
// descriptionAutofix flag -- §26.2's own graduated remediation is about
// which PRs additionally get a REAL WRITE (internal/app/outboxworker's
// own description-autofix notifier, re-verifying Narvi-authorship and the
// flag SERVER-SIDE at delivery time, never here): this function has no
// access to either fact (a pure function, §11, no I/O of its own) and
// would have no principled way to gate on them even if it did -- a human
// reading this comment benefits from seeing the suggestion either way,
// exactly like §26.2's own "human-authored PRs: a proposed body rendered
// in the digest" wording already states explicitly for that case, applied
// here uniformly to every case rather than conditionally.
func renderProposedBody(proposedBody string) string {
	trimmed := strings.TrimSpace(proposedBody)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("<details>\n<summary>Suggested PR description</summary>\n\n")
	b.WriteString(escapeFindingDescription(closeCodeBlock(trimmed, nil, 0)))
	b.WriteString("\n\n</details>\n\n")
	return b.String()
}

// renderContestedPoints renders contestedPoints (digest.ContestedPoints, the
// deep path's own inter-agent disagreement narrative, §26.4) as a
// "### Contested points" section -- an empty/blank contestedPoints renders
// NOTHING at all (not even a "none reported" sentence, the SAME choice
// renderProposedBody already makes for ProposedBody immediately below, for
// the identical reason): the ordinary, common case -- every light-path
// review, and most deep-path reviews too -- has no disagreement to report
// at all, so a "none reported" heading on every ordinary review would be
// pure noise, unlike Architecture choices/Risks to the stack above, which
// are meant to appear on every review with something to say (even if that
// something is an honest "none reported").
//
// Unlike renderProposedBody's own collapsed `<details>` treatment,
// Contested points renders as a plain, always-visible section: §26.4's own
// "agent disagreement is precisely the signal that a human must decide"
// framing is exactly the kind of content a maintainer should not have to
// expand a fold to see.
func renderContestedPoints(contestedPoints string) string {
	trimmed := strings.TrimSpace(contestedPoints)
	if !hasContestedPoints(contestedPoints) {
		return ""
	}
	var b strings.Builder
	b.WriteString("### Contested points\n\n")
	b.WriteString(escapeFindingDescription(trimmed))
	b.WriteString("\n\n")
	return b.String()
}

// HasContestedPoints reports whether d carries contested points: its
// ContestedPoints is non-blank after trimming, on either path. It is the
// one predicate behind both the "Contested points" section
// (renderContestedPoints) and the contested-points blocker BuildVerdict
// passes to review.ComputeShippable (§26.1), so a section that renders
// is always a blocker and a blocker always has its section.
func HasContestedPoints(d Digest) bool {
	return hasContestedPoints(d.ContestedPoints)
}

// hasContestedPoints is HasContestedPoints over the field alone.
func hasContestedPoints(contestedPoints string) bool {
	return strings.TrimSpace(contestedPoints) != ""
}

// renderArchDecision renders one ArchDecision as a single bullet block --
// three labeled sub-lines under one leading bullet, mirroring this
// file's own established "typed struct -> a few labeled lines" rendering
// idiom (e.g. the header's own "- **Risk**: ..." lines above). A blank
// field (legal -- ArchDecision is not validation-enforced this Step,
// digest.go's own doc comment) still renders its own labeled line with
// nothing after it, rather than silently omitting that sub-line: an
// agent that names a Decision but leaves RejectedAlternative blank is
// visibly incomplete to a human reader, never silently smoothed over.
//
// text returns the text to render for a field, given the block's lines so
// far: the field itself, or its start in a cut comment, its code block
// closed.
func renderArchDecision(ad ArchDecision, text func(before, field string) string) string {
	var b strings.Builder
	for _, field := range []struct{ label, value string }{
		{"- **Decision**: ", ad.Decision},
		{"  **Alternative rejected**: ", ad.RejectedAlternative},
		{"  **Convention conformance**: ", ad.ConventionConformance},
	} {
		b.WriteString(field.label)
		b.WriteString(escapeFindingDescription(text(b.String(), strings.TrimSpace(field.value))) + "\n")
	}
	return b.String()
}

// findingDescriptionEscaper escapes '<' and '>' before untrusted,
// model-authored free text is interpolated into the rendered comment body.
// Despite its name (kept for historical/call-site continuity -- it was
// introduced for Finding.Description alone), this is now this FILE's
// general untrusted-free-text escaper: every field VerdictInput's POST
// body lets the reviewing model author as open prose -- Finding.Description
// (finding.go's own doc comment); since a Phase 5 audit finding closed
// the gap §26.1/§26.2/69 opened, every Digest field of the SAME
// provenance (Summary, AdequacyExplanation, StackRisks, UnverifiedLimits,
// ProposedBody, ContestedPoints, and each ArchDecision's own three
// fields); and the verdict's own narrative `summary` parameter
// (VerdictInput.Summary -- RenderVerdictComment's why-line, rendered
// immediately under the header bullets) -- all share the identical
// hazard and all now go through this SAME escaper. That narrative
// summary was NOT part of the audit finding's own explicitly-scoped
// field list (it predates that work, so it was not one of the fields
// added then), but it is the identical hazard in the identical
// function, one line above "### What this PR does": an unclosed
// "<details>" there swallows EVERY section below it -- What this PR
// does, Architecture choices, Risks to the stack, Contested points --
// which is the same "hides the merge-decision content" failure the
// audit finding traced through Digest.Summary, reached through a field
// that merely happened to predate the Steps under audit.
// All of it can legitimately contain generics, tags, or comparisons (e.g.
// "List<int>", "a < b") -- left unescaped, GitHub's own markdown renderer
// would read an unescaped '<' as the start of a literal HTML tag rather
// than the model's own text, silently dropping, mangling, or (worse, for
// an unclosed "<details>") swallowing every section that follows it,
// exactly the concrete failure the audit finding traced through
// Digest.Summary. Narrower than html.EscapeString on purpose: '<'/'>' are
// the only characters that can change how GitHub parses the SURROUNDING
// markdown structure here; '&' (which html.EscapeString would also
// escape) has no equivalent structural effect in this context, so leaving
// it alone avoids turning ordinary prose like "fetch & retry" into "fetch
// &amp; retry" for no safety benefit.
//
// internal/adapters/inbound/httpapi's own description-autofix delivery
// path independently arrived at the identical treatment for a PR's
// original body (RenderAutofixBody, autofixbody.go, this same package) --
// this escaper, not a second one, is what that call site already reuses.
var findingDescriptionEscaper = strings.NewReplacer("<", "&lt;", ">", "&gt;")

// escapeFindingDescription applies findingDescriptionEscaper to s -- the
// one call site every untrusted-free-text interpolation in this file goes
// through (see findingDescriptionEscaper's own doc comment for the full,
// now-broader, list of fields), so the escaping discipline can never be
// forgotten at a new call site the way an inline strings.NewReplacer call
// at each site could be.
func escapeFindingDescription(s string) string {
	return findingDescriptionEscaper.Replace(s)
}

// filePathCodeSpanEscaper neutralizes a Finding's own untrusted,
// model-authored FilePath (finding.go's own doc comment) before it is
// interpolated inside a SINGLE-backtick inline code span (e.g. "`%s:%d`",
// RenderVerdictComment above) -- a different hazard from
// findingDescriptionEscaper's own '<'/'>' concern, and so a DIFFERENT
// escaper: inside a backtick code span, GitHub's markdown parser does not
// interpret '<'/'>' (or any other markdown) at all, so
// findingDescriptionEscaper would not even apply here -- but a backtick
// INSIDE FilePath closes the single-backtick span early (the parser
// matches the FIRST subsequent backtick, however short the run), and a
// newline inside it breaks the bullet onto new line(s) that render as
// ordinary markdown rather than code-span text -- either one lets an
// attacker-controlled path splice attacker-chosen markdown/HTML (e.g. a
// second "<details>") into the surrounding comment structure, exactly the
// class of hazard findingDescriptionEscaper closes for Description, via a
// different mechanical route specific to code spans. A backtick becomes a
// visually similar apostrophe (removing it outright would silently
// collapse "a`b" and "ab" into the same rendered path, which an
// apostrophe substitution avoids while still being unambiguously not a
// code-span delimiter); a newline (or the '\r' half of a CRLF pair)
// becomes a single space, keeping the finding on its own one-line bullet
// rather than splitting it across lines the surrounding markdown was
// never structured for.
var filePathCodeSpanEscaper = strings.NewReplacer("`", "'", "\n", " ", "\r", " ")

// escapeFilePathForCodeSpan applies filePathCodeSpanEscaper to s -- the
// one call site every Finding.FilePath interpolation inside a backtick
// code span in this file goes through, mirroring escapeFindingDescription's
// own "one call site, never inlined per-site" discipline immediately
// above.
func escapeFilePathForCodeSpan(s string) string {
	return filePathCodeSpanEscaper.Replace(s)
}
