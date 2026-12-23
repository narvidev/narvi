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
	// maxCutPathBytes is what it keeps of a finding's file path.
	maxCutPathBytes = 512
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
// remains, shortened first, then left out from the least severe. Nothing is
// lost: Narvi keeps the whole review, and the notice says so.
//
// Every method is a no-op on a nil commentCut, which is how a review that
// fits renders whole.
type commentCut struct {
	texts         int  // texts cut short, findings' descriptions included
	noProposal    bool // the suggested pull request description
	decisions     int  // architecture decisions left out
	findings      int  // findings left out
	findingsCount review.OpenFindings
}

// notice says what the comment leaves out: server text built from counts,
// under the header. Empty for a whole comment.
func (c *commentCut) notice() string {
	if c == nil {
		return ""
	}
	var missing []string
	if c.findings > 0 {
		missing = append(missing, fmt.Sprintf("%s (%s)", plural(c.findings, "finding"), severityCounts(c.findingsCount)))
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
	return "**This review is too long for one GitHub comment, so this one is incomplete.** Not shown: " +
		strings.Join(missing, "; ") + ". Open this pull request's review in Narvi to read it whole.\n\n"
}

// block cuts a text that starts its own paragraph.
func (c *commentCut) block(s string) string {
	if c == nil {
		return s
	}
	return c.count(cutText(s, maxCutTextBytes, false))
}

// afterLabel cuts a text rendered after a label on the same line.
func (c *commentCut) afterLabel(s string) string {
	if c == nil {
		return s
	}
	return c.count(cutText(s, maxCutTextBytes, true))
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
		if c != nil {
			for _, field := range []*string{&ad.Decision, &ad.RejectedAlternative, &ad.ConventionConformance} {
				var wasCut bool
				if *field, wasCut = cutText(strings.TrimSpace(*field), maxCutArchFieldBytes, true); wasCut {
					texts++
				}
			}
		}
		line := renderArchDecision(ad)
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
// finding, and the server's lines after them. noLongerCounted marks the
// findings this review confirmed fixed.
type findingList struct {
	heading         string
	items           []findingItem
	after           string
	noLongerCounted bool
}

// findingItem is one finding with the server's note on it.
type findingItem struct {
	finding Finding
	note    string
}

func (l *findingList) add(f Finding, note string) {
	l.items = append(l.items, findingItem{finding: f, note: note})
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
	// in, and those no longer counted take it last. The room only shrinks,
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
		var left review.OpenFindings
		hidden := 0
		for _, it := range l.items {
			line := lines[next]
			if shown[next] {
				b.WriteString(line.text)
				c.texts += line.texts
			} else {
				hidden++
				countSeverity(&left.High, &left.Medium, &left.Low, it.finding.Severity)
				countSeverity(&c.findingsCount.High, &c.findingsCount.Medium, &c.findingsCount.Low, it.finding.Severity)
			}
			next++
		}
		if hidden > 0 {
			c.findings += hidden
			fmt.Fprintf(&b, "- _%d more not shown (%s)._\n", hidden, severityCounts(left))
		}
		b.WriteString(l.after)
	}
	return b.String()
}

// cutLine is one finding's line in a cut comment: its tier, 0 for the first
// to get room, and how many of its texts were cut.
type cutLine struct {
	text  string
	tier  int
	texts int
}

// lastCutTier is the tier of the findings no longer counted, after high (0),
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
			case l.noLongerCounted:
				line.tier = lastCutTier
			case it.finding.Severity == review.RiskLevelMedium:
				line.tier = 1
			case it.finding.Severity == review.RiskLevelLow:
				line.tier = 2
			}
			f := it.finding
			var wasCut bool
			if f.Description, wasCut = cutText(foldLineBreaks(f.Description), limit, true); wasCut {
				line.texts++
			}
			if kept := renderedPrefix(f.FilePath, maxCutPathBytes); len(kept) < len(f.FilePath) {
				f.FilePath = kept + "..."
				line.texts++
			}
			line.text = renderFindingLine(f, it.note)
			lines = append(lines, line)
		}
	}
	return lines
}

// cutText returns s when it renders in limit bytes, else its start and a
// mark saying how much is missing. The mark holds no backtick: a code span
// the cut leaves open must not find its end in it. afterLabel says s is
// rendered after a label, so its first line does not start a line.
//
// A cut inside a code block closes it: left open, it would swallow every
// section after it, the server's included.
func cutText(s string, limit int, afterLabel bool) (text string, wasCut bool) {
	kept := renderedPrefix(s, limit)
	if len(kept) == len(s) {
		return s, false
	}
	// End on a word, when one ends close by.
	if i := strings.LastIndexAny(kept, " \t\r\n"); i >= 0 && i > len(kept)-64 {
		kept = kept[:i]
	}
	kept = strings.TrimRight(kept, " \t\r\n")
	mark := fmt.Sprintf("_(cut here, %s not shown)_", plural(utf8.RuneCountInString(s[len(kept):]), "more character"))
	if fence := openCodeFence(kept, afterLabel); fence != "" {
		return kept + "\n" + fence + "\n" + mark, true
	}
	return kept + " " + mark, true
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

// openCodeFence returns the line that closes the code block s ends inside,
// or "" when it ends outside one. It follows CommonMark: a fence is a line
// of three or more backticks or tildes, indented by three spaces at most; a
// backtick fence has no backtick after it; it is closed by as many of the
// same character, or more, alone on their line. The closing line keeps the
// opening one's indentation, so that it closes a block inside a list item
// rather than opening another after it.
func openCodeFence(s string, afterLabel bool) string {
	open := ""
	for i, line := range strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s), "\n") {
		if i == 0 && afterLabel {
			continue
		}
		text := strings.TrimLeft(line, " ")
		indent := len(line) - len(text)
		if indent > 3 || text == "" || (text[0] != '`' && text[0] != '~') {
			continue
		}
		rest := strings.TrimLeft(text, text[:1])
		run := text[:len(text)-len(rest)]
		switch fence := strings.TrimLeft(open, " "); {
		case len(run) < 3:
		case open == "":
			if run[0] == '~' || !strings.Contains(rest, "`") {
				open = line[:indent] + run
			}
		case strings.HasPrefix(run, fence) && strings.TrimSpace(rest) == "":
			open = ""
		}
	}
	return open
}

// plural renders n things: "1 finding", "2 findings".
func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
