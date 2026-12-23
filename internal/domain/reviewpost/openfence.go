package reviewpost

import (
	"regexp"
	"strings"
)

// openCodeFence returns the line that closes the code block s leaves open,
// or "" when what follows s, on a line of its own indented by indent
// columns, is not inside one. A list item that line is not indented enough
// for ends there, and a block open in the item with it.
func openCodeFence(s string, indent int) string {
	b := &markdownBlock{}
	for _, line := range strings.Split(lineEnds.Replace(s), "\n") {
		b.next(expandTabs(line))
	}
	margin := ""
	for b.item != nil && indent >= len(margin)+b.indent {
		margin += strings.Repeat(" ", b.indent)
		b = b.item
	}
	if b.fence == "" {
		return ""
	}
	return margin + b.fence
}

// closeCodeBlock returns s, then the line that closes the code block it
// would leave open around what the comment renders next, indented by indent
// columns. rendered is commentCut.text's.
func closeCodeBlock(s string, rendered func(string) string, indent int) string {
	before := s
	if rendered != nil {
		before = rendered(s)
	}
	if fence := openCodeFence(before, indent); fence != "" {
		return s + "\n" + fence
	}
	return s
}

// lineEnds turns every CommonMark line ending into LF.
var lineEnds = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// markdownBlock follows the blocks a text opens, line by line and as
// CommonMark reads them, no further than it takes to tell which code
// fences are open: the fences, the list items that can hold one, and the
// paragraphs that can hold a list item open. Block quotes and HTML blocks
// are left out, since the comment escapes every '<' and '>' of the texts
// this reads. Tables and link definitions are read as paragraphs, which can
// misplace a fence only when one of them stands in, or right before, a list
// item.
type markdownBlock struct {
	fence     string         // the open code fence, "" for none
	paragraph bool           // the last line belongs to a paragraph
	item      *markdownBlock // the open list item
	indent    int            // the column where item's content starts
	blank     bool           // this item has had blank lines only
	depth     int            // how many items this block is in
}

// maxItemDepth is how many list items deep a text is followed; a marker in
// the last one is read as text. A line is read again for each item it opens,
// so a line of markers alone would take the square of its length.
const maxItemDepth = 100

// listMarker matches a list item's marker and what follows it.
var listMarker = regexp.MustCompile(`^([-+*]|[0-9]{1,9}[.)])( .*)?$`)

// numberedOne matches the marker of an ordered list that starts at 1.
var numberedOne = regexp.MustCompile(`^0*1[.)]$`)

// underline matches the line that makes a heading of the paragraph above.
var underline = regexp.MustCompile(`^(=+|-+) *$`)

// notParagraph matches a heading or a thematic break.
var notParagraph = regexp.MustCompile(`^(#{1,6}( .*)?|(\* *){3,}|(- *){3,}|(_ *){3,})$`)

// next reads one line, its tabs expanded.
func (b *markdownBlock) next(line string) {
	text := strings.TrimLeft(line, " ")
	indent := len(line) - len(text)

	if b.item != nil {
		switch {
		case indent >= b.indent, text == "" && !b.item.blank:
			b.item.blank = b.item.blank && text == ""
			b.item.next(line[min(b.indent, len(line)):])
			return
		case text != "" && b.item.inParagraph() && (indent > 3 || !opensBlock(text)):
			// A paragraph goes on without its item's indentation.
			return
		}
		b.item = nil
	}

	if b.fence != "" {
		run, rest := fenceRun(text)
		if indent <= 3 && strings.HasPrefix(run, b.fence) && strings.TrimSpace(rest) == "" {
			b.fence = ""
		}
		return
	}

	marker := listMarker.FindStringSubmatch(text)
	if b.depth == maxItemDepth {
		marker = nil
	}
	if marker != nil && b.paragraph {
		// Only an item with content, and numbered 1 if at all, can follow
		// a paragraph's line.
		numbered := len(marker[1]) > 1
		if strings.TrimSpace(marker[2]) == "" || numbered && !numberedOne.MatchString(marker[1]) {
			marker = nil
		}
	}
	switch {
	case text == "":
		b.paragraph = false
	case indent > 3:
		// Indented code, or the paragraph's next line.
	case opensFence(text):
		b.fence, _ = fenceRun(text)
		b.paragraph = false
	case notParagraph.MatchString(text), b.paragraph && underline.MatchString(text):
		b.paragraph = false
	case marker != nil:
		content := strings.TrimLeft(marker[2], " ")
		spaces := len(marker[2]) - len(content)
		if content == "" || spaces > 4 {
			spaces = 1
		}
		b.paragraph = false
		b.item = &markdownBlock{blank: content == "", depth: b.depth + 1}
		b.indent = indent + len(marker[1]) + spaces
		if content != "" {
			b.item.next(line[b.indent:])
		}
	default:
		b.paragraph = true
	}
}

// inParagraph reports whether the innermost open block is a paragraph.
func (b *markdownBlock) inParagraph() bool {
	if b.item != nil {
		return b.item.inParagraph()
	}
	return b.paragraph
}

// opensBlock reports whether text, a line without its indentation, starts a
// block rather than going on with a paragraph.
func opensBlock(text string) bool {
	return opensFence(text) || notParagraph.MatchString(text) || listMarker.MatchString(text)
}

// opensFence reports whether text opens a code block: three or more
// backticks or tildes, with no backtick after a run of backticks.
func opensFence(text string) bool {
	run, rest := fenceRun(text)
	return len(run) >= 3 && (run[0] == '~' || !strings.Contains(rest, "`"))
}

// fenceRun splits text after the backticks, or the tildes, it starts with.
func fenceRun(text string) (run, rest string) {
	if text == "" || (text[0] != '`' && text[0] != '~') {
		return "", text
	}
	rest = strings.TrimLeft(text, text[:1])
	return text[:len(text)-len(rest)], rest
}

// expandTabs replaces line's tabs with spaces up to the next multiple of
// four columns, as CommonMark reads an indentation.
func expandTabs(line string) string {
	if !strings.Contains(line, "\t") {
		return line
	}
	var b strings.Builder
	column := 0
	for _, r := range line {
		if r != '\t' {
			b.WriteRune(r)
			column++
			continue
		}
		n := 4 - column%4
		b.WriteString(strings.Repeat(" ", n))
		column += n
	}
	return b.String()
}
