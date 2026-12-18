package decisiontrace

import (
	"fmt"
	"regexp"
)

// UnitKind is where a unit of a request comes from (technical plan §52.3).
// The list is open on the wire: a kind this binary does not know is kept
// as sent, and its version is keyed as content.
type UnitKind string

// The kinds.
const (
	KindRuntimePrompt     UnitKind = "runtime_prompt"
	KindNarviInstructions UnitKind = "narvi_instructions"
	KindToolDeclarations  UnitKind = "tool_declarations"
	KindSkillListing      UnitKind = "skill_listing"
	KindSkillBody         UnitKind = "skill_body"
	KindSkillFile         UnitKind = "skill_file"
	KindInstructionFile   UnitKind = "instruction_file"
	KindADR               UnitKind = "adr"
	KindFile              UnitKind = "file"
	KindTurnPrompt        UnitKind = "turn_prompt"
	KindToolResult        UnitKind = "tool_result"
	KindSubagentResult    UnitKind = "subagent_result"
	KindAssistant         UnitKind = "assistant"
	KindThinking          UnitKind = "thinking"
	KindBackground        UnitKind = "background"
)

// publicVersion lists the kinds whose version identifies text that is not
// the session's content: pi's and Narvi's own text, tool declarations,
// and files and skills named by their git ids (the owner's decision of
// 2026-12-18). Every other kind's version, a digest of content, is keyed
// by Key, or dropped without a key; so is an unknown kind's.
var publicVersion = map[UnitKind]bool{
	KindRuntimePrompt:     true,
	KindNarviInstructions: true,
	KindToolDeclarations:  true,
	KindSkillListing:      true,
	KindSkillBody:         true,
	KindSkillFile:         true,
	KindInstructionFile:   true,
	KindADR:               true,
	KindFile:              true,
}

// Unit is one span of a step's request with one origin: its ordinal in
// its lane's listing, its kind, its origin (a path, a skill's name, a
// section's name, a tool's name), the repository a file belongs to, its
// version (a git blob or tree id, a sha256 of public text, or a keyed
// digest of content), and whether it was read in part or recognised by
// the bash read heuristic.
type Unit struct {
	Ordinal   int      `json:"ordinal"`
	Kind      UnitKind `json:"kind"`
	Origin    string   `json:"origin,omitempty"`
	Repo      string   `json:"repo,omitempty"`
	Version   string   `json:"version,omitempty"`
	Partial   bool     `json:"partial,omitempty"`
	Heuristic bool     `json:"heuristic,omitempty"`
}

// Capture says whether the step's request was seen.
type Capture string

// The captures: CaptureMissing is a step the runtime opened with no
// request recorded for it; its listing is empty, never guessed.
const (
	CaptureRecorded Capture = "recorded"
	CaptureMissing  Capture = "missing"
)

// Response is what the step's response said of itself: the model that
// answered, the effort the provider applied, why it stopped, and whether
// the provider reported transforming the input it was sent.
type Response struct {
	Model            string
	Effort           string
	StopReason       string
	InputTransformed bool
}

// Manifest is one step's record (technical plan §52.3): which lane and
// which step of it, whether its request was seen and segmented, the units
// that entered and left (or a full listing when Rebased), its decision,
// its response's facts, whether the request declared a provider-executed
// tool, and the request's sha256 and size.
type Manifest struct {
	StepID        string
	Lane          string
	Index         int
	Capture       Capture
	Segmented     bool
	Rebased       bool
	Entered       []Unit
	Left          []int
	Decision      Decision
	Response      Response
	ServerTools   bool
	PayloadSHA256 string
	PayloadBytes  int64
}

// The bounds a manifest is held to.
const (
	MaxUnitsPerStep   = 4096
	MaxActionsPerStep = 256
	// MaxOrdinal bounds a step's index and a unit's ordinal.
	MaxOrdinal = 1 << 24
)

var (
	kindPattern       = regexp.MustCompile(`^[a-z_]{1,32}$`)
	repoPattern       = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	versionPattern    = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	identifierPattern = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]{1,128}$`)
	classPattern      = regexp.MustCompile(`^[a-z_]{1,32}$`)
	stepIDPattern     = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]{1,256}$`)
)

// InvalidManifestError says why a manifest was refused. The control plane
// stores no part of a refused manifest.
type InvalidManifestError struct {
	Reason string
}

func (e *InvalidManifestError) Error() string {
	return "decisiontrace: invalid manifest: " + e.Reason
}

func invalid(format string, args ...any) error {
	return &InvalidManifestError{Reason: fmt.Sprintf(format, args...)}
}

// Validate checks m against the shape §52.3 allows: every string an enum
// value, an id, a hex digest or a path bound by ValidPath, every list
// bounded.
func (m Manifest) Validate() error {
	switch {
	case !boundedID(m.StepID, false):
		return invalid("stepId is not an identifier")
	case !boundedID(m.Lane, true):
		return invalid("lane is not an identifier")
	case m.Index < 1 || m.Index > MaxOrdinal:
		return invalid("index %d is outside 1 to %d", m.Index, MaxOrdinal)
	case !kindPattern.MatchString(string(m.Capture)):
		return invalid("capture %q is not a capture", m.Capture)
	case len(m.Entered) > MaxUnitsPerStep, len(m.Left) > MaxUnitsPerStep:
		return invalid("more than %d units", MaxUnitsPerStep)
	case m.Rebased && len(m.Left) > 0:
		return invalid("a rebased listing names no unit as left")
	case m.Capture == CaptureMissing && (len(m.Entered) > 0 || len(m.Left) > 0 || m.Rebased):
		return invalid("a missing capture lists no unit")
	case m.PayloadSHA256 != "" && !digestPattern.MatchString(m.PayloadSHA256):
		return invalid("payload sha256 is not a hex sha256")
	case m.PayloadBytes < 0:
		return invalid("payload bytes below 0")
	}
	for _, f := range []string{m.Response.Model, m.Response.Effort, m.Response.StopReason} {
		if f != "" && !identifierPattern.MatchString(f) {
			return invalid("a response field is not an identifier")
		}
	}
	seen := make(map[int]bool, len(m.Entered))
	for _, u := range m.Entered {
		if err := validUnit(u); err != nil {
			return err
		}
		if seen[u.Ordinal] {
			return invalid("unit %d entered twice", u.Ordinal)
		}
		seen[u.Ordinal] = true
	}
	left := make(map[int]bool, len(m.Left))
	for _, o := range m.Left {
		if o < 1 || o > MaxOrdinal || left[o] {
			return invalid("left ordinal %d outside 1 to %d, or repeated", o, MaxOrdinal)
		}
		left[o] = true
	}
	return validDecision(m.Decision)
}

func boundedID(s string, emptyOK bool) bool {
	if s == "" {
		return emptyOK
	}
	return stepIDPattern.MatchString(s)
}

func validUnit(u Unit) error {
	switch {
	case u.Ordinal < 1 || u.Ordinal > MaxOrdinal:
		return invalid("unit ordinal %d is outside 1 to %d", u.Ordinal, MaxOrdinal)
	case !kindPattern.MatchString(string(u.Kind)):
		return invalid("unit %d kind %q is not a kind", u.Ordinal, u.Kind)
	case u.Origin != "" && !ValidPath(u.Origin):
		return invalid("unit %d origin too long or holding a control character", u.Ordinal)
	case u.Repo != "" && !repoPattern.MatchString(u.Repo):
		return invalid("unit %d repository is not a repository name", u.Ordinal)
	case u.Version != "" && !versionPattern.MatchString(u.Version):
		return invalid("unit %d version is not a git id or a hex sha256", u.Ordinal)
	}
	return nil
}

func validDecision(d Decision) error {
	if len(d.Actions) == 0 || len(d.Actions) > MaxActionsPerStep {
		return invalid("a decision holds 1 to %d actions", MaxActionsPerStep)
	}
	for _, a := range d.Actions {
		switch {
		case !classPattern.MatchString(string(a.Class)):
			return invalid("action class %q is not a class", a.Class)
		case a.Path != "" && !ValidPath(a.Path):
			return invalid("action path too long or holding a control character")
		case a.Program != "" && !programPattern.MatchString(a.Program):
			return invalid("action program is not a program name")
		case a.Tool != "" && !toolPattern.MatchString(a.Tool):
			return invalid("action tool is not a tool name")
		case a.Digest != "" && !digestPattern.MatchString(a.Digest):
			return invalid("action digest is not a hex sha256")
		}
	}
	return nil
}

// Key returns m with every digest of content replaced by its HMAC under k
// (the decision's digests, and the version of every unit whose kind is not
// public), and k's id. With no key it drops them instead and returns no
// id: the manifest keeps classes, paths and public versions only, and
// reads as unkeyed. m itself is not changed.
func Key(m Manifest, k *Keyer) (Manifest, string) {
	conceal := func(digest string) string {
		if digest == "" || k == nil {
			return ""
		}
		return k.Mac(digest)
	}
	out := m
	out.Entered = make([]Unit, len(m.Entered))
	for i, u := range m.Entered {
		if !publicVersion[u.Kind] {
			u.Version = conceal(u.Version)
		}
		out.Entered[i] = u
	}
	out.Left = append([]int(nil), m.Left...)
	out.Decision = Decision{Actions: make([]Action, len(m.Decision.Actions))}
	for i, a := range m.Decision.Actions {
		a.Digest = conceal(a.Digest)
		out.Decision.Actions[i] = a
	}
	if k == nil {
		return out, ""
	}
	return out, k.ID()
}
