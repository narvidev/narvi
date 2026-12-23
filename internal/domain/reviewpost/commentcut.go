package reviewpost

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/narvidev/narvi/internal/domain/review"
)

// MaxCommentBytes is the longest review comment RenderVerdictComment
// returns. GitHub refuses a comment over 65,536 characters; a text never
// has more characters than bytes, so a bound in bytes holds however GitHub
// counts them.
const MaxCommentBytes = 65536

const (
	// maxCutTextBytes is what a cut comment keeps of each of the review's
	// own texts (the summary, the digest's sections), as rendered.
	maxCutTextBytes = 3000
	// maxCutArchDecisionsBytes is what it keeps of the architecture
	// decisions together, each one whole or left out but for a field over
	// maxCutArchFieldBytes.
	maxCutArchDecisionsBytes = 9000
	maxCutArchFieldBytes     = 1000
	// cutNoticeRoom and cutListRoom are kept free for the server's own
	// lines on what is missing: the notice, and one line per list.
	cutNoticeRoom = 400
	cutListRoom   = 120
)

// cutFindingBytes are the lengths a cut comment tries for a finding's
// description, longest first. The first at which every finding fits is
// kept; past the last, whole findings are left out instead.
var cutFindingBytes = []int{4000, 2000, 1000, 500}

// commentCut renders a review too long for one GitHub comment, and counts
// what it leaves out so that notice can say it. The findings and the
// server's own lines come first: the suggested description goes entirely,
// the review's texts are cut to a length, and the findings share what
// remains, shortened first, then left out: those that do not count, then the
// least severe.
//
// Every method cuts nothing on a nil commentCut, which is how a review that
// fits renders whole.
type commentCut struct {
	texts      int  // texts cut short, findings' descriptions included
	paths      int  // findings' file paths cut short
	noProposal bool // the suggested pull request description
	decisions  int  // architecture decisions left out
	findings   leftOut
}

// leftOut counts findings a cut comment leaves out, those that count by
// severity, as the header's blockers do.
type leftOut struct {
	counted    review.OpenFindings
	notCounted int
}

func (l *leftOut) add(it findingItem) {
	if it.notCounted {
		l.notCounted++
		return
	}
	countSeverity(&l.counted.High, &l.counted.Medium, &l.counted.Low, it.finding.Severity)
}

func (l leftOut) total() int {
	return l.counted.High + l.counted.Medium + l.counted.Low + l.notCounted
}

// String renders the counts: "1 high, 2 low, 3 not counted".
func (l leftOut) String() string {
	parts := severityCounts(l.counted)
	if l.notCounted == 0 {
		return parts
	}
	if parts != "" {
		parts += ", "
	}
	return parts + fmt.Sprintf("%d not counted", l.notCounted)
}

// notice says what the comment leaves out: server text built from counts,
// under the header. Empty for a whole comment. It names Narvi's review page
// for the findings alone: that page lists them all, but cuts a long text
// too, and does not show the suggested description.
func (c *commentCut) notice() string {
	if c == nil {
		return ""
	}
	var missing []string
	if n := c.findings.total(); n > 0 {
		missing = append(missing, fmt.Sprintf("%s (%s), all listed on this pull request's review page in Narvi", plural(n, "finding"), c.findings))
	}
	if c.noProposal {
		missing = append(missing, "the suggested pull request description")
	}
	if c.decisions > 0 {
		missing = append(missing, plural(c.decisions, "architecture decision"))
	}
	if c.texts > 0 {
		missing = append(missing, "the end of "+plural(c.texts, "text")+", each marked where it is cut")
	}
	if c.paths > 0 {
		missing = append(missing, "the start of "+plural(c.paths, "file path"))
	}
	return "**This review is too long for one GitHub comment, so this one is incomplete.** Not shown: " +
		strings.Join(missing, "; ") + ".\n\n"
}

// text cuts one of the review's texts, and closes the code block it leaves
// open, cut or whole. rendered returns what the comment holds from the start
// of a block to the end of the text it is given, which says whether that end
// falls inside a code block; nil for a text that starts its own paragraph.
func (c *commentCut) text(s string, rendered func(kept string) string) string {
	if c != nil {
		s = c.count(cutText(s, maxCutTextBytes, rendered))
	}
	return closeCodeBlock(s, rendered, 0)
}

// after is text's rendered for a text that follows before.
func after(before string) func(string) string {
	return func(kept string) string { return before + kept }
}

// line cuts a text rendered on one line.
func (c *commentCut) line(s string) string {
	if c == nil {
		return s
	}
	return c.count(cutLineText(s, maxCutTextBytes))
}

// count records whether a text was cut, and returns it.
func (c *commentCut) count(s string, wasCut bool) string {
	if wasCut {
		c.texts++
	}
	return s
}

// proposedBody leaves the suggested description out of a cut comment.
func (c *commentCut) proposedBody(rendered string) string {
	if c == nil || rendered == "" {
		return rendered
	}
	c.noProposal = true
	return ""
}

// archDecisions renders the architecture decisions, in order; a cut comment
// stops at the first that does not fit their room.
func (c *commentCut) archDecisions(decisions []ArchDecision) []string {
	lines := make([]string, 0, len(decisions))
	room := maxCutArchDecisionsBytes
	for i, ad := range decisions {
		texts := 0
		line := renderArchDecision(ad, func(before, field string) string {
			if c != nil {
				var wasCut bool
				if field, wasCut = cutText(field, maxCutArchFieldBytes, after(before)); wasCut {
					texts++
				}
			}
			// The next field goes on with the decision's item.
			return closeCodeBlock(field, after(before), 2)
		})
		if c != nil {
			if room -= len(line); room < 0 {
				c.decisions = len(decisions) - i
				return append(lines, fmt.Sprintf("- _%s not shown._\n", plural(c.decisions, "more decision")))
			}
			c.texts += texts
		}
		lines = append(lines, line)
	}
	return lines
}

// findingList is one list of the appendix: the server's heading, a line per
// finding, and the server's lines after them.
type findingList struct {
	heading string
	items   []findingItem
	after   string
}

// findingItem is one finding with the server's note on it. notCounted says
// no blocker of the verdict counts it.
type findingItem struct {
	finding    Finding
	note       string
	notCounted bool
}

func (l *findingList) add(f Finding, note string, notCounted bool) {
	l.items = append(l.items, findingItem{finding: f, note: note, notCounted: notCounted})
}

// findingLists renders lists. A cut comment gives them what is left of
// MaxCommentBytes once used bytes, the rest of the comment, are counted.
func (c *commentCut) findingLists(lists []findingList, used int) string {
	if c == nil {
		var b strings.Builder
		for _, l := range lists {
			b.WriteString(l.heading)
			for _, it := range l.items {
				b.WriteString(renderFindingLine(it.finding, it.note))
			}
			b.WriteString(l.after)
		}
		return b.String()
	}

	room := MaxCommentBytes - cutNoticeRoom - used
	for _, l := range lists {
		room -= len(l.heading) + len(l.after) + cutListRoom
	}
	var lines []cutLine
	for _, limit := range cutFindingBytes {
		lines = cutFindingLines(lists, limit)
		total := 0
		for _, line := range lines {
			total += len(line.text)
		}
		if total <= room {
			break
		}
	}

	// The most severe findings take the room first, whatever list they are
	// in, and those that do not count take it last. The room only shrinks,
	// so the first one that does not fit ends it: none is shown while a more
	// severe one is not.
	shown := make([]bool, len(lines))
	for tier := 0; tier <= lastCutTier; tier++ {
		for i, line := range lines {
			if line.tier == tier {
				room -= len(line.text)
				shown[i] = room >= 0
			}
		}
	}

	var b strings.Builder
	next := 0
	for _, l := range lists {
		b.WriteString(l.heading)
		var left leftOut
		for _, it := range l.items {
			line := lines[next]
			if shown[next] {
				b.WriteString(line.text)
				c.texts += line.texts
				c.paths += line.paths
			} else {
				left.add(it)
				c.findings.add(it)
			}
			next++
		}
		if n := left.total(); n > 0 {
			fmt.Fprintf(&b, "- _%d more not shown (%s)._\n", n, left)
		}
		b.WriteString(l.after)
	}
	return b.String()
}

// cutLine is one finding's line in a cut comment: its tier, 0 for the first
// to get room, and whether its description and its path were cut (0 or 1).
type cutLine struct {
	text  string
	tier  int
	texts int
	paths int
}

// lastCutTier is the tier of the findings that do not count, after high (0),
// medium (1) and low (2).
const lastCutTier = 3

// cutFindingLines renders every finding of lists, in order, its description
// cut to limit.
func cutFindingLines(lists []findingList, limit int) []cutLine {
	var lines []cutLine
	for _, l := range lists {
		for _, it := range l.items {
			// A severity this build does not know ranks as high, as
			// countSeverity counts it.
			line := cutLine{}
			switch {
			case it.notCounted:
				line.tier = lastCutTier
			case it.finding.Severity == review.RiskLevelMedium:
				line.tier = 1
			case it.finding.Severity == review.RiskLevelLow:
				line.tier = 2
			}
			f := it.finding
			var wasCut bool
			if f.Description, wasCut = cutLineText(f.Description, limit); wasCut {
				line.texts = 1
			}
			if path := endOfPath(f.FilePath); path != f.FilePath {
				f.FilePath, line.paths = path, 1
			}
			line.text = renderFindingLine(f, it.note)
			lines = append(lines, line)
		}
	}
	return lines
}

// cutText returns s when it renders in limit bytes, else its start and,
// in a paragraph of its own, a mark saying how much is missing. rendered is
// commentCut.text's.
//
// A cut inside a code block closes the block first: left open, it would
// swallow every section after it, the server's included. Nothing is added
// to a line of the text: a line that closes a code block closes nothing
// once something follows it.
func cutText(s string, limit int, rendered func(kept string) string) (text string, wasCut bool) {
	kept, mark := cutAt(s, limit)
	if mark == "" {
		return s, false
	}
	return closeCodeBlock(kept, rendered, 0) + "\n\n" + mark, true
}

// cutLineText is cutText for a text rendered on one line, after a label,
// its line breaks folded: the mark follows it there, and nothing in it can
// open a code block.
func cutLineText(s string, limit int) (text string, wasCut bool) {
	kept, mark := cutAt(s, limit)
	if mark == "" {
		return s, false
	}
	return kept + " " + mark, true
}

// cutAt returns s and no mark when it renders in limit bytes, else its
// start, ending on a word when one ends close by, and the mark. The mark
// holds no backtick: a code span the cut leaves open must not find its end
// in it.
func cutAt(s string, limit int) (kept, mark string) {
	kept = renderedPrefix(s, limit)
	if len(kept) == len(s) {
		return s, ""
	}
	if i := strings.LastIndexAny(kept, " \t\r\n"); i >= 0 && i > len(kept)-64 {
		kept = kept[:i]
	}
	kept = strings.TrimRight(kept, " \t\r\n")
	return kept, fmt.Sprintf("_(cut here, %s not shown)_", plural(utf8.RuneCountInString(s[len(kept):]), "more character"))
}

// renderedPrefix returns the longest prefix of s, ending on a character,
// that takes at most limit bytes once escapeFindingDescription has escaped
// it.
func renderedPrefix(s string, limit int) string {
	for i, r := range s {
		size := utf8.RuneLen(r)
		if r == '<' || r == '>' {
			size = len("&lt;")
		}
		if limit -= size; limit < 0 {
			return s[:i]
		}
	}
	return s
}

// plural renders n things: "1 finding", "2 findings".
func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
