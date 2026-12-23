package reviewpost

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCutText(t *testing.T) {
	const word = "word "
	long := strings.Repeat(word, 20) // 100 bytes
	mark := func(n int) string { return fmt.Sprintf("\n\n_(cut here, %d more characters not shown)_", n) }
	tests := []struct {
		name     string
		in       string
		limit    int
		rendered func(string) string
		want     string
		wantCut  bool
	}{
		{"exactly the limit", long, 100, nil, long, false},
		{"one byte over", long + "x", 100, nil, strings.Repeat(word, 19) + "word" + mark(2), true},
		{"ends on a whole word", "some words " + long, 23, nil, "some words word word" + mark(91), true},
		{"no space close by", strings.Repeat("x", 200), 100, nil, strings.Repeat("x", 100) + mark(100), true},
		{"an escaped character counts as it renders", strings.Repeat("<", 30), 100, nil, strings.Repeat("<", 25) + mark(5), true},
		{"never inside a character, and counted in characters", strings.Repeat("é", 60), 101, nil, strings.Repeat("é", 50) + mark(10), true},
		{"one character missing", strings.Repeat("x", 101), 100, nil, strings.Repeat("x", 100) + "\n\n_(cut here, 1 more character not shown)_", true},
		{"inside a code block", "a\n```go\n" + strings.Repeat("x", 150), 108, nil, "a\n```go\n" + strings.Repeat("x", 100) + "\n```" + mark(50), true},
		{"right after a code block", "a\n```go\nx\n```\n\n" + strings.Repeat("y", 100), 30, nil, "a\n```go\nx\n```" + mark(102), true},
		{"after a code block opened on its item's line", "- ```go\n  x\n  ```\n\n" + strings.Repeat("y", 100), 30, nil, "- ```go\n  x\n  ```" + mark(102), true},
		{"inside a code block of an item, which the mark ends", "- ```go\n  " + strings.Repeat("x", 150), 110, nil, "- ```go\n  " + strings.Repeat("x", 100) + mark(50), true},
		{"after a label, a first line of backticks is no block", "```" + strings.Repeat("x", 100), 53, after("- **Stack risks**: "), "```" + strings.Repeat("x", 50) + mark(50), true},
		{"after a label, a block at the start of its line is no longer the item's", "a\n```go\n" + strings.Repeat("x", 150), 108, after("- **Stack risks**: "), "a\n```go\n" + strings.Repeat("x", 100) + "\n```" + mark(50), true},
		{"an item whose marker is escaped holds no block", "- a\n  ```go\n" + strings.Repeat("x", 150), 112, escapeListItemOpeners, "- a\n  ```go\n" + strings.Repeat("x", 100) + "\n```" + mark(50), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, wasCut := cutText(tt.in, tt.limit, tt.rendered)
			if got != tt.want || wasCut != tt.wantCut {
				t.Errorf("cutText() = %q, %v, want %q, %v", got, wasCut, tt.want, tt.wantCut)
			}
			if !utf8.ValidString(got) {
				t.Errorf("cutText() = %q is not valid UTF-8", got)
			}
		})
	}
}

// TestOpenCodeFence holds each text against how CommonMark reads it: a
// fence is wanted when a heading written after the text would be code.
func TestOpenCodeFence(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"no fence", "a\nb", ""},
		{"open", "a\n```go\nx", "```"},
		{"open on the first line", "```\nx", "```"},
		{"closed", "```\nx\n```", ""},
		{"closed by a longer fence", "```\nx\n`````  ", ""},
		{"a shorter fence closes nothing", "````\nx\n```", "````"},
		{"a fence with text after it closes nothing", "```\nx\n``` y", "```"},
		{"closed, then opened again", "```\nx\n```\n~~~\ny", "~~~"},
		{"tildes do not close backticks", "```\nx\n~~~", "```"},
		{"a tilde fence may have backticks after it", "~~~ `a`\nx", "~~~"},
		{"a code span of three backticks is no fence", "```x``` and more", ""},
		{"two backticks are no fence", "``\nx", ""},
		{"three spaces are still a fence", "   ```\nx", "```"},
		{"four are not", "    ```\nx", ""},
		{"nor is a closing one", "```\nx\n    ```", "```"},
		{"a tab counts as four spaces", "```\nx\n\t```", "```"},
		{"CRLF line ends", "a\r\n```\r\nx\r\n```\r\n", ""},
		{"CR line ends", "a\r```\rx", "```"},

		{"a block inside an item ends with it", "- item\n  ```\n  x", ""},
		{"opened on the item's line", "- ```go\n  x", ""},
		{"opened there and closed", "- ```go\n  x\n  ```", ""},
		{"closed there, then one opened after the item", "- ```go\n  x\n  ```\n\n```\ny", "```"},
		{"a fence at the start of the line leaves the item", "- ```go\n  x\n```", "```"},
		{"a tab after the marker", "-\t```\n\tx\n\n```", "```"},
		{"in a numbered item", "1. a\n   ```\n   x\n   ```\nb", ""},
		{"not indented enough for its item", "10. a\n   ```\n   x", "```"},
		{"in an item of an item", "- a\n  - ```\n    x\n    ```\n  b\n  ```\n  y", ""},
		{"a paragraph's next line stays in the item", "- a\nb\n  ```\n  x", ""},
		{"but not after a blank line", "- a\n\nb\n  ```\n  x", "```"},
		{"nor after a heading", "- # a\nb\n  ```\n  x", "```"},
		{"nor after an underlined one", "- a\n  ===\nb\n  ```\n  x", "```"},
		{"nor after a code block", "- ```\n  x\n  ```\nb\n  ```\n  y", "```"},
		{"a thematic break ends the item", "- a\n***\n  ```\n  x", "```"},
		{"a line far to the right goes on with the paragraph", "- - a\n     ```\n  ```\n  x", ""},
		{"an empty item holds what is indented below it", "-\n  ```\n  x", ""},
		{"unless a blank line follows it", "-\n\n  ```\n  x", "```"},
		{"but not one indented as its content", "-\n  \n  ```\n  x", ""},
		{"nor one in an item of an item", "- -\n    \n    ```\n    x", ""},
		{"until one is not", "-\n  \n\n  ```\n  x", "```"},
		{"no empty item right after a paragraph", "a\n*\n  ```\n  x", "```"},
		{"nor one numbered from 2", "a\n2. b\n   ```\n   x", "```"},
		{"but one numbered from 1", "a\n1. b\n   ```\n   x", ""},
		{"and any number after an item", "- a\n2. b\n   ```\n   x", ""},
		{"code indented in an item", "-     ```\n  x", ""},
		{"a marker needs a space", "-a\n  ```\n  x", "```"},
		{"content below an empty marker keeps its item past a blank line", "-\n  a\n\n  ```\n  x", ""},
		{"spaces after an empty marker count for one", "-   \n  ```\n  x", ""},
		{"code on the item's line starts it one space after the marker", "-     a\n  ```\n  x", ""},
		{"a code block in an item ends its paragraph", "- a\n  ```\n  x\n  ```\nb\n  ```\n  y", "```"},
		{"a fence too far right goes on with the item's paragraph", "100. a\n    ```\nb\n2. c\n   ```\n   x", ""},
		{"a tab indents into an item", "- a\n\t```\n\tx\nb\n  ```\n  y", "```"},
		{"a tab goes to the next fourth column", "-\ta\n    ```\n    x\nb\n2. c\n   ```\n   y", "```"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := openCodeFence(tt.in, 0); got != tt.want {
				t.Errorf("openCodeFence(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestCloseCodeBlock covers what the next line's indentation changes: a
// block open in a list item is closed, at the item's own indentation, when
// that line goes on with the item.
func TestCloseCodeBlock(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		rendered func(string) string
		indent   int
		want     string // what is added
	}{
		{"nothing open", "a\n```\nx\n```", nil, 2, ""},
		{"outside any item", "a\n```\nx", nil, 2, "\n```"},
		{"in an item the next line ends", "- a\n  ```\n  x", nil, 1, ""},
		{"in an item it goes on with", "- a\n  ```\n  x", nil, 2, "\n  ```"},
		{"in an item of that item, which it ends", "- a\n  - ```\n    x", nil, 2, ""},
		{"in an item of that item, with more indentation", "- a\n  - ```\n    x", nil, 4, "\n    ```"},
		{"in an item of that item, empty but for a line of spaces", "- -\n    \n    ```\n    x", nil, 2, ""},
		{"in an item indented further", "1. a\n   ```\n   x", nil, 2, ""},
		{"in an item the text opens after a label's", "a\n\n- b\n  ~~~~\n  x", after("- **Decision**: "), 2, "\n  ~~~~"},
		{"closed in the item", "- a\n  ```\n  x\n  ```", nil, 2, ""},
		{"closed on its own, open after a label", "```go\nx\n```", after("- **Decision**: "), 2, "\n```"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := closeCodeBlock(tt.in, tt.rendered, tt.indent); got != tt.in+tt.want {
				t.Errorf("closeCodeBlock(%q, %d) = %q, want %q added", tt.in, tt.indent, got, tt.want)
			}
		})
	}
}

// TestMarkdownBlock_ItemDepth proves a line of list markers alone opens a
// bounded number of items, and that a code block after them is still seen.
func TestMarkdownBlock_ItemDepth(t *testing.T) {
	line := strings.Repeat("+ * ", maxItemDepth) + "a"
	var top markdownBlock
	top.next(line)
	depth := 0
	for b := top.item; b != nil; b = b.item {
		depth++
	}
	if depth != maxItemDepth {
		t.Errorf("%d items open, want %d", depth, maxItemDepth)
	}
	if got := openCodeFence(line+"\n```\nx", 0); got != "```" {
		t.Errorf("openCodeFence() = %q after the items, want the block's fence", got)
	}
}

// TestCutText_AnywhereInCodeBlocks cuts texts made of paragraphs, code
// blocks and lists holding code blocks, at every length, and proves the
// block is closed exactly when the cut falls inside one that is not a
// list's, and that the mark always has a paragraph of its own. Whole, such a
// text leaves no block open, and nothing is added to it. Where a cut falls
// is known from how the text was built, never read back from it.
func TestCutText_AnywhereInCodeBlocks(t *testing.T) {
	r := rand.New(rand.NewPCG(595, 1))
	codeLines := []string{"x := 1", "- item", "`", "", "# note", "1. ~ `q`"}
	code := func(indent string) string {
		var b strings.Builder
		for range 1 + r.IntN(3) {
			b.WriteString(indent + codeLines[r.IntN(len(codeLines))] + "\n")
		}
		return b.String()
	}
	closed, inside := 0, 0
	for range 150 {
		// openFrom and openTo bound the lengths of a text cut inside each
		// top-level block: from its three first backticks to its last
		// line, short of its end.
		type block struct {
			openFrom, openTo int
			fence            string
		}
		var s string
		var blocks []block
		for range 2 + r.IntN(4) {
			if s != "" {
				s += "\n\n"
			}
			fence := []string{"```", "````", "~~~"}[r.IntN(3)]
			switch r.IntN(6) {
			case 0, 1:
				s += strings.Repeat("some words ", 1+r.IntN(5)) + "Supercalifragilistic.Expialidocious"
			case 2, 3:
				from := len(s) + 3
				s += fence + "go\n" + code("") + fence
				blocks = append(blocks, block{from, len(s) - 1, fence})
			case 4:
				s += "- " + fence + "go\n" + code("  ") + "  " + fence
			default:
				s += "1. item\nlazy words\n   " + fence + "\n" + code("   ") + "   " + fence + "\n2. next"
			}
		}
		for _, indent := range []int{0, 2} {
			if got := closeCodeBlock(s, nil, indent); got != s {
				t.Fatalf("closeCodeBlock(%q, %d) = %q, want it unchanged", s, indent, got)
			}
		}
		for limit := 1; limit < len(s); limit++ {
			got, wasCut := cutText(s, limit, nil)
			if !wasCut {
				t.Fatalf("cutText(%q, %d) left it whole", s, limit)
			}
			body, _, found := strings.Cut(got, "\n\n_(cut here, ")
			if !found {
				t.Fatalf("cutText(%q, %d) = %q: the mark has no paragraph of its own", s, limit, got)
			}
			want := ""
			for _, b := range blocks {
				kept := len(body)
				if !strings.HasPrefix(s, body) {
					kept = strings.LastIndex(body, "\n")
				}
				if kept >= b.openFrom && kept <= b.openTo {
					want = s[b.openFrom-3 : b.openFrom-3+len(b.fence)]
					if kept < b.openFrom-3+len(want) {
						want = want[:kept-(b.openFrom-3)]
					}
				}
			}
			switch {
			case want == "" && !strings.HasPrefix(s, body):
				t.Fatalf("cutText(%q, %d) = %q: closes a block that is not open", s, limit, got)
			case want != "" && (strings.HasPrefix(s, body) || !strings.HasSuffix(body, "\n"+want)):
				t.Fatalf("cutText(%q, %d) = %q: leaves the block %s open", s, limit, got, want)
			case want == "":
				closed++
			default:
				inside++
			}
		}
	}
	if closed < 1000 || inside < 1000 {
		t.Fatalf("%d cuts outside a block and %d inside: the texts no longer cover both", closed, inside)
	}
}
