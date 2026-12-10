package piruntime

import (
	"errors"
	"fmt"
	"slices"
)

// SubAgentTool is the tool Narvi's extension registers for a turn to fan
// out to a sub-agent (technical plan §7.1, docs/DECISIONS.md). Only a
// primary process's allowlist names it: ToolsFor lists it in every mode,
// SubAgentTools never, so a sub-agent cannot start another (flat).
const SubAgentTool = "narvi_task"

// SubAgentDialogTitle is the title of the dialog narvi_task asks the
// sandbox agent through (ctx.ui.input over pi's RPC): its placeholder is
// the request, a JSON object; the answer's value is the outcome, another.
// Every other dialog is answered cancelled at once.
const SubAgentDialogTitle = "narvi.subagent.v1"

// The request's bounds, which the extension's parameter schema states as
// well and the sandbox agent checks again, the request being untrusted
// input: a command pi runs can write into pi's stdout.
const (
	// MaxSubAgentDescription is the most characters a sub-agent's
	// description, its label on the session timeline, may hold.
	MaxSubAgentDescription = 200
	// MaxSubAgentPrompt is the most bytes a sub-agent's prompt may hold.
	// Not specified; chosen as 64 KiB: a task description, never a file.
	MaxSubAgentPrompt = 64 << 10
)

// SubAgentType is what a sub-agent may do: a closed list, each type's
// tools intersected with its turn's mode (SubAgentTools).
type SubAgentType string

// The sub-agent types.
const (
	// SubAgentGeneral is the build tools without narvi_task: in plan mode,
	// plan's tools.
	SubAgentGeneral SubAgentType = "general"
	// SubAgentExplore reads and searches: read, grep, find and ls.
	SubAgentExplore SubAgentType = "explore"
)

// SubAgentTypes is every sub-agent type, in declaration order.
var SubAgentTypes = []SubAgentType{SubAgentGeneral, SubAgentExplore}

// Valid reports whether t is one of SubAgentTypes.
func (t SubAgentType) Valid() bool { return slices.Contains(SubAgentTypes, t) }

// subAgentTypeTools is each type's own list, before the turn's mode.
var subAgentTypeTools = map[SubAgentType][]string{
	SubAgentGeneral: {"read", "bash", "edit", "write", "grep", "find", "ls"},
	SubAgentExplore: {"read", "grep", "find", "ls"},
}

// SubAgentTools returns the allowlist of a sub-agent of type t in a turn
// of mode m, a fresh slice in the mode's order: the tools both the type
// and the mode allow, never narvi_task, so a sub-agent never widens its
// turn's mode and never starts another. ok is false for an unknown type
// or mode.
func SubAgentTools(t SubAgentType, m Mode) (tools []string, ok bool) {
	own, typeOK := subAgentTypeTools[t]
	modeTools, modeOK := ToolsFor(m)
	if !typeOK || !modeOK {
		return nil, false
	}
	for _, tool := range modeTools {
		if tool != SubAgentTool && slices.Contains(own, tool) {
			tools = append(tools, tool)
		}
	}
	return tools, true
}

// SubAgentBounds bounds one turn's sub-agents (docs/DECISIONS.md): at most
// AtOnce running at once, at most PerTurn started in one turn. A request
// past either is refused, and the turn goes on.
type SubAgentBounds struct {
	AtOnce  int
	PerTurn int
}

// DefaultSubAgentBounds is 4 at once, 16 per turn.
func DefaultSubAgentBounds() SubAgentBounds { return SubAgentBounds{AtOnce: 4, PerTurn: 16} }

// ErrInvalidSubAgentBounds is wrapped by every refusal of Validate.
var ErrInvalidSubAgentBounds = errors.New("piruntime: invalid sub-agent bounds")

// Validate refuses bounds below one, and more at once than per turn.
func (b SubAgentBounds) Validate() error {
	switch {
	case b.AtOnce < 1:
		return fmt.Errorf("%w: at once is %d, below 1", ErrInvalidSubAgentBounds, b.AtOnce)
	case b.PerTurn < 1:
		return fmt.Errorf("%w: per turn is %d, below 1", ErrInvalidSubAgentBounds, b.PerTurn)
	case b.AtOnce > b.PerTurn:
		return fmt.Errorf("%w: %d at once is more than the %d per turn", ErrInvalidSubAgentBounds, b.AtOnce, b.PerTurn)
	}
	return nil
}
