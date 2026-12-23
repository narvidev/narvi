package modelrouter_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// TestDefaultInstruction pins what §50.4 says the default instruction
// carries: the rule, then every level on a line of its own, in order; and
// that a version holding it, unchanged, may be saved.
func TestDefaultInstruction(t *testing.T) {
	lines := strings.Split(modelrouter.DefaultInstruction, "\n")
	if want := "Rate how hard the requested work is, not how many tool calls it might take."; lines[0] != want {
		t.Errorf("first line = %q, want %q", lines[0], want)
	}
	levels := modelrouter.Levels()
	if len(lines) != 1+len(levels) {
		t.Fatalf("%d lines, want the rule and one per level (%d)", len(lines), 1+len(levels))
	}
	for i, l := range levels {
		if !strings.HasPrefix(lines[i+1], string(l)+": ") {
			t.Errorf("line %d = %q, want level %s", i+1, lines[i+1], l)
		}
	}
	p := validParameters()
	p.Rater.Instruction = modelrouter.DefaultInstruction
	if err := modelrouter.ValidateParameters(p, validFacts(), raterProviders); err != nil {
		t.Errorf("a version holding the default instruction is refused: %v", err)
	}
}
