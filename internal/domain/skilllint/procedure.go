package skilllint

import (
	"regexp"
	"strconv"
	"strings"
)

// mdLine is one line of a SKILL.md's body.
type mdLine struct {
	n      int    // the file's line number
	text   string // the line, without its line ending
	indent int    // its leading columns, a tab reaching the next multiple of 4
	code   bool   // inside a fenced code block, its fence lines included
	open   bool   // the line opens a fenced code block
}

func (l mdLine) blank() bool { return strings.TrimSpace(l.text) == "" }

// bodyMDLines splits a body into lines and marks its fenced code blocks.
// A fence opens at any indentation, so that one inside a list item is
// seen, and closes on a run of the same character at least as long with
// nothing after it.
func bodyMDLines(body []byte, firstLine int) []mdLine {
	raw := strings.Split(string(body), "\n")
	if len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	out := make([]mdLine, 0, len(raw))
	fence := ""
	for i, r := range raw {
		text := strings.TrimRight(r, "\r")
		l := mdLine{n: firstLine + i, text: text, indent: indentOf(text)}
		trimmed := strings.TrimLeft(text, " \t")
		run := fenceRun(trimmed)
		switch {
		case fence == "" && run != "":
			fence = run
			l.code, l.open = true, true
		case fence != "":
			l.code = true
			if run != "" && run[0] == fence[0] && len(run) >= len(fence) && strings.TrimSpace(trimmed[len(run):]) == "" {
				fence = ""
			}
		}
		out = append(out, l)
	}
	return out
}

func indentOf(s string) int {
	col := 0
	for _, r := range s {
		switch r {
		case ' ':
			col++
		case '\t':
			col += 4 - col%4
		default:
			return col
		}
	}
	return col
}

// listItem is a list item's marker parsed from its first line.
type listItem struct {
	number  int    // an ordered item's number
	delim   byte   // '.' or ')' for an ordered item, the bullet for a bullet item
	content string // the item's first line, after its marker
	col     int    // the column its content starts at
}

var (
	orderedMarker = regexp.MustCompile(`^(\d{1,9})([.)])([ \t]+|$)`)
	bulletMarker  = regexp.MustCompile(`^([-*+])([ \t]+|$)`)
	atxHeading    = regexp.MustCompile(`^(#{1,6})(?:[ \t]+(.*))?$`)
)

// orderedItem parses a line opening a numbered list item: at most three
// columns of indentation, one to nine digits, `.` or `)`, then a space or
// the line's end.
func orderedItem(l mdLine) (listItem, bool) {
	if l.code || l.indent > 3 {
		return listItem{}, false
	}
	rest := strings.TrimLeft(l.text, " \t")
	m := orderedMarker.FindStringSubmatch(rest)
	if m == nil {
		return listItem{}, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return listItem{}, false
	}
	return newListItem(l.indent, len(m[1])+1, len(m[3]), rest[len(m[0]):], n, m[2][0]), true
}

// bulletItem parses a line opening a bullet list item; a thematic break
// is not one.
func bulletItem(l mdLine) (listItem, bool) {
	if l.code || l.indent > 3 || thematicBreak(l.text) {
		return listItem{}, false
	}
	rest := strings.TrimLeft(l.text, " \t")
	m := bulletMarker.FindStringSubmatch(rest)
	if m == nil {
		return listItem{}, false
	}
	return newListItem(l.indent, 1, len(m[2]), rest[len(m[0]):], 0, m[1][0]), true
}

func newListItem(indent, width, spaces int, content string, n int, delim byte) listItem {
	col := indent + width + spaces
	if content == "" || spaces > 4 {
		col = indent + width + 1
	}
	return listItem{number: n, delim: delim, content: strings.TrimSpace(content), col: col}
}

// thematicBreak reports a line of three or more `-`, `*` or `_`, alone or
// separated by spaces.
func thematicBreak(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || !strings.ContainsRune("-*_", rune(t[0])) {
		return false
	}
	n := 0
	for _, r := range t {
		switch {
		case r == rune(t[0]):
			n++
		case r != ' ' && r != '\t':
			return false
		}
	}
	return n >= 3
}

// heading parses an ATX heading (`#` to `######`, then a space or the
// line's end) and returns its level and its title, its closing `#`s
// dropped.
func heading(l mdLine) (int, string, bool) {
	if l.code || l.indent > 3 {
		return 0, "", false
	}
	m := atxHeading.FindStringSubmatch(strings.TrimLeft(l.text, " \t"))
	if m == nil {
		return 0, "", false
	}
	title := strings.TrimRight(m[2], " \t")
	if t := strings.TrimRight(title, "#"); t == "" || strings.HasSuffix(t, " ") || strings.HasSuffix(t, "\t") {
		title = strings.TrimRight(t, " \t")
	}
	return len(m[1]), title, true
}

// startsBlock reports a line that opens a block of its own, and so ends a
// paragraph rather than continuing it lazily.
func startsBlock(l mdLine) bool {
	if _, _, ok := heading(l); ok {
		return true
	}
	if _, ok := bulletItem(l); ok {
		return true
	}
	if _, ok := orderedItem(l); ok {
		return true
	}
	t := strings.TrimLeft(l.text, " \t")
	return l.open || strings.HasPrefix(t, ">") || thematicBreak(t)
}

// step is one step of a procedure: its marker's line, then every line of
// its content, the first being the text after its marker.
type step struct {
	number int
	lines  []mdLine
}

func (s step) line() int { return s.lines[0].n }

// procedure is a numbered list of at least two steps (§46.3).
type procedure struct {
	delim byte // '.' or ')'
	steps []step
}

func (p procedure) line() int { return p.steps[0].line() }

// findProcedures returns every numbered list of at least two steps in the
// body, in order. A list is read as CommonMark reads it, with one
// difference that keeps a procedure whole as a person reads it: when a
// line that is not indented under a step ends the list (a paragraph or a
// fenced block written flush left), and a later item continues its
// numbering with the same delimiter before any heading, the list resumes,
// and what came between joins the step before it. An item numbered other
// than 1 does not open a list in the middle of a paragraph, and a
// numbered list nested inside a step is part of that step.
func findProcedures(lines []mdLine) []procedure {
	var (
		out       []procedure
		cur       *procedure
		col       int  // the current step's content column
		inStep    bool // the open fenced block belongs to the current step
		suspended bool // a flush-left line ended the list, which may resume
		held      []mdLine
		prevBlank = true
		prevText  bool // the previous line is a paragraph's
	)
	last := func() *step { return &cur.steps[len(cur.steps)-1] }
	end := func() {
		if cur != nil && len(cur.steps) >= 2 {
			out = append(out, *cur)
		}
		cur, suspended, held = nil, false, nil
	}
	seen := func(l mdLine) {
		prevBlank, prevText = l.blank(), !l.blank() && !startsBlock(l)
	}
	for _, l := range lines {
		if l.code && !l.open {
			switch {
			case suspended:
				held = append(held, l)
			case cur != nil && inStep:
				last().lines = append(last().lines, l)
			}
			continue
		}
		if item, ok := orderedItem(l); ok && (cur == nil || suspended || l.indent < col) {
			first := mdLine{n: l.n, text: item.content}
			switch {
			case cur != nil && item.delim == cur.delim && (!suspended || item.number == last().number+1):
				if suspended {
					last().lines = append(last().lines, held...)
				}
				suspended, held = false, nil
				cur.steps = append(cur.steps, step{number: item.number, lines: []mdLine{first}})
				col, prevBlank, prevText = item.col, false, true
				continue
			case cur == nil && prevText && item.number != 1:
				// The text of the paragraph it follows, which goes on.
				prevBlank = false
				continue
			default:
				end()
				cur = &procedure{delim: item.delim, steps: []step{{number: item.number, lines: []mdLine{first}}}}
				col, prevBlank, prevText = item.col, false, true
				continue
			}
		}
		if suspended {
			if _, _, ok := heading(l); ok {
				end()
				seen(l)
				continue
			}
			held = append(held, l)
			seen(l)
			continue
		}
		if cur != nil {
			switch {
			case l.blank():
				last().lines = append(last().lines, l)
				seen(l)
				continue
			case l.indent >= col || !prevBlank && !startsBlock(l):
				inStep = l.open
				last().lines = append(last().lines, l)
				seen(l)
				continue
			}
			if _, _, ok := heading(l); ok {
				end()
			} else {
				suspended, held = true, []mdLine{l}
			}
		}
		seen(l)
	}
	end()
	return out
}

// recoveryEntry is one failure a recovery section maps to a fix.
type recoveryEntry struct {
	line int
	fix  []mdLine
}

// recoverySection is a heading titled "Error recovery" or
// "Troubleshooting" and the entries it holds, up to the next heading of
// its level or above.
type recoverySection struct {
	line    int
	title   string
	entries []recoveryEntry
}

// recoveryTitles are the titles of a recovery section's heading, compared
// without regard to case.
var recoveryTitles = []string{"Error recovery", "Troubleshooting"}

func isRecoveryTitle(title string) bool {
	for _, t := range recoveryTitles {
		if strings.EqualFold(strings.TrimSpace(title), t) {
			return true
		}
	}
	return false
}

func findRecoverySections(lines []mdLine) []recoverySection {
	var out []recoverySection
	for i := 0; i < len(lines); i++ {
		level, title, ok := heading(lines[i])
		if !ok || !isRecoveryTitle(title) {
			continue
		}
		j := i + 1
		for ; j < len(lines); j++ {
			if lv, _, ok := heading(lines[j]); ok && lv <= level {
				break
			}
		}
		out = append(out, recoverySection{line: lines[i].n, title: title, entries: recoveryEntries(lines[i+1 : j])})
		i = j - 1
	}
	return out
}

// recoveryEntries returns the entries of a recovery section: each data row
// of a table whose first two header cells are Failure and Fix, its fix the
// second cell; and each bullet item opening `**failure**:` or
// `**failure:**`, its fix running from the colon to the next bullet item
// at its indentation or less.
func recoveryEntries(lines []mdLine) []recoveryEntry {
	var out []recoveryEntry
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if l.code {
			continue
		}
		if cells, ok := tableCells(l.text); ok && isFailureFixHeader(cells) && i+1 < len(lines) && isDelimiterRow(lines[i+1]) {
			i += 2
			for ; i < len(lines); i++ {
				row, ok := tableCells(lines[i].text)
				if !ok || lines[i].code {
					break
				}
				fix := ""
				if len(row) > 1 {
					fix = row[1]
				}
				out = append(out, recoveryEntry{line: lines[i].n, fix: []mdLine{{n: lines[i].n, text: fix}}})
			}
			i--
			continue
		}
		item, ok := bulletItem(l)
		if !ok {
			continue
		}
		fix, ok := failureFix(item.content)
		if !ok {
			continue
		}
		e := recoveryEntry{line: l.n, fix: []mdLine{{n: l.n, text: fix}}}
		for i+1 < len(lines) {
			next := lines[i+1]
			if _, ok := bulletItem(next); ok && next.indent <= l.indent {
				break
			}
			if cells, ok := tableCells(next.text); ok && !next.code && isFailureFixHeader(cells) {
				break
			}
			e.fix = append(e.fix, next)
			i++
		}
		out = append(out, e)
	}
	return out
}

var failureFixPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^(?:\*\*|__)(.+?)(?:\*\*|__)[ \t]*:[ \t]*(.*)$`),
	regexp.MustCompile(`^(?:\*\*|__)(.+?):(?:\*\*|__)[ \t]*(.*)$`),
}

// failureFix returns the fix of a bullet item written `**failure**: fix`
// or `**failure:** fix`.
func failureFix(content string) (string, bool) {
	for _, p := range failureFixPatterns {
		if m := p.FindStringSubmatch(content); m != nil && strings.TrimSpace(m[1]) != "" {
			return m[2], true
		}
	}
	return "", false
}

// tableCells splits a table row into its trimmed cells, an escaped `\|`
// staying inside its cell; a line holding no `|` is not a row.
func tableCells(s string) ([]string, bool) {
	t := strings.TrimSpace(s)
	if !strings.Contains(t, "|") {
		return nil, false
	}
	t = strings.TrimPrefix(t, "|")
	if strings.HasSuffix(t, "|") && !strings.HasSuffix(t, `\|`) {
		t = t[:len(t)-1]
	}
	var cells []string
	var b strings.Builder
	for i := 0; i < len(t); i++ {
		switch {
		case t[i] == '\\' && i+1 < len(t) && t[i+1] == '|':
			b.WriteString(`\|`)
			i++
		case t[i] == '|':
			cells = append(cells, strings.TrimSpace(b.String()))
			b.Reset()
		default:
			b.WriteByte(t[i])
		}
	}
	return append(cells, strings.TrimSpace(b.String())), true
}

func isFailureFixHeader(cells []string) bool {
	plain := func(s string) string { return strings.ToLower(strings.Trim(s, "*_ \t")) }
	return len(cells) >= 2 && plain(cells[0]) == "failure" && plain(cells[1]) == "fix"
}

var delimiterCell = regexp.MustCompile(`^:?-+:?$`)

func isDelimiterRow(l mdLine) bool {
	cells, ok := tableCells(l.text)
	if !ok || l.code {
		return false
	}
	for _, c := range cells {
		if !delimiterCell.MatchString(c) {
			return false
		}
	}
	return true
}

// hasCommand reports whether lines name a command: a fenced block, or a
// code span on one line.
func hasCommand(lines []mdLine) bool {
	for _, l := range lines {
		if l.code || blankCodeSpans(l.text) != l.text {
			return true
		}
	}
	return false
}

// hasCheck reports whether a step holds a line starting `Check:`, after
// its indentation, one bullet marker and a bold or italic opening, with
// the check itself after it.
func hasCheck(lines []mdLine) bool {
	for _, l := range lines {
		if l.code {
			continue
		}
		t := strings.TrimLeft(l.text, " \t")
		if item, ok := bulletItem(mdLine{text: t}); ok {
			t = item.content
		}
		rest, ok := strings.CutPrefix(strings.TrimLeft(t, "*_"), "Check:")
		if ok && strings.Trim(rest, "*_ \t") != "" {
			return true
		}
	}
	return false
}

// vaguePhrases are the fixes §46.3 calls vague, with the close variants
// this package also counts: "try again", "re-run it" and "check the logs".
// A fix is compared after normalisation: lower case, every character other
// than a letter or a digit read as a space, so "Re-run it." reads "re run
// it". A phrase matches whole words anywhere in the fix.
var vaguePhrases = []string{
	"try again", "try it again", "try once more", "retry",
	"re run", "rerun", "run it again", "run again", "run the command again",
	"check the logs", "check the log", "check logs", "check log",
	"look at the logs", "look at the log", "read the logs", "read the log",
	"inspect the logs", "see the logs", "consult the logs",
}

// vaguePhrase returns the first vague phrase a fix holds, or "".
func vaguePhrase(fix []mdLine) string {
	var b strings.Builder
	b.WriteByte(' ')
	for _, l := range fix {
		for _, r := range strings.ToLower(l.text) {
			if 'a' <= r && r <= 'z' || '0' <= r && r <= '9' || r > 0x7f {
				b.WriteRune(r)
			} else {
				b.WriteByte(' ')
			}
		}
		b.WriteByte(' ')
	}
	text := " " + strings.Join(strings.Fields(b.String()), " ") + " "
	for _, p := range vaguePhrases {
		if strings.Contains(text, " "+p+" ") {
			return p
		}
	}
	return ""
}

func emptyFix(fix []mdLine) bool {
	for _, l := range fix {
		if strings.Trim(l.text, "*_ \t") != "" {
			return false
		}
	}
	return true
}

// lintProcedures applies the procedure rules (§46.3) to a body. A body
// holding no procedure is exempt from every one of them.
func (s *skill) lintProcedures(doc document) []Finding {
	lines := bodyMDLines(doc.body, doc.bodyLine)
	procs := findProcedures(lines)
	if len(procs) == 0 {
		return nil
	}
	var out []Finding
	add := func(rule string, line int, format string, args ...any) {
		out = append(out, s.finding(rule, s.skillMD, line, format, args...))
	}
	for _, p := range procs {
		for i, st := range p.steps {
			if !hasCheck(st.lines) {
				add(RuleProcedureCheck, st.line(), "step %d of the procedure starting on line %d holds no line starting \"Check:\": say on one how to check the step before the next", i+1, p.line())
			}
			if !hasCommand(st.lines) {
				add(RuleProcedureCommand, st.line(), "step %d of the procedure starting on line %d names no command, in a code span or a fenced block; a step that decides rather than acts may name none", i+1, p.line())
			}
		}
	}
	sections := findRecoverySections(lines)
	if len(sections) == 0 {
		add(RuleProcedureRecovery, procs[0].line(), "the skill holds a procedure, starting on this line, but no recovery section: add a heading titled \"Error recovery\" or \"Troubleshooting\" holding a \"Failure | Fix\" table or a list of \"- **failure**: fix\"")
	}
	for _, sec := range sections {
		if len(sec.entries) == 0 {
			add(RuleProcedureRecovery, sec.line, "the recovery section %q maps no failure to a fix: hold a \"Failure | Fix\" table or a list of \"- **failure**: fix\"", sec.title)
		}
		for _, e := range sec.entries {
			if hasCommand(e.fix) {
				continue
			}
			switch phrase := vaguePhrase(e.fix); {
			case emptyFix(e.fix):
				add(RuleProcedureVagueFix, e.line, "the failure on this line is mapped to no fix")
			case phrase != "":
				add(RuleProcedureVagueFix, e.line, "the fix on this line says %q and names no command: name the command that fixes the failure, in a code span or a fenced block", phrase)
			}
		}
	}
	return out
}
