package influence

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// Request is a step's stored request with each unit of its manifest tied to
// the bytes that hold it. It is never changed once made.
type Request struct {
	body  []byte
	tree  *value
	spans []decisiontrace.RequestSpan
	units []Placed
}

// Placed is a unit of a step's request, with the step of its lane it entered
// at.
type Placed struct {
	Unit      decisiontrace.Unit
	EnteredAt int
	// spans index the request's: several for a system section cut in pieces,
	// and one several units share when a command read several files.
	spans []int
}

// UnplacedError says why a manifest's units could not be tied to a request's
// bytes. Nothing is then measured: a guess would remove one unit under
// another's name.
type UnplacedError struct {
	Reason string
}

// ReasonUnplaced is what a measure reads when Place refuses its step: nothing
// is sent.
const ReasonUnplaced Reason = "unplaced"

func (e *UnplacedError) Error() string { return "influence: units not placed: " + e.Reason }

func unplaced(format string, args ...any) error {
	return &UnplacedError{Reason: fmt.Sprintf(format, args...)}
}

// origin is what names a unit outside the request's messages: its kind and
// its origin.
type origin struct {
	kind decisiontrace.UnitKind
	name string
}

// inSystem reports whether a unit or a span lies in the request's system
// text or tool declarations. A section pi updates in the middle of a
// conversation is a message.
func inSystem(kind decisiontrace.UnitKind, name string) bool {
	switch kind {
	case decisiontrace.KindRuntimePrompt:
		return name != "update"
	case decisiontrace.KindNarviInstructions, decisiontrace.KindSkillListing, decisiontrace.KindToolDeclarations:
		return true
	}
	return false
}

// Place ties the units of a step to the bytes of its request (technical plan
// §52.5). The stored request labels each span with a kind and a reference,
// the manifest names each unit by its origin, and nothing says which is
// which: a file read is a `file` with a path in the one, a `tool_result` with
// a call's id in the other. The two are lists of the same things in the same
// order, so they are walked together, each call's id, and the paths its input
// names, checked on the way. Any difference is an *UnplacedError.
//
// body and spans are the stored request's; lane is the manifests of the
// step's lane up to that step, from any listing written in full before it;
// workspace is the directory the agent ran in, which its paths are relative
// to.
func Place(body []byte, spans []decisiontrace.RequestSpan, lane []decisiontrace.Delta, workspace string) (*Request, error) {
	tree, err := readTree(body)
	if err != nil {
		return nil, err
	}
	system, messages, entered, err := listing(lane)
	if err != nil {
		return nil, err
	}
	r := &Request{body: body, tree: tree, spans: spans}
	calls := r.calls()
	seen := map[origin]int{} // where each system unit is in r.units
	at := int64(0)
	for i, sp := range spans {
		if sp.Start < at || sp.End <= sp.Start || sp.End > int64(len(body)) {
			return nil, unplaced("span %d is out of order, empty or outside the request", i)
		}
		at = sp.End
		kind := decisiontrace.UnitKind(sp.Kind)
		if inSystem(kind, sp.Ref) {
			key := origin{kind, sp.Ref}
			if j, again := seen[key]; again {
				r.units[j].spans = append(r.units[j].spans, i)
				continue
			}
			u, ok := system[key]
			if !ok {
				return nil, unplaced("no unit for the %s %q", sp.Kind, sp.Ref)
			}
			seen[key] = len(r.units)
			r.units = append(r.units, Placed{Unit: u, EnteredAt: entered[u.Ordinal], spans: []int{i}})
			continue
		}
		n, err := held(sp, messages, calls, workspace)
		if err != nil {
			return nil, err
		}
		for _, u := range messages[:n] {
			r.units = append(r.units, Placed{Unit: u, EnteredAt: entered[u.Ordinal], spans: []int{i}})
		}
		messages = messages[n:]
	}
	if len(messages) > 0 || len(seen) != len(system) {
		return nil, unplaced("%d units of the messages and %d of the system text have no bytes", len(messages), len(system)-len(seen))
	}
	return r, nil
}

// listing is the last step's units: those of the system text by their
// origin, those of the messages in the request's order, and the step each
// ordinal entered at. A listing written in full is in the request's order,
// and a step after it only adds messages at the end; ordinals alone are not
// in that order once a conversation was compacted.
func listing(lane []decisiontrace.Delta) (system map[origin]decisiontrace.Unit, messages []decisiontrace.Unit, entered map[int]int, err error) {
	folded := decisiontrace.Fold(lane)
	if len(folded) == 0 || !folded[len(folded)-1].Complete {
		return nil, nil, nil, unplaced("the step's listing cannot be rebuilt")
	}
	last := folded[len(folded)-1]
	entered = make(map[int]int, len(last.Units))
	for _, p := range last.Units {
		entered[p.Unit.Ordinal] = p.EnteredAt
	}
	lane = slices.Clone(lane)
	slices.SortStableFunc(lane, func(a, b decisiontrace.Delta) int { return cmp.Compare(a.Index, b.Index) })
	system = map[origin]decisiontrace.Unit{}
	for _, d := range lane {
		if d.Rebased {
			clear(system)
			messages = nil
		}
		for key, u := range system {
			if slices.Contains(d.Left, u.Ordinal) {
				delete(system, key)
			}
		}
		for _, u := range d.Entered {
			if inSystem(u.Kind, u.Origin) {
				system[origin{u.Kind, u.Origin}] = u
			} else {
				messages = append(messages, u)
			}
		}
	}
	// Two units under one origin, or a message that left, would break the
	// walk: the counts then differ.
	if len(system)+len(messages) != len(last.Units) {
		return nil, nil, nil, unplaced("the step lists %d units, its lane adds up to %d", len(last.Units), len(system)+len(messages))
	}
	return system, messages, entered, nil
}

// held is how many of units, those of the messages not placed yet, the
// message span sp holds: one, or one for each file a command read.
func held(sp decisiontrace.RequestSpan, units []decisiontrace.Unit, calls map[string]decisiontrace.Call, workspace string) (int, error) {
	if len(units) == 0 {
		return 0, unplaced("no unit left for the %s %q", sp.Kind, sp.Ref)
	}
	first := units[0]
	if sp.Kind != string(decisiontrace.KindToolResult) {
		if string(first.Kind) != sp.Kind || first.Origin != sp.Ref {
			return 0, unplaced("the %s %q is listed as the %s %q", sp.Kind, sp.Ref, first.Kind, first.Origin)
		}
		return 1, nil
	}
	if first.Kind == decisiontrace.KindToolResult || first.Kind == decisiontrace.KindSubagentResult {
		if sp.Ref != "" && !strings.HasSuffix(first.Origin, ":"+sp.Ref) {
			return 0, unplaced("the result of the call %q is listed as %q", sp.Ref, first.Origin)
		}
		return 1, nil
	}
	var reads []string
	if call, ok := calls[sp.Ref]; ok {
		for _, a := range decisiontrace.Normalize([]decisiontrace.Call{call}, workspace, func(string) string { return "" }).Actions {
			if a.Class == decisiontrace.ClassRead && a.Path != "" {
				reads = append(reads, a.Path)
			}
		}
	}
	if len(reads) == 0 || len(reads) > len(units) {
		return 0, unplaced("the call %q reads %d files, and is listed as the %s %q", sp.Ref, len(reads), first.Kind, first.Origin)
	}
	absolute := func(p string) string {
		if path.IsAbs(p) {
			return path.Clean(p)
		}
		return path.Join(workspace, p)
	}
	for i, p := range reads {
		u := units[i]
		switch u.Kind {
		case decisiontrace.KindSkillBody, decisiontrace.KindSkillFile:
			// Named by its skill, not by the path the agent typed.
		case decisiontrace.KindFile, decisiontrace.KindInstructionFile, decisiontrace.KindADR:
			// A path the manifest could not keep is empty.
			if u.Origin != "" && absolute(path.Join(u.Repo, u.Origin)) != absolute(p) {
				return 0, unplaced("the call %q reads %q, and is listed as the %s %q", sp.Ref, p, u.Kind, u.Origin)
			}
		default:
			return 0, unplaced("the call %q reads %q, and is listed as the %s %q", sp.Ref, p, u.Kind, u.Origin)
		}
	}
	return len(reads), nil
}

// calls are the tool calls of the request's own history, by id.
func (r *Request) calls() map[string]decisiontrace.Call {
	calls := map[string]decisiontrace.Call{}
	for _, message := range r.messages() {
		for _, block := range message.blocks {
			if block.member("type").text(r.body) != "tool_use" {
				continue
			}
			if input := block.member("input"); input != nil {
				calls[block.member("id").text(r.body)] = decisiontrace.Call{
					Tool: block.member("name").text(r.body), Input: r.body[input.start:input.end],
				}
			}
		}
	}
	return calls
}

// message is one message of the request; blocks is empty when its content is
// a string.
type message struct {
	value  *value
	role   string
	blocks []*value
}

func (r *Request) messages() []message {
	list := r.tree.member("messages")
	if list == nil {
		return nil
	}
	out := make([]message, len(list.items))
	for i, m := range list.items {
		out[i] = message{value: m, role: m.member("role").text(r.body)}
		if content := m.member("content"); content != nil && content.keys == nil {
			out[i].blocks = content.items
		}
	}
	return out
}

// Units are the step's units, in the request's order.
func (r *Request) Units() []Placed { return slices.Clone(r.units) }

// Guidance reports whether u is guidance, what a measure removes unless told
// otherwise: a skill's listing, body or file, an instruction file, an ADR or
// Narvi's instructions.
func Guidance(u Placed) bool {
	switch u.Unit.Kind {
	case decisiontrace.KindSkillListing, decisiontrace.KindSkillBody, decisiontrace.KindSkillFile,
		decisiontrace.KindInstructionFile, decisiontrace.KindADR, decisiontrace.KindNarviInstructions:
		return true
	}
	return false
}

// removable reports whether a measure may remove u at all: guidance, a file
// or a tool's result, never a message of the conversation.
func removable(u Placed) bool {
	switch u.Unit.Kind {
	case decisiontrace.KindFile, decisiontrace.KindToolResult, decisiontrace.KindSubagentResult:
		return true
	}
	return Guidance(u)
}

// Candidate is what one mask bit removes: units that go together.
type Candidate struct {
	// Units are in the request's order. The files one command read share its
	// result, and go together whether chosen or not; so does each reading of
	// one version of one origin, since removing one would leave the text.
	Units []Placed
	spans []int
}

// Candidates are the units choose keeps, among those a measure may remove,
// in the request's order.
func (r *Request) Candidates(choose func(Placed) bool) []Candidate {
	// Each unit starts as its own group, named by its index; a group joined to
	// another takes the lower name.
	group := make([]int, len(r.units))
	chosen := make([]bool, len(r.units))
	for i, u := range r.units {
		group[i] = i
		chosen[i] = removable(u) && choose(u)
	}
	join := func(i, j int) {
		from, to := max(group[i], group[j]), min(group[i], group[j])
		for k, g := range group {
			if g == from {
				group[k] = to
			}
		}
	}
	bySpan := map[int]int{}
	byVersion := map[decisiontrace.Unit]int{}
	for i, u := range r.units {
		for _, sp := range u.spans {
			if j, shared := bySpan[sp]; shared {
				join(i, j)
			}
			bySpan[sp] = i
		}
		if !chosen[i] || u.Unit.Version == "" {
			continue
		}
		same := decisiontrace.Unit{Kind: u.Unit.Kind, Origin: u.Unit.Origin, Repo: u.Unit.Repo, Version: u.Unit.Version}
		if j, again := byVersion[same]; again {
			join(i, j)
		}
		byVersion[same] = i
	}
	wanted := map[int]bool{}
	for i, g := range group {
		wanted[g] = wanted[g] || chosen[i]
	}
	var out []Candidate
	place := map[int]int{}
	for i, u := range r.units {
		g := group[i]
		if !wanted[g] {
			continue
		}
		if _, started := place[g]; !started {
			place[g] = len(out)
			out = append(out, Candidate{})
		}
		c := &out[place[g]]
		c.Units = append(c.Units, u)
		for _, sp := range u.spans {
			if !slices.Contains(c.spans, sp) {
				c.spans = append(c.spans, sp)
			}
		}
	}
	return out
}
