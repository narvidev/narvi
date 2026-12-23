// This file (trace.go) is pi's half of decision tracing (technical plan
// §52.2, §52.3): each model step of a pi turn records what was in its
// request, unit by unit, and the decision it took, with no text, in a
// step_manifest event sent after the step's step_finish.
//
// Narvi's extension (piruntime/extension/trace.ts) appends one
// narvi.trace.v1 entry for every provider request pi sends, from
// before_provider_request, so before the assistant message's message_start:
// the request's byte size and sha256, and its spans, each a kind, a byte
// range, a reference (a section's name, a tool call's id) and a digest. The
// latest entry is kept as pending; the next step a lane opens takes it, so
// a payload pi rebuilt and sent again replaces the first, and a step opened
// with none records capture missing, never a guess. A compaction drops a
// pending entry: its request is not a step's.
//
// At each tool's end the facts a span needs are recorded (traceFacts): the
// path a read read and whether in part, the paths a bash command reads by
// decisiontrace's closed heuristic, and the git blob id of each file at
// that moment, a file over maxTracedFileBytes read as unread (no version),
// and a `git show REF:path` read with no version (the ref's blob is git's
// to name, and the adapter never runs git as root).
// A file is hashed only inside the workspace (os.Root, so a path or a
// symlink leading out of it is never followed) or inside a delivered skill's
// directory, and a file under a delivered skill's directory is named by
// the delivered set, never by the path the agent typed.
//
// At the step's end the spans and the facts are joined into units: a tool
// result that read one file is that file's unit (an instruction file, an
// ADR, a skill's body or file, or a file), any other a tool result's or a
// sub-agent's, by its call id. Presence is a delta per lane: the units that
// entered and the ordinals that left since the lane's previous step, or a
// full listing, rebased, whenever the request is not the previous one plus
// a suffix (the lane's first step, after a compaction, a capture missing or
// unsegmented, a fresh process). The decision is decisiontrace.Normalize
// over the step's tool calls, free text sent as sha256 digests the control
// plane keys before storing.

package pi

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// traceEntryType is the custom entry Narvi's extension appends for each
// provider request (piruntime/extension/trace.ts, TRACE_ENTRY).
const traceEntryType = "narvi.trace.v1"

// The bounds the adapter holds a trace to.
const (
	// maxTraceSpans is the most spans an entry is read with, the
	// extension's own bound (trace.ts, MAX_SPANS).
	maxTraceSpans = 8192
	// maxTraceFacts is the most tool facts kept for joining, the oldest
	// forgotten first: a tool result whose fact is gone reads as a tool
	// result, never as a file.
	maxTraceFacts = 8192
	// maxTracedFileBytes is the largest file whose blob id is computed; a
	// larger one is unread, its unit carrying no version.
	maxTracedFileBytes = 10 << 20
	// maxManifestBytes bounds an encoded step_manifest under the event
	// frame bound (platform.MaxEventFrameBytes), with room for the
	// envelope; a larger one is sent as one unsegmented unit.
	maxManifestBytes = platform.MaxEventFrameBytes - 64<<10
)

// DeliveredSkill is one skill the session delivers (technical plan §46.2):
// its name, the absolute path of its SKILL.md and its git tree id. A file
// under its directory is a unit of that skill. The session's delivery of
// its skills (§46.2) fills Config.Skills; until it does nothing does, and
// no skill is labelled.
type DeliveredSkill struct {
	Name   string
	Path   string
	TreeID string
}

// traceSpan is one span of a traced request (trace.ts, Span).
type traceSpan struct {
	Kind   string `json:"k"`
	Start  int64  `json:"s"`
	End    int64  `json:"e"`
	Ref    string `json:"r"`
	Digest string `json:"h"`
	Tool   string `json:"t"`
}

// traceEntry is one request's entry (trace.ts, TraceEntry).
type traceEntry struct {
	V           int         `json:"v"`
	N           int64       `json:"n"`
	API         string      `json:"api"`
	Segmented   bool        `json:"segmented"`
	SHA256      string      `json:"sha256"`
	Bytes       int64       `json:"bytes"`
	ServerTools bool        `json:"serverTools"`
	Spans       []traceSpan `json:"spans"`
}

var (
	spanKindPattern = regexp.MustCompile(`^[a-z_]{1,32}$`)
	hexDigest       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	traceRefPattern = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]{1,256}$`)
	// responseField is the manifest's pattern for a response's model,
	// effort and stop reason; a value outside it is left out.
	responseField = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]{1,128}$`)
	repoName      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	gitObjectID   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// traceEntryOf returns rec's trace entry, when it is an entry_appended of
// one that holds together: anything pi writes is untrusted, since a command
// pi runs can write into its stdout, and an entry that does not hold
// together is dropped, the step reading capture missing.
func traceEntryOf(rec record) (*traceEntry, bool) {
	if rec.Type != "entry_appended" {
		return nil, false
	}
	var head struct {
		Type       string          `json:"type"`
		CustomType string          `json:"customType"`
		Data       json.RawMessage `json:"data"`
	}
	if json.Unmarshal(rec.Entry, &head) != nil || head.Type != "custom" || head.CustomType != traceEntryType {
		return nil, false
	}
	var e traceEntry
	if json.Unmarshal(head.Data, &e) != nil || !e.valid() {
		return nil, true
	}
	return &e, true
}

// valid reports whether e is an entry the adapter reads: its version, its
// digest, and spans in order, apart, inside the request and bounded.
func (e *traceEntry) valid() bool {
	switch {
	case e.V != 1, len(e.Spans) > maxTraceSpans, e.Bytes < 0:
		return false
	case e.SHA256 != "" && !hexDigest.MatchString(e.SHA256):
		return false
	case !e.Segmented && len(e.Spans) > 0:
		return false
	}
	var at int64
	for _, sp := range e.Spans {
		switch {
		case !spanKindPattern.MatchString(sp.Kind), sp.Start < at, sp.End <= sp.Start, sp.End > e.Bytes:
			return false
		case sp.Digest != "" && !hexDigest.MatchString(sp.Digest):
			return false
		case sp.Ref != "" && !traceRefPattern.MatchString(sp.Ref), sp.Tool != "" && !traceRefPattern.MatchString(sp.Tool):
			return false
		}
		at = sp.End
	}
	return true
}

// fileRead is one file a tool read: where it lies, its blob id at the
// tool's end ("" unread), whether in part, whether recognised by the bash
// heuristic, and the delivered skill it belongs to.
type fileRead struct {
	repo, path string
	blob       string
	partial    bool
	heuristic  bool
	skill      *DeliveredSkill
	// skillFile is the file's path in its skill's directory.
	skillFile string
}

// toolFact is what a tool call left for joining: its tool, whether it
// failed, and the files it read.
type toolFact struct {
	tool   string
	failed bool
	reads  []fileRead
}

// traceFacts holds the tool facts of every lane, by call id, bounded. It
// outlives a turn and a process: a later turn's requests hold the earlier
// turns' tool results, and so does a process started anew on the same
// session.
type traceFacts struct {
	mu     sync.Mutex
	byCall map[string]toolFact
	order  []string
}

func (f *traceFacts) put(callID string, fact toolFact) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byCall == nil {
		f.byCall = map[string]toolFact{}
	}
	if _, seen := f.byCall[callID]; !seen {
		f.order = append(f.order, callID)
	}
	f.byCall[callID] = fact
	for len(f.order) > maxTraceFacts {
		delete(f.byCall, f.order[0])
		f.order = f.order[1:]
	}
}

func (f *traceFacts) get(callID string) (toolFact, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fact, ok := f.byCall[callID]
	return fact, ok
}

// traceEnv is what every lane of the adapter traces with: the workspace,
// the delivered skills and the tool facts.
type traceEnv struct {
	workDir string
	skills  []DeliveredSkill
	facts   *traceFacts
	log     *slog.Logger
}

func newTraceEnv(workDir string, skills []DeliveredSkill, log *slog.Logger) *traceEnv {
	env := &traceEnv{workDir: filepath.Clean(workDir), facts: &traceFacts{}, log: log}
	for _, s := range skills {
		if s.Name == "" || !filepath.IsAbs(s.Path) || filepath.Base(s.Path) != "SKILL.md" {
			continue
		}
		if !gitObjectID.MatchString(s.TreeID) {
			s.TreeID = ""
		}
		s.Path = filepath.Clean(s.Path)
		env.skills = append(env.skills, s)
	}
	return env
}

// skillTree is the tree id of the delivered skill named name, "" when none
// is.
func (env *traceEnv) skillTree(name string) string {
	for _, s := range env.skills {
		if s.Name == name {
			return s.TreeID
		}
	}
	return ""
}

// pendingCall is a tool call that started: its tool and its input.
type pendingCall struct {
	tool string
	args json.RawMessage
}

// listing is a lane's last traced step: each unit's ordinal by its
// identity, and the identities of its message units, in request order.
type listing struct {
	ordinals map[string]int
	messages []string
}

// laneTrace is one lane's tracing: the entry pending, the calls in flight,
// the steps traced, the last segmented listing, whether the lane's last
// step was that listing's (so a delta may follow it), and the last ordinal
// given. A step whose capture is missing or unsegmented breaks the chain
// but keeps the listing: the next listing is full, rebased, and every unit
// seen before keeps its ordinal, so the step it entered at stays known.
type laneTrace struct {
	env     *traceEnv
	pending *traceEntry
	calls   map[string]pendingCall
	index   int
	prev    *listing
	chained bool
	next    int
	// spool holds the lane's requests on a turn that stores them
	// (technical plan §52.4), nil otherwise.
	spool interface {
		ReadSpool(n, size int64) ([]byte, error)
	}
}

func newLaneTrace(env *traceEnv) *laneTrace {
	return &laneTrace{env: env, calls: map[string]pendingCall{}}
}

// stepOpening is a step's tracing from its opening: its index in the lane
// and the entry it took, nil when none was pending.
type stepOpening struct {
	index int
	entry *traceEntry
}

// stepDraft is a step's tracing once its message ended: its opening, its
// tool calls and what its response said of itself.
type stepDraft struct {
	step     stepOpening
	calls    []decisiontrace.Call
	response decisiontrace.Response
}

// open is a step opening: it takes the pending entry.
func (lt *laneTrace) open() stepOpening {
	if lt == nil {
		return stepOpening{}
	}
	lt.index++
	st := stepOpening{index: lt.index, entry: lt.pending}
	lt.pending = nil
	return st
}

// appended keeps rec's trace entry as pending; reports whether rec was a
// trace entry. One that does not hold together clears what was pending.
func (lt *laneTrace) appended(rec record) bool {
	e, ok := traceEntryOf(rec)
	if !ok {
		return false
	}
	if lt != nil {
		lt.pending = e
	}
	return true
}

// dropPending forgets a pending entry: the request it traced is not a
// step's (a compaction's summary).
func (lt *laneTrace) dropPending() {
	if lt != nil {
		lt.pending = nil
	}
}

// started records a tool call's input, read at its end.
func (lt *laneTrace) started(callID, tool string, args json.RawMessage) {
	if lt == nil || callID == "" {
		return
	}
	lt.calls[callID] = pendingCall{tool: tool, args: args}
}

// ended records what a tool call left for joining, at its end.
func (lt *laneTrace) ended(callID string, failed bool, result json.RawMessage) {
	if lt == nil || callID == "" {
		return
	}
	call, ok := lt.calls[callID]
	delete(lt.calls, callID)
	if !ok {
		return
	}
	fact := toolFact{tool: call.tool, failed: failed}
	if !failed {
		fact.reads = lt.env.reads(call, result)
	}
	lt.env.facts.put(callID, fact)
}

// reads are the files call read: a read's path, or the paths a bash
// command reads by the closed heuristic, each hashed now.
func (env *traceEnv) reads(call pendingCall, result json.RawMessage) []fileRead {
	if call.tool != "read" && call.tool != "bash" {
		return nil
	}
	d := decisiontrace.Normalize([]decisiontrace.Call{{Tool: call.tool, Input: call.args}}, env.workDir, func(string) string { return "" })
	program := ""
	if call.tool == "bash" {
		program = bashProgram(call.args)
	}
	partial := call.tool == "read" && (hasArg(call.args, "offset") || hasArg(call.args, "limit") || truncated(result)) ||
		slices.Contains(rangedReaders, program)
	var out []fileRead
	for _, a := range d.Actions {
		if a.Class != decisiontrace.ClassRead || a.Path == "" {
			continue
		}
		r := env.read(a.Path, partial, a.Heuristic)
		if program == "git" {
			// `git show REF:path` printed the ref's blob, not the file in
			// the working tree: only git can name that blob, and the
			// adapter, which runs as root, never runs git in a repository
			// the agent controls (its configuration can make git run a
			// command). The read keeps its path, with no version.
			r.blob = ""
		}
		out = append(out, r)
	}
	return out
}

// rangedReaders are the programs of the bash read heuristic that read part
// of a file.
var rangedReaders = []string{"head", "tail", "sed"}

// bashProgram is the program a bash call's command starts with, past one
// `cd DIR &&`: what tells, of a command decisiontrace recognised as a
// read, a read in part (head, tail, sed -n) and a read of a ref's blob
// (git show) from a read of the file.
func bashProgram(args json.RawMessage) string {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(args, &in) != nil {
		return ""
	}
	cmd := strings.TrimSpace(in.Command)
	if strings.HasPrefix(cmd, "cd ") {
		if _, rest, ok := strings.Cut(cmd, "&&"); ok {
			cmd = rest
		}
	}
	words := strings.Fields(cmd)
	if len(words) == 0 {
		return ""
	}
	return words[0]
}

func hasArg(args json.RawMessage, key string) bool {
	var in map[string]json.RawMessage
	if json.Unmarshal(args, &in) != nil {
		return false
	}
	raw, ok := in[key]
	return ok && string(raw) != "null"
}

// truncated reports whether a read's result says pi cut the file
// (details.truncation).
func truncated(result json.RawMessage) bool {
	var r struct {
		Details struct {
			Truncation *struct {
				Truncated bool `json:"truncated"`
			} `json:"truncation"`
		} `json:"details"`
	}
	return json.Unmarshal(result, &r) == nil && r.Details.Truncation != nil
}

// read resolves p, a path as decisiontrace.Normalize keeps it (relative to
// the workspace when inside it), to the file it names now.
func (env *traceEnv) read(p string, partial, heuristic bool) fileRead {
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(env.workDir, filepath.FromSlash(p))
	}
	abs = filepath.Clean(abs)
	if r, ok := env.skillRead(abs, partial, heuristic); ok {
		return r
	}
	r := fileRead{path: p, partial: partial, heuristic: heuristic}
	rel, err := filepath.Rel(env.workDir, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		r.path = filepath.ToSlash(abs)
		return r
	}
	r.blob = blobIn(env.workDir, rel)
	rel = filepath.ToSlash(rel)
	if first, rest, ok := strings.Cut(rel, "/"); ok && repoName.MatchString(first) && isRepo(env.workDir, first) {
		r.repo, r.path = first, rest
	} else {
		r.path = rel
	}
	return r
}

// skillRead is abs as a delivered skill's file, when it is one: the path is
// resolved as the kernel resolves it, and named by the skill that holds it.
func (env *traceEnv) skillRead(abs string, partial, heuristic bool) (fileRead, bool) {
	if len(env.skills) == 0 {
		return fileRead{}, false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return fileRead{}, false
	}
	for i := range env.skills {
		s := &env.skills[i]
		dir, err := filepath.EvalSymlinks(filepath.Dir(s.Path))
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(dir, resolved)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return fileRead{
			skill: s, skillFile: filepath.ToSlash(rel), blob: blobIn(dir, rel), partial: partial, heuristic: heuristic,
		}, true
	}
	return fileRead{}, false
}

// isRepo reports whether the workspace's top-level directory name is a
// repository's checkout: it holds a .git, looked up without leaving the
// workspace.
func isRepo(workDir, name string) bool {
	r, err := os.OpenRoot(workDir)
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	_, err = r.Lstat(name + "/.git")
	return err == nil
}

// blobIn is the git blob id of the regular file rel names under root, ""
// when it is not one, cannot be read, or is over maxTracedFileBytes. The
// open never leaves root (os.Root refuses a path or a symlink leading out
// of it), and never blocks on a FIFO.
func blobIn(root, rel string) string {
	r, err := os.OpenRoot(root)
	if err != nil {
		return ""
	}
	defer func() { _ = r.Close() }()
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxTracedFileBytes {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTracedFileBytes+1))
	if err != nil || len(data) > maxTracedFileBytes {
		return ""
	}
	return gitBlobID(data)
}

// gitBlobID is git's object id for a blob holding data, the id
// `git hash-object` prints.
func gitBlobID(data []byte) string {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// instructionFiles are the base names of a repository's instruction files
// (technical plan §52.3).
var instructionFiles = []string{"AGENTS.md", "AGENTS.override.md", "CLAUDE.md"}

// adrDirs are the directories, from a repository's root, whose files are
// ADRs (technical plan §52.3).
var adrDirs = []string{"docs/adr/", "docs/adrs/", "docs/decisions/", "adr/", "architecture/decisions/"}

// fileKind is the kind of the file at p, a path from its repository's root
// (or the workspace's, outside any repository).
func fileKind(p string) decisiontrace.UnitKind {
	base := path.Base(p)
	if slices.Contains(instructionFiles, base) {
		return decisiontrace.KindInstructionFile
	}
	for _, d := range adrDirs {
		if strings.HasPrefix(p, d) {
			return decisiontrace.KindADR
		}
	}
	if (strings.HasPrefix(base, "ADR-") || strings.HasPrefix(base, "adr-")) && strings.HasSuffix(base, ".md") {
		return decisiontrace.KindADR
	}
	return decisiontrace.KindFile
}

// tracedUnit is one unit of a step's request with its identity: what tells
// it from every other unit of the lane, which the wire never carries, and
// whether it lies in the request's messages.
type tracedUnit struct {
	unit     decisiontrace.Unit
	identity string
	message  bool
}

// systemKinds are the kinds of the request's system text and tool
// declarations, outside its messages.
var systemKinds = map[string]bool{
	"runtime_prompt": true, "narvi_instructions": true, "skill_listing": true, "tool_declarations": true,
}

// units joins e's spans with the tool facts. Spans of one system kind and
// one reference are one unit, at its first span.
func (lt *laneTrace) units(e *traceEntry) []tracedUnit {
	var out []tracedUnit
	grouped := map[string]int{}
	seen := map[string]int{}
	add := func(u decisiontrace.Unit, basis string, message bool) {
		key := strings.Join([]string{string(u.Kind), u.Origin, u.Repo, u.Version, strconv.FormatBool(u.Partial), strconv.FormatBool(u.Heuristic), basis}, "\x00")
		seen[key]++
		out = append(out, tracedUnit{unit: u, identity: key + "\x00" + strconv.Itoa(seen[key]), message: message})
	}
	for _, sp := range e.Spans {
		if systemKinds[sp.Kind] && (sp.Kind != "runtime_prompt" || sp.Ref != "update") {
			group := sp.Kind + "\x00" + sp.Ref
			if i, ok := grouped[group]; ok {
				if u := &out[i]; sp.Kind != "skill_listing" {
					u.unit.Version = combine(u.unit.Version, sp.Digest)
					u.identity = group + "\x00" + u.unit.Version
				}
				continue
			}
			u := decisiontrace.Unit{Kind: decisiontrace.UnitKind(sp.Kind), Origin: sp.Ref, Version: sp.Digest}
			if sp.Kind == "narvi_instructions" {
				u.Origin = "instructions"
			}
			if sp.Kind == "skill_listing" {
				u.Version = lt.env.skillTree(sp.Ref)
			}
			grouped[group] = len(out)
			out = append(out, tracedUnit{unit: u, identity: group + "\x00" + u.Version})
			continue
		}
		switch sp.Kind {
		case "tool_result":
			for i, u := range lt.toolResultUnits(sp) {
				add(u, sp.Ref+"\x00"+sp.Digest+"\x00"+strconv.Itoa(i), true)
			}
		case "turn_prompt", "runtime_prompt":
			add(decisiontrace.Unit{Kind: decisiontrace.UnitKind(sp.Kind), Origin: sp.Ref, Version: sp.Digest}, sp.Digest, true)
		default:
			// assistant, thinking, background and any kind this release
			// does not know: no version, told apart by their digest.
			add(decisiontrace.Unit{Kind: decisiontrace.UnitKind(sp.Kind), Origin: sp.Ref}, sp.Digest, true)
		}
	}
	return out
}

// combine is the version of a unit made of several spans: the sha256 of
// their digests, in order.
func combine(version, digest string) string {
	sum := sha256.Sum256([]byte(version + digest))
	return hex.EncodeToString(sum[:])
}

// toolResultUnits are the units a tool result is: the file a read read, the
// files a bash command read, a sub-agent's answer, or a tool's result.
func (lt *laneTrace) toolResultUnits(sp traceSpan) []decisiontrace.Unit {
	fact, ok := lt.env.facts.get(sp.Ref)
	tool := sp.Tool
	if ok {
		tool = fact.tool
	}
	if ok && !fact.failed && len(fact.reads) > 0 {
		units := make([]decisiontrace.Unit, 0, len(fact.reads))
		for _, r := range fact.reads {
			units = append(units, fileUnit(r))
		}
		return units
	}
	kind := decisiontrace.KindToolResult
	if tool == piruntime.SubAgentTool {
		kind = decisiontrace.KindSubagentResult
	}
	if tool == "" {
		tool = "unknown"
	}
	origin := tool + ":" + sp.Ref
	if sp.Ref == "" {
		origin = tool
	}
	return []decisiontrace.Unit{{Kind: kind, Origin: origin, Version: sp.Digest}}
}

// fileUnit is the unit of a file read.
func fileUnit(r fileRead) decisiontrace.Unit {
	u := decisiontrace.Unit{Partial: r.partial, Heuristic: r.heuristic}
	switch {
	case r.skill != nil && r.skillFile == "SKILL.md":
		u.Kind, u.Origin, u.Version = decisiontrace.KindSkillBody, r.skill.Name, r.skill.TreeID
	case r.skill != nil:
		u.Kind, u.Origin, u.Version = decisiontrace.KindSkillFile, r.skill.Name+"/"+r.skillFile, r.blob
	default:
		u.Kind, u.Origin, u.Repo, u.Version = fileKind(r.path), r.path, r.repo, r.blob
	}
	if !decisiontrace.ValidPath(u.Origin) {
		u.Origin = ""
	}
	return u
}

// place numbers a step's units against the lane's last listing: a delta
// when the request is the previous one plus a suffix, a full listing
// otherwise, each unit seen before keeping its ordinal either way.
func (lt *laneTrace) place(units []tracedUnit, segmented bool) (entered []decisiontrace.Unit, left []int, rebased bool) {
	var messages []string
	for _, u := range units {
		if u.message {
			messages = append(messages, u.identity)
		}
	}
	prev := lt.prev
	rebased = prev == nil || !lt.chained || !segmented || len(prev.messages) > len(messages) || !slices.Equal(prev.messages, messages[:len(prev.messages)])
	next := &listing{ordinals: make(map[string]int, len(units)), messages: messages}
	for _, u := range units {
		ordinal, seen := 0, false
		if prev != nil {
			ordinal, seen = prev.ordinals[u.identity]
		}
		if !seen {
			lt.next++
			ordinal = lt.next
		}
		next.ordinals[u.identity] = ordinal
		u.unit.Ordinal = ordinal
		if rebased || !seen {
			entered = append(entered, u.unit)
		}
	}
	if !rebased {
		for identity, ordinal := range prev.ordinals {
			if _, kept := next.ordinals[identity]; !kept {
				left = append(left, ordinal)
			}
		}
		slices.Sort(left)
	}
	lt.chained = segmented
	if segmented {
		lt.prev = next
	}
	return entered, left, rebased
}

// manifest is a step's manifest, its units placed in the lane.
func (lt *laneTrace) manifest(stepID, lane string, d *stepDraft) decisiontrace.Manifest {
	m := decisiontrace.Manifest{
		StepID: stepID, Lane: lane, Index: d.step.index,
		Decision: decisiontrace.Normalize(d.calls, lt.env.workDir, sha256Hex),
		Response: d.response,
	}
	e := d.step.entry
	if e == nil {
		m.Capture = decisiontrace.CaptureMissing
		lt.chained = false
		return m
	}
	m.Capture = decisiontrace.CaptureRecorded
	m.ServerTools = e.ServerTools
	m.PayloadSHA256, m.PayloadBytes = e.SHA256, e.Bytes
	var units []tracedUnit
	if e.Segmented {
		units = lt.units(e)
	}
	m.Segmented = e.Segmented && len(units) <= decisiontrace.MaxUnitsPerStep
	if !m.Segmented {
		units = []tracedUnit{{unit: decisiontrace.Unit{Kind: decisiontrace.KindBackground, Origin: "request"}, identity: "request\x00" + e.SHA256}}
	}
	m.Entered, m.Left, m.Rebased = lt.place(units, m.Segmented)
	return m
}

// request is the request e describes, cut at its spans, on a turn that
// stores its requests: its layout as the manifest carries it and its
// segments. Both are nil when the turn does not store, when e labels no
// span, and when the spooled bytes are not the ones e describes: anything
// the runtime's user writes there is untrusted, and the step is then
// recorded with no layout.
func (lt *laneTrace) request(stepID string, e *traceEntry) ([]sandboxws.RequestPart, []ports.RequestSegment) {
	if lt.spool == nil || e == nil || !e.Segmented {
		return nil, nil
	}
	parts, segments, err := lt.cut(e)
	if err != nil {
		lt.env.log.Warn("pi: a step's request is not stored", "stepId", stepID, "error", err)
	}
	return parts, segments
}

func (lt *laneTrace) cut(e *traceEntry) ([]sandboxws.RequestPart, []ports.RequestSegment, error) {
	body, err := lt.spool.ReadSpool(e.N, e.Bytes)
	if err != nil {
		return nil, nil, err
	}
	spans := make([]decisiontrace.RequestSpan, len(e.Spans))
	for i, sp := range e.Spans {
		spans[i] = decisiontrace.RequestSpan{Kind: sp.Kind, Ref: sp.Ref, Start: sp.Start, End: sp.End}
	}
	layout, cut, err := decisiontrace.Cut(body, spans)
	if err != nil {
		return nil, nil, err
	}
	if layout.SHA256 != e.SHA256 {
		return nil, nil, errors.New("pi: the spooled request is not the one its entry describes")
	}
	parts := make([]sandboxws.RequestPart, len(layout.Parts))
	for i, p := range layout.Parts {
		parts[i] = sandboxws.RequestPart{Sha256: p.SHA256, Bytes: int(p.Bytes), Kind: p.Kind}
		if p.Ref != "" {
			parts[i].Ref = &p.Ref
		}
	}
	segments := make([]ports.RequestSegment, len(cut))
	for i, seg := range cut {
		segments[i] = ports.RequestSegment(seg)
	}
	return parts, segments, nil
}

// unsegmented is m with its units replaced by one background unit, a full
// listing, for a manifest too large to send whole.
func (lt *laneTrace) unsegmented(m decisiontrace.Manifest) decisiontrace.Manifest {
	lt.chained = false
	lt.next++
	m.Segmented, m.Rebased, m.Left = false, true, nil
	m.Entered = []decisiontrace.Unit{{Ordinal: lt.next, Kind: decisiontrace.KindBackground, Origin: "request"}}
	return m
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// responseOf is what an ended assistant message said of itself: the model
// that answered (pi names it only when it is not the one asked), the
// effort the provider applied, why it stopped, and whether the provider
// reported transforming its input (a diagnostic).
func responseOf(m message) decisiontrace.Response {
	model := m.ResponseModel
	if model == "" {
		model = m.Model
	}
	r := decisiontrace.Response{Model: model, Effort: m.ProviderThinkingLevel, StopReason: m.StopReason}
	for _, f := range []*string{&r.Model, &r.Effort, &r.StopReason} {
		if !responseField.MatchString(*f) {
			*f = ""
		}
	}
	for _, d := range m.Diagnostics {
		if strings.HasSuffix(d.Type, "_input_transformations") {
			r.InputTransformed = true
		}
	}
	return r
}

// callsOf are an assistant message's tool calls, as the decision reads
// them.
func callsOf(blocks []block) []decisiontrace.Call {
	var calls []decisiontrace.Call
	for _, b := range blocks {
		if b.Type == "toolCall" {
			calls = append(calls, decisiontrace.Call{Tool: b.Name, Input: b.Arguments})
		}
	}
	return calls
}

// emitManifest sends a finished step's manifest, after its step_finish;
// the caller holds mu. One too large to send, or that does not validate,
// goes as one unsegmented unit; one that still does not validate (a
// decision over its bound) is not sent, as the control plane would refuse
// it, and the turn goes on. On a turn that stores its requests the step's
// segments go before it, and it carries their layout, unless the layout
// makes it too large: the manifest is worth more than the stored request.
func (ts *turnState) emitManifest(messageID string, d *stepDraft) {
	if ts.trace == nil || d == nil {
		return
	}
	lane := ""
	if ts.parent != nil {
		lane = ts.subTaskID
	}
	m := ts.trace.manifest(messageID+".s", lane, d)
	payload := wireManifest(m, messageID, ts.cmd.SessionId, ts.cmd.Gen)
	if data, err := json.Marshal(payload); err != nil || len(data) > maxManifestBytes || m.Validate() != nil {
		m = ts.trace.unsegmented(m)
		payload = wireManifest(m, messageID, ts.cmd.SessionId, ts.cmd.Gen)
		if m.Validate() != nil {
			return
		}
	}
	if parts, segments := ts.trace.request(m.StepID, d.step.entry); parts != nil {
		payload.RequestParts = parts
		if data, err := json.Marshal(payload); err != nil || len(data) > maxManifestBytes {
			ts.trace.env.log.Warn("pi: a step's request is not stored: its manifest would be too large", "stepId", m.StepID, "parts", len(parts))
			payload.RequestParts = nil
		} else {
			ts.emit(ports.RequestSegments{PromptMessageID: ts.cmd.MessageId, Segments: segments})
		}
	}
	ts.emit(payload)
}

// wireManifest is m as the step_manifest event carries it.
func wireManifest(m decisiontrace.Manifest, messageID, sessionID string, gen int) sandboxws.StepManifest {
	out := sandboxws.StepManifest{
		Type: "step_manifest", MessageId: messageID, SessionId: sessionID, Gen: gen,
		StepId: m.StepID, Index: m.Index, Capture: string(m.Capture), Segmented: m.Segmented, Rebased: m.Rebased,
		Entered: make([]sandboxws.TraceUnit, len(m.Entered)), Left: slices.Clone(m.Left),
		Decision:      make([]sandboxws.TraceAction, len(m.Decision.Actions)),
		ResponseModel: sandboxws.StepManifestResponseModel(nonEmpty(m.Response.Model)),
		Effort:        sandboxws.StepManifestEffort(nonEmpty(m.Response.Effort)),
		StopReason:    sandboxws.StepManifestStopReason(nonEmpty(m.Response.StopReason)),
		PayloadSha256: sandboxws.StepManifestPayloadSha256(nonEmpty(m.PayloadSHA256)),
	}
	if out.Left == nil {
		out.Left = []int{}
	}
	out.InputTransformed = trueOnly(m.Response.InputTransformed)
	out.ServerTools = trueOnly(m.ServerTools)
	if m.PayloadSHA256 != "" {
		n := int(m.PayloadBytes)
		out.PayloadBytes = &n
	}
	for i, u := range m.Entered {
		out.Entered[i] = sandboxws.TraceUnit{
			Ordinal: u.Ordinal, Kind: string(u.Kind), Origin: nonEmpty(u.Origin), Repo: nonEmpty(u.Repo),
			Version: nonEmpty(u.Version), Partial: trueOnly(u.Partial), Heuristic: trueOnly(u.Heuristic),
		}
	}
	for i, a := range m.Decision.Actions {
		out.Decision[i] = sandboxws.TraceAction{
			Class: string(a.Class), Path: nonEmpty(a.Path), Program: nonEmpty(a.Program), Tool: nonEmpty(a.Tool),
			Heuristic: trueOnly(a.Heuristic), Digest: nonEmpty(a.Digest),
		}
	}
	return out
}

func trueOnly(b bool) *bool {
	if !b {
		return nil
	}
	return &b
}
