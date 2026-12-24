package influence

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// Placeholder stands in a replay where a unit was.
const Placeholder = "[removed for a measurement]"

// Removal is how a unit leaves a replay.
type Removal int

// The removals. RemoveByDeletion leaves nothing where the request allows it,
// in the system text; a tool's result keeps the placeholder, since the
// provider refuses a call without its result.
const (
	RemoveByPlaceholder Removal = iota
	RemoveByDeletion
)

// Arm is the request to replay for a mask of candidates (technical plan
// §52.5): the stored one less every thinking block, in the baseline as in
// every other arm, and less the units mask removes. Every value it does not
// change keeps its bytes. The same request, candidates, mask and removal give
// the same bytes.
func (r *Request) Arm(candidates []Candidate, mask Mask, removal Removal) ([]byte, error) {
	if mask.From < 0 || mask.To < mask.From || mask.To > len(candidates) {
		return nil, fmt.Errorf("influence: a mask of [%d, %d) over %d candidates", mask.From, mask.To, len(candidates))
	}
	e := newEdits()
	r.dropThinking(e)
	for _, c := range candidates[mask.From:mask.To] {
		for _, sp := range c.spans {
			if err := r.remove(e, r.spans[sp], removal); err != nil {
				return nil, err
			}
		}
	}
	out := e.write(r.body, r.tree)
	if !json.Valid(out) {
		return nil, errors.New("influence: the arm is not JSON: a span cuts a character in two")
	}
	return out, nil
}

// dropThinking leaves every thinking block out, and a message that held
// nothing else: the provider refuses an empty one.
func (r *Request) dropThinking(e *edits) {
	for _, m := range r.messages() {
		if m.role != "assistant" {
			continue
		}
		var thinking []*value
		for _, block := range m.blocks {
			switch block.member("type").text(r.body) {
			case "thinking", "redacted_thinking":
				thinking = append(thinking, block)
			}
		}
		if len(thinking) > 0 && len(thinking) == len(m.blocks) {
			e.drop(m.value)
			continue
		}
		for _, block := range thinking {
			e.drop(block)
		}
	}
}

// remove takes the bytes of sp out: a tool's result keeps its block and its
// call's id, a part of the system text is cut out of its string.
func (r *Request) remove(e *edits, sp decisiontrace.RequestSpan, removal Removal) error {
	start, end := int(sp.Start), int(sp.End)
	v := r.tree.find(start, end)
	switch {
	case v == nil:
	case v.start == start && v.end == end && v.member("type").text(r.body) == "tool_result":
		if content := v.member("content"); content != nil {
			e.cut(content, cut{content.start, content.end, `"` + Placeholder + `"`})
		}
		return nil
	case r.body[v.start] == '"' && v.start < start && end < v.end:
		with := `\n` + Placeholder
		if removal == RemoveByDeletion {
			with = ""
		}
		e.cut(v, cut{start, end, with})
		return nil
	}
	return fmt.Errorf("influence: a %s is neither a tool's result nor a part of the system text", sp.Kind)
}
