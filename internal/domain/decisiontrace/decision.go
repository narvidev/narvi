package decisiontrace

import (
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Class is what a tool call does, whatever tool it went through
// (technical plan §52.3): `read a.md`, `cat a.md` and `sed -n 1,80p a.md`
// are one class and one target.
type Class string

// The classes. ClassRespond is a step that called no tool: it answered.
const (
	ClassRead     Class = "read"
	ClassSearch   Class = "search"
	ClassList     Class = "list"
	ClassEdit     Class = "edit"
	ClassWrite    Class = "write"
	ClassExecute  Class = "execute"
	ClassDelegate Class = "delegate"
	ClassOther    Class = "other"
	ClassRespond  Class = "respond"
)

// Level is how closely two decisions are compared: LevelExact compares
// every field of every action, LevelClass only each action's class and
// path, so a rare decision can still be compared as a class.
type Level string

// The levels.
const (
	LevelExact Level = "exact"
	LevelClass Level = "class"
)

// The tool names Normalize knows, as pi names them, and Narvi's own
// sub-agent tool.
const (
	toolRead  = "read"
	toolBash  = "bash"
	toolEdit  = "edit"
	toolWrite = "write"
	toolGrep  = "grep"
	toolFind  = "find"
	toolLs    = "ls"
	toolTask  = "narvi_task"
)

// MaxPathBytes bounds a path kept in a decision or a unit; a longer path is
// dropped, never cut.
const MaxPathBytes = 1000

// OtherName names a program or a tool whose own name does not fit its
// pattern.
const OtherName = "other"

var (
	programPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
	toolPattern    = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)
	digestPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	envAssignment  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	sedPrintRange  = regexp.MustCompile(`^[0-9]+(,[0-9]+)?p$`)
	gitRefPattern  = regexp.MustCompile(`^[A-Za-z0-9._/@-]{1,200}$`)
)

// Call is one tool call of a step, as the runtime reported it: the tool's
// name and its input.
type Call struct {
	Tool  string
	Input json.RawMessage
}

// Digest turns a call's free text into a digest. The sandbox agent passes
// a sha256; the text itself never leaves the call.
type Digest func(text string) string

// Action is one tool call, normalised: its class and its target. Path is
// relative to the workspace when the call named a path inside it; Program
// is an executed command's program; Tool is a sub-agent's type or another
// tool's name; Digest stands for the call's free text (a digest on the
// wire, an HMAC once stored); Heuristic marks a read recognised in a bash
// command.
type Action struct {
	Class     Class  `json:"class"`
	Path      string `json:"path,omitempty"`
	Program   string `json:"program,omitempty"`
	Tool      string `json:"tool,omitempty"`
	Heuristic bool   `json:"heuristic,omitempty"`
	Digest    string `json:"digest,omitempty"`
}

// Decision is a step's decision: the multiset of its normalised tool
// calls, in canonical order, or one ClassRespond action when it called no
// tool.
type Decision struct {
	Actions []Action `json:"actions"`
}

// Normalize returns the decision of a step that made calls, relative to
// root, the workspace's directory (paths inside it are made relative to
// it; empty keeps every path as written). Parallel calls are a multiset:
// their order does not change the decision.
func Normalize(calls []Call, root string, digest Digest) Decision {
	if len(calls) == 0 {
		return Decision{Actions: []Action{{Class: ClassRespond}}}
	}
	var actions []Action
	for _, c := range calls {
		actions = append(actions, normalizeCall(c, root, digest)...)
	}
	sortActions(actions)
	return Decision{Actions: actions}
}

func normalizeCall(c Call, root string, digest Digest) []Action {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(c.Input, &in); err != nil {
		return []Action{otherAction(c, digest)}
	}
	str := func(key string) (string, bool) {
		raw, ok := in[key]
		if !ok {
			return "", false
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		return s, true
	}
	switch c.Tool {
	case toolRead:
		if p, ok := str("path"); ok {
			return []Action{{Class: ClassRead, Path: normPath(p, root)}}
		}
	case toolBash:
		if cmd, ok := str("command"); ok {
			if paths, read := readPaths(cmd); read {
				out := make([]Action, 0, len(paths))
				for _, p := range paths {
					out = append(out, Action{Class: ClassRead, Path: normPath(p, root), Heuristic: true})
				}
				return out
			}
			return []Action{{Class: ClassExecute, Program: programOf(cmd), Digest: digest(collapseSpace(cmd))}}
		}
	case toolEdit:
		p, okPath := str("path")
		var edits []struct {
			OldText string `json:"oldText"`
			NewText string `json:"newText"`
		}
		if raw, ok := in["edits"]; okPath && ok && json.Unmarshal(raw, &edits) == nil {
			var b strings.Builder
			for _, e := range edits {
				b.WriteString(e.OldText)
				b.WriteByte(0)
				b.WriteString(e.NewText)
				b.WriteByte(0)
			}
			return []Action{{Class: ClassEdit, Path: normPath(p, root), Digest: digest(b.String())}}
		}
	case toolWrite:
		p, okPath := str("path")
		content, okContent := str("content")
		if okPath && okContent {
			return []Action{{Class: ClassWrite, Path: normPath(p, root), Digest: digest(content)}}
		}
	case toolGrep:
		if pattern, ok := str("pattern"); ok {
			p, _ := str("path")
			glob, _ := str("glob")
			return []Action{{Class: ClassSearch, Path: normPath(orDot(p), root), Digest: digest(pattern + "\x00" + glob)}}
		}
	case toolFind:
		if pattern, ok := str("pattern"); ok {
			p, _ := str("path")
			return []Action{{Class: ClassSearch, Path: normPath(orDot(p), root), Digest: digest(pattern)}}
		}
	case toolLs:
		p, _ := str("path")
		return []Action{{Class: ClassList, Path: normPath(orDot(p), root)}}
	case toolTask:
		if prompt, ok := str("prompt"); ok {
			kind, _ := str("type")
			return []Action{{Class: ClassDelegate, Tool: boundedName(kind, toolPattern), Digest: digest(prompt)}}
		}
	}
	return []Action{otherAction(c, digest)}
}

// otherAction is a call Normalize does not read: its tool's name and a
// digest of its whole input, compacted.
func otherAction(c Call, digest Digest) Action {
	input := string(c.Input)
	var v any
	if json.Unmarshal(c.Input, &v) == nil {
		if b, err := json.Marshal(v); err == nil {
			input = string(b)
		}
	}
	return Action{Class: ClassOther, Tool: boundedName(c.Tool, toolPattern), Digest: digest(input)}
}

func orDot(p string) string {
	if strings.TrimSpace(p) == "" {
		return "."
	}
	return p
}

// normPath cleans p and makes it relative to root when it lies inside it.
// A path that is too long, not UTF-8 or holds a control character is
// dropped: it is kept whole or not at all.
func normPath(p, root string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = path.Clean(p)
	if root != "" && path.IsAbs(p) {
		r := path.Clean(root)
		switch {
		case p == r:
			p = "."
		case strings.HasPrefix(p, r+"/"):
			p = strings.TrimPrefix(p, r+"/")
		}
	}
	if !ValidPath(p) {
		return ""
	}
	return p
}

// ValidPath reports whether p may be kept: UTF-8, at most MaxPathBytes,
// and no control character.
func ValidPath(p string) bool {
	if p == "" || len(p) > MaxPathBytes || !utf8.ValidString(p) {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func boundedName(name string, pattern *regexp.Regexp) string {
	if pattern.MatchString(name) {
		return name
	}
	return OtherName
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// programOf is the program a command line runs: the first word of its
// first command, past any `cd DIR &&` and environment assignments, its
// base name, or OtherName.
func programOf(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	segment := firstSegment(cmd)
	words := strings.Fields(segment)
	if len(words) >= 2 && words[0] == "cd" {
		if rest := strings.TrimSpace(cmd[len(segment):]); strings.HasPrefix(rest, "&&") {
			words = strings.Fields(firstSegment(strings.TrimSpace(rest[2:])))
		}
	}
	for len(words) > 0 && (envAssignment.MatchString(words[0]) || words[0] == "env") {
		words = words[1:]
	}
	if len(words) == 0 {
		return OtherName
	}
	return boundedName(path.Base(words[0]), programPattern)
}

// firstSegment is cmd up to its first control operator.
func firstSegment(cmd string) string {
	end := len(cmd)
	for _, op := range []string{"&&", "||", ";", "|", "&", "\n"} {
		if i := strings.Index(cmd, op); i >= 0 && i < end {
			end = i
		}
	}
	return strings.TrimSpace(cmd[:end])
}

// readPaths recognises a bash command that only reads files, by a closed
// heuristic (§52.3): `cat`, `head`, `tail`, `less`, `more`, `nl` with
// flags and paths, `sed -n 'N,Mp' path` and `git show REF:path`, alone or
// after one `cd DIR &&`. Anything else -- a pipe, a redirection, a second
// command, a variable, a glob, a substitution -- is not recognised, and
// the call is an execution. A recognised read is flagged heuristic.
func readPaths(cmd string) ([]string, bool) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" || strings.ContainsAny(cmd, "<>`$*?[]{}~!\n\\") {
		return nil, false
	}
	base := ""
	if strings.HasPrefix(cmd, "cd ") {
		i := strings.Index(cmd, "&&")
		if i < 0 {
			return nil, false
		}
		cdWords, ok := shellWords(cmd[:i])
		if !ok || len(cdWords) != 2 {
			return nil, false
		}
		base = cdWords[1]
		cmd = strings.TrimSpace(cmd[i+2:])
	}
	if strings.ContainsAny(cmd, "|;&") {
		return nil, false
	}
	words, ok := shellWords(cmd)
	if !ok || len(words) < 2 {
		return nil, false
	}
	var paths []string
	switch words[0] {
	case "cat", "less", "more", "nl":
		paths = operands(words[1:], nil)
	case "head", "tail":
		paths = operands(words[1:], map[string]bool{"-n": true, "-c": true})
	case "sed":
		if len(words) < 4 || words[1] != "-n" || !sedPrintRange.MatchString(words[2]) {
			return nil, false
		}
		paths = operands(words[3:], nil)
	case "git":
		if len(words) != 3 || words[1] != "show" {
			return nil, false
		}
		ref, p, found := strings.Cut(words[2], ":")
		if !found || p == "" || !gitRefPattern.MatchString(ref) {
			return nil, false
		}
		paths = []string{p}
	default:
		return nil, false
	}
	if len(paths) == 0 {
		return nil, false
	}
	if base != "" {
		for i, p := range paths {
			if !path.IsAbs(p) {
				paths[i] = path.Join(base, p)
			}
		}
	}
	return paths, true
}

// operands drops flags (a word starting with "-"; with takesValue, the
// word after it too) and returns the rest. A bare "-" (stdin) is not a
// file, so the command is not recognised: it returns nil.
func operands(words []string, takesValue map[string]bool) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "-":
			return nil
		case strings.HasPrefix(w, "-"):
			if takesValue[w] {
				i++
			}
		default:
			out = append(out, w)
		}
	}
	return out
}

// shellWords splits s on blanks, honouring single and double quotes; an
// unterminated quote is not recognised.
func shellWords(s string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, true
}

func sortActions(actions []Action) {
	sort.SliceStable(actions, func(i, j int) bool {
		return actionKey(actions[i], LevelExact) < actionKey(actions[j], LevelExact)
	})
}

func actionKey(a Action, level Level) string {
	if level == LevelClass {
		return string(a.Class) + "\x00" + a.Path
	}
	return strings.Join([]string{string(a.Class), a.Path, a.Program, a.Tool, a.Digest}, "\x00")
}

// Key is d's canonical form at level: two decisions are the same exactly
// when their keys are equal. The heuristic flag is never part of it, so a
// read through bash equals a read through the read tool.
func (d Decision) Key(level Level) string {
	keys := make([]string, len(d.Actions))
	for i, a := range d.Actions {
		keys[i] = actionKey(a, level)
	}
	sort.Strings(keys)
	return strings.Join(keys, "\x01")
}

// Equal reports whether a and b are the same decision at level.
func Equal(a, b Decision, level Level) bool {
	return a.Key(level) == b.Key(level)
}
