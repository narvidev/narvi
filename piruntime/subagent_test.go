package piruntime

import (
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestSubAgentTools: a sub-agent's list is its type's intersected with its
// turn's mode, in the mode's order: never wider than the mode (plan mode
// holds no edit or write, whatever the type), never narvi_task (flat), and
// always one Args accepts for that mode; an unknown type or mode holds
// nothing.
func TestSubAgentTools(t *testing.T) {
	tests := []struct {
		typ  SubAgentType
		mode Mode
		want []string
		ok   bool
	}{
		{SubAgentGeneral, ModeBuild, []string{"read", "bash", "edit", "write", "grep", "find", "ls"}, true},
		{SubAgentGeneral, ModeSentinelFix, []string{"read", "bash", "edit", "write", "grep", "find", "ls"}, true},
		{SubAgentGeneral, ModePlan, []string{"read", "bash", "grep", "find", "ls"}, true},
		{SubAgentExplore, ModeBuild, []string{"read", "grep", "find", "ls"}, true},
		{SubAgentExplore, ModeSentinelFix, []string{"read", "grep", "find", "ls"}, true},
		{SubAgentExplore, ModePlan, []string{"read", "grep", "find", "ls"}, true},
		{"review", ModeBuild, nil, false},
		{"", ModeBuild, nil, false},
		{SubAgentGeneral, "review", nil, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.typ)+"/"+string(tt.mode), func(t *testing.T) {
			got, ok := SubAgentTools(tt.typ, tt.mode)
			if ok != tt.ok || !slices.Equal(got, tt.want) {
				t.Fatalf("SubAgentTools(%q, %q) = %v, %v, want %v, %v", tt.typ, tt.mode, got, ok, tt.want, tt.ok)
			}
			if !ok {
				return
			}
			if slices.Contains(got, SubAgentTool) {
				t.Errorf("a sub-agent's list %v holds %s", got, SubAgentTool)
			}
			mode, _ := ToolsFor(tt.mode)
			for _, tool := range got {
				if !slices.Contains(mode, tool) {
					t.Errorf("%s is in the sub-agent's list but not in mode %s's %v", tool, tt.mode, mode)
				}
			}
			p := testProfile()
			p.Mode, p.Tools = tt.mode, got
			if _, err := Args(p); err != nil {
				t.Errorf("Args refuses the sub-agent's list: %v", err)
			}
			got[0] = "mutated"
			if again, _ := SubAgentTools(tt.typ, tt.mode); again[0] == "mutated" {
				t.Error("SubAgentTools returns its own slice")
			}
		})
	}
	for _, typ := range SubAgentTypes {
		if !typ.Valid() {
			t.Errorf("%s is not Valid", typ)
		}
	}
	if SubAgentType("general ").Valid() {
		t.Error("an unlisted type is Valid")
	}
}

// TestSubAgentBounds_Validate: the defaults are 4 at once and 16 per turn;
// bounds below one, or more at once than per turn, are refused.
func TestSubAgentBounds_Validate(t *testing.T) {
	if d := DefaultSubAgentBounds(); d != (SubAgentBounds{AtOnce: 4, PerTurn: 16}) {
		t.Errorf("DefaultSubAgentBounds() = %+v, want 4 at once, 16 per turn", d)
	}
	tests := []struct {
		name string
		b    SubAgentBounds
		ok   bool
	}{
		{"the default", DefaultSubAgentBounds(), true},
		{"one and one", SubAgentBounds{AtOnce: 1, PerTurn: 1}, true},
		{"no sub-agent at once", SubAgentBounds{AtOnce: 0, PerTurn: 16}, false},
		{"none per turn", SubAgentBounds{AtOnce: 4, PerTurn: 0}, false},
		{"negative", SubAgentBounds{AtOnce: -1, PerTurn: 16}, false},
		{"more at once than per turn", SubAgentBounds{AtOnce: 5, PerTurn: 4}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.b.Validate()
			if (err == nil) != tt.ok || (err != nil && !errors.Is(err, ErrInvalidSubAgentBounds)) {
				t.Fatalf("Validate(%+v) = %v, want ok %v", tt.b, err, tt.ok)
			}
		})
	}
}

// TestExtension_StatesTheSubAgentContract: the extension's narvi_task
// names the tool, the dialog title, the types and the bounds this package
// declares, so the two halves of the channel cannot drift.
func TestExtension_StatesTheSubAgentContract(t *testing.T) {
	src, err := fs.ReadFile(files, "extension/index.ts")
	if err != nil {
		t.Fatal(err)
	}
	constant := func(name string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^const ` + name + ` = (.+);$`).FindSubmatch(src)
		if m == nil {
			t.Fatalf("extension/index.ts declares no const %s", name)
		}
		return string(m[1])
	}
	for _, tt := range []struct{ name, want string }{
		{"SUBAGENT_TOOL", strconv.Quote(SubAgentTool)},
		{"SUBAGENT_DIALOG", strconv.Quote(SubAgentDialogTitle)},
		{"SUBAGENT_TYPES: readonly string[]", `["general", "explore"]`},
		{"MAX_DESCRIPTION", strconv.Itoa(MaxSubAgentDescription)},
		{"MAX_PROMPT", strconv.Itoa(MaxSubAgentPrompt)},
	} {
		if got := constant(regexp.QuoteMeta(tt.name)); got != tt.want {
			t.Errorf("extension/index.ts: const %s = %s, want %s", tt.name, got, tt.want)
		}
	}
	var types []string
	for _, typ := range SubAgentTypes {
		types = append(types, strconv.Quote(string(typ)))
	}
	if got := `[` + strings.Join(types, ", ") + `]`; got != `["general", "explore"]` {
		t.Errorf("SubAgentTypes = %s, which the extension's list above no longer states", got)
	}
}
