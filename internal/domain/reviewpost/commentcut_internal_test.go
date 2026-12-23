package reviewpost

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCutText(t *testing.T) {
	const word = "word "
	long := strings.Repeat(word, 20) // 100 bytes
	tests := []struct {
		name       string
		in         string
		limit      int
		afterLabel bool
		want       string
		wantCut    bool
	}{
		{"exactly the limit", long, 100, false, long, false},
		{"one byte over", long + "x", 100, false, strings.Repeat(word, 19) + "word _(cut here, 2 more characters not shown)_", true},
		{"ends on a whole word", "some words " + long, 23, false, "some words word word _(cut here, 91 more characters not shown)_", true},
		{"no space close by", strings.Repeat("x", 200), 100, false, strings.Repeat("x", 100) + " _(cut here, 100 more characters not shown)_", true},
		{"an escaped character counts as it renders", strings.Repeat("<", 30), 100, false, strings.Repeat("<", 25) + " _(cut here, 5 more characters not shown)_", true},
		{"never inside a character, and counted in characters", strings.Repeat("é", 60), 101, false, strings.Repeat("é", 50) + " _(cut here, 10 more characters not shown)_", true},
		{"one character missing", strings.Repeat("x", 101), 100, false, strings.Repeat("x", 100) + " _(cut here, 1 more character not shown)_", true},
		{"inside a code block", "a\n```go\n" + strings.Repeat("x", 150), 108, false, "a\n```go\n" + strings.Repeat("x", 100) + "\n```\n_(cut here, 50 more characters not shown)_", true},
		{"after a label, a first line of backticks is no block", "```" + strings.Repeat("x", 100), 53, true, "```" + strings.Repeat("x", 50) + " _(cut here, 50 more characters not shown)_", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, wasCut := cutText(tt.in, tt.limit, tt.afterLabel)
			if got != tt.want || wasCut != tt.wantCut {
				t.Errorf("cutText() = %q, %v, want %q, %v", got, wasCut, tt.want, tt.wantCut)
			}
			if !utf8.ValidString(got) {
				t.Errorf("cutText() = %q is not valid UTF-8", got)
			}
		})
	}
}

func TestOpenCodeFence(t *testing.T) {
	tests := []struct {
		name       string
		in         string
		afterLabel bool
		want       string
	}{
		{"no fence", "a\nb", false, ""},
		{"open", "a\n```go\nx", false, "```"},
		{"open on the first line", "```\nx", false, "```"},
		{"the first line follows a label", "```\nx", true, ""},
		{"closed", "```\nx\n```", false, ""},
		{"closed by a longer fence", "```\nx\n`````  ", false, ""},
		{"a shorter fence closes nothing", "````\nx\n```", false, "````"},
		{"a fence with text after it closes nothing", "```\nx\n```go", false, "```"},
		{"closed, then opened again", "```\nx\n```\n~~~\ny", false, "~~~"},
		{"tildes do not close backticks", "```\nx\n~~~", false, "```"},
		{"a tilde fence may have backticks after it", "~~~ `a`\nx", false, "~~~"},
		{"a code span of three backticks is no fence", "```x``` and more", false, ""},
		{"two backticks are no fence", "``\nx", false, ""},
		{"the indentation is kept", "- item\n  ```\n  x", false, "  ```"},
		{"four spaces are no fence", "    ```\nx", false, ""},
		{"CRLF line ends", "a\r\n```\r\nx\r\n```\r\n", false, ""},
		{"CR line ends", "a\r```\rx", false, "```"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := openCodeFence(tt.in, tt.afterLabel); got != tt.want {
				t.Errorf("openCodeFence(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
