package influence

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

const workspace = "/workspace"

// laneStep is one step of testdata/lane.jsonl: a request cut by Narvi's
// extension and the manifest pi's adapter made of it
// (internal/adapters/outbound/pi, TestTrace_LaneForTheInfluenceMeasure).
type laneStep struct {
	SHA256   string                      `json:"sha256"`
	Body     json.RawMessage             `json:"body"`
	Spans    []decisiontrace.RequestSpan `json:"spans"`
	Delta    decisiontrace.Delta         `json:"delta"`
	Decision decisiontrace.Decision      `json:"decision"`
}

func readLane(t testing.TB) []laneStep {
	t.Helper()
	f, err := os.Open("testdata/lane.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var steps []laneStep
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var s laneStep
		if err := json.Unmarshal(lines.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(s.Body); hex.EncodeToString(sum[:]) != s.SHA256 {
			t.Fatalf("step %d does not hold the bytes it names", len(steps)+1)
		}
		steps = append(steps, s)
	}
	if lines.Err() != nil || len(steps) != 6 {
		t.Fatalf("%d steps, %v", len(steps), lines.Err())
	}
	return steps
}

func deltas(steps []laneStep) []decisiontrace.Delta {
	out := make([]decisiontrace.Delta, len(steps))
	for i, s := range steps {
		out[i] = s.Delta
	}
	return out
}

// placed is the lane's step n, from 1, with its units placed.
func placed(t testing.TB, steps []laneStep, n int) *Request {
	t.Helper()
	r, err := Place(steps[n-1].Body, steps[n-1].Spans, deltas(steps[:n]), workspace)
	if err != nil {
		t.Fatalf("step %d: %v", n, err)
	}
	return r
}

func (r *Request) holds(u Placed) string {
	var b strings.Builder
	for _, sp := range u.spans {
		b.Write(r.body[r.spans[sp].Start:r.spans[sp].End])
	}
	return b.String()
}

// TestPlace_EachUnitOnItsBytes reads, for each unit of each step, the bytes
// it was tied to: they hold the text planted in that unit, and no other's.
func TestPlace_EachUnitOnItsBytes(t *testing.T) {
	t.Parallel()
	steps := readLane(t)
	planted := map[string]string{
		"narvi_instructions instructions":    "NARVI-INSTRUCTIONS",
		"skill_listing tidy":                 "TIDY-LISTING",
		"skill_listing release":              "RELEASE-LISTING",
		"instruction_file repo/AGENTS.md":    "AGENTS-TEXT",
		"adr repo/docs/adr/0001-x.md":        "ADR-TEXT",
		"file repo/src/main.go":              "MAIN-TEXT",
		"skill_body tidy":                    "SKILL-TEXT",
		"tool_result read:toolu_d":           "NO-SUCH-FILE",
		"tool_result bash:toolu_f":           "TEST-OUTPUT",
		"tool_result edit:toolu_h":           "EDITED",
		"subagent_result narvi_task:toolu_e": "SUBAGENT-TEXT",
		"runtime_prompt update":              "UPDATED-SECTION",
		"background summary":                 "SUMMARY-TEXT",
		"assistant toolu_a":                  "toolu_a",
		"assistant toolu_g":                  "toolu_g",
		"tool_declarations bash":             "Run a command",
		"runtime_prompt cwd":                 "/workspace",
		"runtime_prompt skills":              "available_skills",
	}
	seen := map[string]bool{}
	for n := 1; n <= len(steps); n++ {
		r := placed(t, steps, n)
		listed := decisiontrace.Fold(deltas(steps[:n]))[n-1].Units
		if len(r.Units()) != len(listed) {
			t.Errorf("step %d: %d units placed, %d listed", n, len(r.Units()), len(listed))
		}
		for _, u := range r.Units() {
			name := string(u.Unit.Kind) + " " + strings.TrimPrefix(u.Unit.Repo+"/"+u.Unit.Origin, "/")
			i := slices.IndexFunc(listed, func(p decisiontrace.Present) bool { return p.Unit.Ordinal == u.Unit.Ordinal })
			if i < 0 || listed[i].EnteredAt != u.EnteredAt {
				t.Errorf("step %d: %s entered at %d, not as listed", n, name, u.EnteredAt)
			}
			text := r.holds(u)
			if want, ok := planted[name]; ok {
				seen[name] = true
				if !strings.Contains(text, want) {
					t.Errorf("step %d: %s is tied to %.80q", n, name, text)
				}
			}
			for other, marker := range planted {
				together := strings.HasPrefix(name, "adr") && strings.HasPrefix(other, "file") || strings.HasPrefix(name, "file") && strings.HasPrefix(other, "adr")
				if other != name && !together && strings.ToUpper(marker) == marker && strings.Contains(text, marker) {
					t.Errorf("step %d: %s holds %s's text", n, name, other)
				}
			}
		}
	}
	for name := range planted {
		if !seen[name] {
			t.Errorf("no step lists %s: nothing here places it", name)
		}
	}
}

// TestPlace_InTheRequestsOrder: once compacted, a request opens on a summary
// newer than what follows it, so its order is not its ordinals'.
func TestPlace_InTheRequestsOrder(t *testing.T) {
	t.Parallel()
	steps := readLane(t)
	units := placed(t, steps, 6).Units()
	if first, second := units[0], units[1]; first.Unit.Origin != "summary" || first.Unit.Ordinal <= second.Unit.Ordinal || first.EnteredAt != 6 || second.EnteredAt != 5 {
		t.Errorf("the compacted request opens on %+v, then %+v", first, second)
	}
}

// request builds a small request whose one call reads as args say, with the
// spans and the listing of a step after it.
func readingRequest(tool, args string, units ...decisiontrace.Unit) (body []byte, spans []decisiontrace.RequestSpan, lane []decisiontrace.Delta) {
	call := `{"type":"tool_use","id":"toolu_1","name":"` + tool + `","input":` + args + `}`
	result := `{"type":"tool_result","tool_use_id":"toolu_1","content":"TEXT"}`
	text := `{"messages":[{"role":"assistant","content":[` + call + `]},{"role":"user","content":[` + result + `]}]}`
	at := func(part string) (int64, int64) {
		i := strings.Index(text, part)
		return int64(i), int64(i + len(part))
	}
	callStart, callEnd := at(call)
	resultStart, resultEnd := at(result)
	entered := []decisiontrace.Unit{{Ordinal: 1, Kind: decisiontrace.KindAssistant, Origin: "toolu_1"}}
	for i, u := range units {
		u.Ordinal = i + 2
		entered = append(entered, u)
	}
	return []byte(text), []decisiontrace.RequestSpan{
		{Kind: "assistant", Ref: "toolu_1", Start: callStart, End: callEnd},
		{Kind: "tool_result", Ref: "toolu_1", Start: resultStart, End: resultEnd},
	}, []decisiontrace.Delta{{Index: 1, Rebased: true, Entered: entered}}
}

// TestPlace_FilesOfACall holds the files a call read to the units its result
// is listed as.
func TestPlace_FilesOfACall(t *testing.T) {
	t.Parallel()
	file := func(repo, origin string) decisiontrace.Unit {
		return decisiontrace.Unit{Kind: decisiontrace.KindFile, Repo: repo, Origin: origin}
	}
	for _, tt := range []struct {
		name, tool, args string
		units            []decisiontrace.Unit
		ok               bool
	}{
		{"a file of a repository", "read", `{"path":"repo/a.go"}`, []decisiontrace.Unit{file("repo", "a.go")}, true},
		{"by its absolute path", "read", `{"path":"/workspace/repo/a.go"}`, []decisiontrace.Unit{file("repo", "a.go")}, true},
		{"in no repository", "read", `{"path":"a.go"}`, []decisiontrace.Unit{file("", "a.go")}, true},
		{"outside the workspace", "read", `{"path":"/etc/hosts"}`, []decisiontrace.Unit{file("", "/etc/hosts")}, true},
		{"outside it, by a relative path", "read", `{"path":"../etc/hosts"}`, []decisiontrace.Unit{file("", "/etc/hosts")}, true},
		{"a path the manifest could not keep", "read", `{"path":"a.go"}`, []decisiontrace.Unit{file("", "")}, true},
		{"two files of one command", "bash", `{"command":"cat a.go b.go"}`, []decisiontrace.Unit{file("", "a.go"), file("", "b.go")}, true},
		{"under a directory the command enters", "bash", `{"command":"cd repo && git show HEAD:b.go"}`, []decisiontrace.Unit{file("repo", "b.go")}, true},
		{"a skill, named by the delivered set", "read", `{"path":"link/SKILL.md"}`, []decisiontrace.Unit{{Kind: decisiontrace.KindSkillBody, Origin: "tidy"}}, true},
		{"a result listed by its call", "read", `{"path":"a.go"}`, []decisiontrace.Unit{{Kind: decisiontrace.KindToolResult, Origin: "read:toolu_1"}}, true},

		{"another file", "read", `{"path":"a.go"}`, []decisiontrace.Unit{file("", "b.go")}, false},
		{"another repository", "read", `{"path":"repo/a.go"}`, []decisiontrace.Unit{file("other", "a.go")}, false},
		{"two files in the other order", "bash", `{"command":"cat a.go b.go"}`, []decisiontrace.Unit{file("", "b.go"), file("", "a.go")}, false},
		{"one unit for two files", "bash", `{"command":"cat a.go b.go"}`, []decisiontrace.Unit{file("", "a.go")}, false},
		{"two units for one file", "read", `{"path":"a.go"}`, []decisiontrace.Unit{file("", "a.go"), file("", "b.go")}, false},
		{"a file for a command that reads none", "bash", `{"command":"go test ./..."}`, []decisiontrace.Unit{file("", "a.go")}, false},
		{"a result listed by another call", "read", `{"path":"a.go"}`, []decisiontrace.Unit{{Kind: decisiontrace.KindToolResult, Origin: "read:toolu_2"}}, false},
		{"a result listed as a prompt", "read", `{"path":"a.go"}`, []decisiontrace.Unit{{Kind: decisiontrace.KindTurnPrompt}}, false},
		{"no unit", "read", `{"path":"a.go"}`, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body, spans, lane := readingRequest(tt.tool, tt.args, tt.units...)
			r, err := Place(body, spans, lane, workspace)
			var unplaced *UnplacedError
			if tt.ok && err != nil || !tt.ok && !errors.As(err, &unplaced) {
				t.Fatalf("%v, want ok %v", err, tt.ok)
			}
			if tt.ok && len(r.Units()) != 1+len(tt.units) {
				t.Errorf("%d units placed", len(r.Units()))
			}
		})
	}
}

// TestPlace_Refusals changes one thing of a lane that places, and expects no
// placing: a unit removed under another's name would be measured as it.
func TestPlace_Refusals(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		change func(s []laneStep) []laneStep
	}{
		{"no manifest", func([]laneStep) []laneStep { return nil }},
		{"no listing in full before it", func(s []laneStep) []laneStep { return s[1:] }},
		{"a step missing since", func(s []laneStep) []laneStep { return slices.Delete(s, 2, 3) }},
		{"a step missing since, though every unit has its bytes", func(s []laneStep) []laneStep {
			s[4].Delta.Index++
			return s
		}},
		{"a message under another kind", func(s []laneStep) []laneStep {
			s[4].Delta.Entered[0].Kind = decisiontrace.KindTurnPrompt
			return s
		}},
		{"a call under another id", func(s []laneStep) []laneStep {
			s[4].Delta.Entered[1].Origin = "toolu_x"
			return s
		}},
		{"two message units in the other order", func(s []laneStep) []laneStep {
			e := s[4].Delta.Entered
			e[1], e[2] = e[2], e[1]
			return s
		}},
		{"a message unit fewer", func(s []laneStep) []laneStep {
			s[4].Delta.Entered = s[4].Delta.Entered[:4]
			return s
		}},
		{"a message unit more", func(s []laneStep) []laneStep {
			s[4].Delta.Entered = append(s[4].Delta.Entered, decisiontrace.Unit{Ordinal: 90, Kind: decisiontrace.KindTurnPrompt})
			return s
		}},
		{"a message that left", func(s []laneStep) []laneStep {
			s[4].Delta.Left = []int{12}
			return s
		}},
		{"a skill listed under another name", func(s []laneStep) []laneStep {
			s[0].Delta.Entered[6].Origin = "other"
			return s
		}},
		{"a section more in the system text", func(s []laneStep) []laneStep {
			s[4].Delta.Entered = append(s[4].Delta.Entered, decisiontrace.Unit{Ordinal: 90, Kind: decisiontrace.KindSkillListing, Origin: "ghost"})
			return s
		}},
		{"spans out of order", func(s []laneStep) []laneStep {
			sp := s[4].Spans
			sp[1], sp[2] = sp[2], sp[1]
			return s
		}},
		{"a span past the end", func(s []laneStep) []laneStep {
			s[4].Spans[len(s[4].Spans)-1].End = int64(len(s[4].Body)) + 1
			return s
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			steps := readLane(t)[:5]
			body, spans := steps[4].Body, steps[4].Spans
			_, err := Place(body, spans, deltas(tt.change(steps)), workspace)
			var unplaced *UnplacedError
			if !errors.As(err, &unplaced) {
				t.Errorf("%v, want an *UnplacedError", err)
			}
		})
	}
	if _, err := Place([]byte("{"), nil, nil, workspace); err == nil {
		t.Error("a request that is not JSON is placed")
	}
}

// TestPlace_ASystemSectionThatChanged: a section whose version changed left
// under its old ordinal and entered under a new one.
func TestPlace_ASystemSectionThatChanged(t *testing.T) {
	t.Parallel()
	steps := readLane(t)[:2]
	steps[1].Delta.Left = []int{5}
	steps[1].Delta.Entered = append(steps[1].Delta.Entered, decisiontrace.Unit{Ordinal: 40, Kind: decisiontrace.KindNarviInstructions, Origin: "instructions"})
	for _, u := range placed(t, steps, 2).Units() {
		if u.Unit.Kind == decisiontrace.KindNarviInstructions && (u.Unit.Ordinal != 40 || u.EnteredAt != 2) {
			t.Errorf("the instructions are unit %d, entered at %d", u.Unit.Ordinal, u.EnteredAt)
		}
	}
}

// TestPlace_ASkillNoLongerListed: a system unit that left has no bytes to
// find.
func TestPlace_ASkillNoLongerListed(t *testing.T) {
	t.Parallel()
	steps := readLane(t)[:2]
	steps[1].Delta.Left = []int{8}
	steps[1].Spans = slices.DeleteFunc(steps[1].Spans, func(sp decisiontrace.RequestSpan) bool { return sp.Kind == "skill_listing" && sp.Ref == "release" })
	if got := names(placed(t, steps, 2).Candidates(Guidance)); slices.Contains(got, "skill_listing release") || !slices.Contains(got, "skill_listing tidy") {
		t.Errorf("candidates %q", got)
	}
}

// TestPlace_AResultWithNoUnit: every result is listed as one unit at least,
// so a list one short is refused, even when what it holds fits the results
// after.
func TestPlace_AResultWithNoUnit(t *testing.T) {
	t.Parallel()
	body := `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash","input":{"command":"go test"}},{"type":"tool_use","id":"t2","name":"read","input":{"path":"a.go"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"},{"type":"tool_result","tool_use_id":"t2","content":"package a"}]}]}`
	var spans []decisiontrace.RequestSpan
	for _, id := range []string{"t1", "t2"} {
		at := int64(strings.Index(body, `{"type":"tool_result","tool_use_id":"`+id))
		spans = append(spans, decisiontrace.RequestSpan{Kind: "tool_result", Ref: id, Start: at, End: at + int64(strings.Index(body[at:], "}")) + 1})
	}
	lane := func(units ...decisiontrace.Unit) []decisiontrace.Delta {
		return []decisiontrace.Delta{{Index: 1, Rebased: true, Entered: units}}
	}
	test := decisiontrace.Unit{Ordinal: 1, Kind: decisiontrace.KindToolResult, Origin: "bash:t1"}
	file := decisiontrace.Unit{Ordinal: 2, Kind: decisiontrace.KindFile, Origin: "a.go"}
	if _, err := Place([]byte(body), spans, lane(test, file), workspace); err != nil {
		t.Errorf("both listed: %v", err)
	}
	if _, err := Place([]byte(body), spans, lane(file), workspace); err == nil {
		t.Error("the first result has no unit, and the step was placed")
	}
}

// TestPlace_SectionsUpdatedInTheMessages: pi can update its sections more than
// once in a conversation, each update a message of its own.
func TestPlace_SectionsUpdatedInTheMessages(t *testing.T) {
	t.Parallel()
	body := `{"messages":[{"role":"system","content":"FIRST"},{"role":"system","content":"SECOND"}]}`
	var spans []decisiontrace.RequestSpan
	var entered []decisiontrace.Unit
	for i, text := range []string{`"FIRST"`, `"SECOND"`} {
		at := int64(strings.Index(body, text))
		spans = append(spans, decisiontrace.RequestSpan{Kind: "runtime_prompt", Ref: "update", Start: at, End: at + int64(len(text))})
		entered = append(entered, decisiontrace.Unit{Ordinal: i + 1, Kind: decisiontrace.KindRuntimePrompt, Origin: "update"})
	}
	r, err := Place([]byte(body), spans, []decisiontrace.Delta{{Index: 1, Rebased: true, Entered: entered}}, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if units := r.Units(); len(units) != 2 || r.holds(units[0]) != `"FIRST"` || r.holds(units[1]) != `"SECOND"` {
		t.Errorf("placed %+v", r.Units())
	}
}

func names(candidates []Candidate) []string {
	var out []string
	for _, c := range candidates {
		var units []string
		for _, u := range c.Units {
			units = append(units, fmt.Sprintf("%s %s", u.Unit.Kind, u.Unit.Origin))
		}
		out = append(out, strings.Join(units, " + "))
	}
	return out
}

func TestCandidates(t *testing.T) {
	t.Parallel()
	steps := readLane(t)
	const (
		agents       = "instruction_file AGENTS.md"
		together     = "adr docs/adr/0001-x.md + file src/main.go"
		body         = "skill_body tidy"
		instructions = "narvi_instructions instructions"
		tidy         = "skill_listing tidy"
		release      = "skill_listing release"
	)
	every := func(Placed) bool { return true }
	kind := func(k decisiontrace.UnitKind) func(Placed) bool {
		return func(u Placed) bool { return u.Unit.Kind == k }
	}
	for _, tt := range []struct {
		name   string
		step   int
		choose func(Placed) bool
		want   []string
	}{
		{"guidance alone before anything is read", 1, Guidance, []string{instructions, tidy, release}},
		{
			"guidance: a file read twice once, and the file its command read with it", 5, Guidance,
			[]string{agents + " + " + agents, together, body, instructions, tidy, release},
		},
		{"a file chosen brings the ADR read with it", 5, kind(decisiontrace.KindFile), []string{together}},
		{"tools' results, each its own", 5, kind(decisiontrace.KindToolResult), []string{"tool_result read:toolu_d", "tool_result bash:toolu_f"}},
		{
			"never a message, thinking, or what pi wrote", 5, every,
			[]string{agents + " + " + agents, together, body, "tool_result read:toolu_d", "subagent_result narvi_task:toolu_e", "tool_result bash:toolu_f", instructions, tidy, release},
		},
		{"in the request's order once compacted", 6, Guidance, []string{agents, instructions, tidy, release}},
		{"none chosen", 5, func(Placed) bool { return false }, nil},
	} {
		if got := names(placed(t, steps, tt.step).Candidates(tt.choose)); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// TestCandidates_OneVersionOnly: two versions of one file are two candidates,
// as are two reads whose version is not known.
func TestCandidates_OneVersionOnly(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		first, second string
		want          int
	}{
		{"one version", "v1", "v1", 1},
		{"two versions", "v1", "v2", 2},
		{"no version known", "", "", 2},
	} {
		steps := readLane(t)
		steps[1].Delta.Entered[4].Version, steps[4].Delta.Entered[2].Version = tt.first, tt.second
		got := placed(t, steps, 5).Candidates(func(u Placed) bool { return u.Unit.Kind == decisiontrace.KindInstructionFile })
		if len(got) != tt.want {
			t.Errorf("%s: %d candidates, want %d", tt.name, len(got), tt.want)
		}
	}
}
