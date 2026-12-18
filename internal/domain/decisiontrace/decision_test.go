package decisiontrace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func sha(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func call(tool string, input map[string]any) Call {
	b, err := json.Marshal(input)
	if err != nil {
		panic(err)
	}
	return Call{Tool: tool, Input: b}
}

func bash(cmd string) Call { return call("bash", map[string]any{"command": cmd}) }

const root = "/workspace"

func TestNormalize(t *testing.T) {
	tests := []struct {
		name  string
		calls []Call
		want  []Action
	}{
		{"no call is a response", nil, []Action{{Class: ClassRespond}}},
		{"read", []Call{call("read", map[string]any{"path": "a.md", "offset": 10, "limit": 5})}, []Action{{Class: ClassRead, Path: "a.md"}}},
		{"read made relative to the workspace", []Call{call("read", map[string]any{"path": "/workspace/repo/./docs/x.md"})}, []Action{{Class: ClassRead, Path: "repo/docs/x.md"}}},
		{"read outside the workspace kept absolute", []Call{call("read", map[string]any{"path": "/etc/hosts"})}, []Action{{Class: ClassRead, Path: "/etc/hosts"}}},
		{"cat is a heuristic read", []Call{bash("cat a.md")}, []Action{{Class: ClassRead, Path: "a.md", Heuristic: true}}},
		{"cat of two files reads both", []Call{bash("cat -n a.md 'b c.md'")}, []Action{{Class: ClassRead, Path: "a.md", Heuristic: true}, {Class: ClassRead, Path: "b c.md", Heuristic: true}}},
		{"head with a count", []Call{bash("head -n 20 a.md")}, []Action{{Class: ClassRead, Path: "a.md", Heuristic: true}}},
		{"tail with a short count", []Call{bash("tail -5 a.md")}, []Action{{Class: ClassRead, Path: "a.md", Heuristic: true}}},
		{"sed -n range", []Call{bash("sed -n '1,80p' a.md")}, []Action{{Class: ClassRead, Path: "a.md", Heuristic: true}}},
		{"git show ref:path", []Call{bash("git show HEAD:docs/adr/0001-x.md")}, []Action{{Class: ClassRead, Path: "docs/adr/0001-x.md", Heuristic: true}}},
		{"cd then cat", []Call{bash("cd repo && cat x.md")}, []Action{{Class: ClassRead, Path: "repo/x.md", Heuristic: true}}},
		{"a pipe is an execution", []Call{bash("cat a.md | grep x")}, []Action{{Class: ClassExecute, Program: "cat", Digest: sha("cat a.md | grep x")}}},
		{"a redirection is an execution", []Call{bash("cat > out.md")}, []Action{{Class: ClassExecute, Program: "cat", Digest: sha("cat > out.md")}}},
		{"cat of stdin is an execution", []Call{bash("cat -")}, []Action{{Class: ClassExecute, Program: "cat", Digest: sha("cat -")}}},
		{"a glob is an execution", []Call{bash("cat *.md")}, []Action{{Class: ClassExecute, Program: "cat", Digest: sha("cat *.md")}}},
		{"sed that edits is an execution", []Call{bash("sed -i 's/a/b/' a.md")}, []Action{{Class: ClassExecute, Program: "sed", Digest: sha("sed -i 's/a/b/' a.md")}}},
		{"an execution's blanks collapse", []Call{bash("  go   test ./... ")}, []Action{{Class: ClassExecute, Program: "go", Digest: sha("go test ./...")}}},
		{"environment assignments skipped", []Call{bash("FOO=1 env BAR=2 make build")}, []Action{{Class: ClassExecute, Program: "make", Digest: sha("FOO=1 env BAR=2 make build")}}},
		{"cd skipped for the program", []Call{bash("cd repo && npm test")}, []Action{{Class: ClassExecute, Program: "npm", Digest: sha("cd repo && npm test")}}},
		{"a script's base name", []Call{bash("./scripts/run.sh --fast")}, []Action{{Class: ClassExecute, Program: "run.sh", Digest: sha("./scripts/run.sh --fast")}}},
		{"an unnamable program", []Call{bash("été")}, []Action{{Class: ClassExecute, Program: OtherName, Digest: sha("été")}}},
		{"edit", []Call{call("edit", map[string]any{"path": "a.go", "edits": []map[string]string{{"oldText": "x", "newText": "y"}}})}, []Action{{Class: ClassEdit, Path: "a.go", Digest: sha("x\x00y\x00")}}},
		{"write", []Call{call("write", map[string]any{"path": "a.go", "content": "package a"})}, []Action{{Class: ClassWrite, Path: "a.go", Digest: sha("package a")}}},
		{"grep", []Call{call("grep", map[string]any{"pattern": "TODO", "path": "src", "glob": "*.go"})}, []Action{{Class: ClassSearch, Path: "src", Digest: sha("TODO\x00*.go")}}},
		{"grep with no path searches the workspace", []Call{call("grep", map[string]any{"pattern": "TODO"})}, []Action{{Class: ClassSearch, Path: ".", Digest: sha("TODO\x00")}}},
		{"find", []Call{call("find", map[string]any{"pattern": "*.md"})}, []Action{{Class: ClassSearch, Path: ".", Digest: sha("*.md")}}},
		{"ls", []Call{call("ls", map[string]any{"path": "docs"})}, []Action{{Class: ClassList, Path: "docs"}}},
		{"a sub-agent", []Call{call("narvi_task", map[string]any{"type": "explore", "description": "d", "prompt": "look"})}, []Action{{Class: ClassDelegate, Tool: "explore", Digest: sha("look")}}},
		{"another tool", []Call{call("custom", map[string]any{"b": 1, "a": 2})}, []Action{{Class: ClassOther, Tool: "custom", Digest: sha(`{"a":2,"b":1}`)}}},
		{"a tool name that is not a name", []Call{call("my tool", map[string]any{})}, []Action{{Class: ClassOther, Tool: OtherName, Digest: sha(`{}`)}}},
		{"input that is not an object", []Call{{Tool: "read", Input: json.RawMessage(`[1]`)}}, []Action{{Class: ClassOther, Tool: "read", Digest: sha(`[1]`)}}},
		{"a read missing its path", []Call{call("read", map[string]any{"offset": 1})}, []Action{{Class: ClassOther, Tool: "read", Digest: sha(`{"offset":1}`)}}},
		{"a path holding a control character is dropped", []Call{call("read", map[string]any{"path": "a\nb"})}, []Action{{Class: ClassRead}}},
		{"a path too long is dropped", []Call{call("read", map[string]any{"path": strings.Repeat("a", MaxPathBytes+1)})}, []Action{{Class: ClassRead}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Normalize(tt.calls, root, sha)
			want := Decision{Actions: tt.want}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("Normalize = %s\n want %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestEqual_Levels(t *testing.T) {
	edit := func(oldText, newText string) Call {
		return call("edit", map[string]any{"path": "a.go", "edits": []map[string]string{{"oldText": oldText, "newText": newText}}})
	}
	tests := []struct {
		name      string
		a, b      []Call
		exact     bool
		classOnly bool
	}{
		{"read equals cat", []Call{call("read", map[string]any{"path": "a.md"})}, []Call{bash("cat a.md")}, true, true},
		{"read equals sed -n", []Call{call("read", map[string]any{"path": "a.md"})}, []Call{bash("sed -n '1,80p' a.md")}, true, true},
		{"read equals git show", []Call{call("read", map[string]any{"path": "a.md"})}, []Call{bash("git show main:a.md")}, true, true},
		{"parallel calls are a set", []Call{bash("go test ./..."), call("read", map[string]any{"path": "a.md"})}, []Call{call("read", map[string]any{"path": "a.md"}), bash("go test ./...")}, true, true},
		{"two hunks of one file differ exactly, not by class", []Call{edit("x", "y")}, []Call{edit("x", "z")}, false, true},
		{"two files differ at both levels", []Call{call("read", map[string]any{"path": "a.md"})}, []Call{call("read", map[string]any{"path": "b.md"})}, false, false},
		{"one read is not two", []Call{call("read", map[string]any{"path": "a.md"})}, []Call{call("read", map[string]any{"path": "a.md"}), call("read", map[string]any{"path": "a.md"})}, false, false},
		{"a response is not a read", nil, []Call{call("read", map[string]any{"path": "a.md"})}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, b := Normalize(tt.a, root, sha), Normalize(tt.b, root, sha)
			if got := Equal(a, b, LevelExact); got != tt.exact {
				t.Errorf("exact = %v, want %v", got, tt.exact)
			}
			if got := Equal(a, b, LevelClass); got != tt.classOnly {
				t.Errorf("class = %v, want %v", got, tt.classOnly)
			}
		})
	}
}

// TestNormalize_NoTextInDecision plants a marker in every free text a call
// can carry and finds none in the decision: only digests and paths remain.
func TestNormalize_NoTextInDecision(t *testing.T) {
	const marker = "PLANTED-SECRET-7f3a"
	calls := []Call{
		bash("curl -H 'Authorization: " + marker + "' https://example.invalid"),
		call("edit", map[string]any{"path": "a.go", "edits": []map[string]string{{"oldText": marker, "newText": marker + "2"}}}),
		call("write", map[string]any{"path": "b.go", "content": marker}),
		call("grep", map[string]any{"pattern": marker}),
		call("find", map[string]any{"pattern": marker}),
		call("narvi_task", map[string]any{"type": "general", "description": "d", "prompt": marker}),
		call("custom", map[string]any{"token": marker}),
	}
	b, err := json.Marshal(Normalize(calls, root, sha))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), marker) {
		t.Fatalf("the decision carries the planted text: %s", b)
	}
}
