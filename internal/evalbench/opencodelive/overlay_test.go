package opencodelive

import (
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// TestReadOnlyOverlay: after production's review sub-agents are merged,
// the top level and every agent the overlay names, OpenCode's own
// included, deny every permission and then allow the allowed tools only,
// less those production withholds from the agent; the named tools are
// off; no language server, no formatter; the bench's server is the one
// MCP server; production's sub-agents keep what production gives them.
func TestReadOnlyOverlay(t *testing.T) {
	// The read-only profile's tools, as the owner's review of the profile
	// names them.
	allowed := []string{"read", "grep", "glob", "list", "task", "todowrite", "todoread", "narvi_review_bench_http_request"}
	if !reflect.DeepEqual(AllowedTools, allowed) {
		t.Fatalf("AllowedTools = %v, want %v", AllowedTools, allowed)
	}
	for _, d := range []string{"bash", "edit", "write", "patch", "webfetch", "websearch", "codesearch", "lsp", "batch", "apply_patch", "skill", "question", "plan_enter", "plan_exit"} {
		if !slices.Contains(DeniedTools, d) {
			t.Errorf("DeniedTools does not name %s", d)
		}
	}
	raw, err := Overlay("openai/gpt-5.5", "anthropic/claude-sonnet-5", "http://127.0.0.1:4242/mcp")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	agents, _ := doc["agent"].(map[string]any)
	var names []string
	for name := range agents {
		names = append(names, name)
	}
	sort.Strings(names)
	want := []string{review.ArchitectureScribeAgentName, "build", review.CounterReviewerAgentName, "explore", review.FactCheckAgentName, "general", "plan"}
	sort.Strings(want)
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("agents %v, want %v", names, want)
	}
	check := func(where string, obj map[string]any, wantAllowed []string) {
		tools, _ := obj["tools"].(map[string]any)
		perm, _ := obj["permission"].(map[string]any)
		for _, tool := range DeniedTools {
			if tools[tool] != false {
				t.Errorf("%s: tools.%s = %v, want false", where, tool, tools[tool])
			}
		}
		if perm["*"] != "deny" {
			t.Errorf("%s: permission[*] = %v, want deny", where, perm["*"])
		}
		var gotAllowed []string
		for name, action := range perm {
			switch {
			case name == "*":
			case action == "allow":
				gotAllowed = append(gotAllowed, name)
			case name == "edit":
				if m, ok := action.(map[string]any); !ok || len(m) != 1 || m["*"] != "deny" {
					t.Errorf("%s: permission.edit = %v, want production's deny", where, action)
				}
			default:
				t.Errorf("%s: permission.%s = %v", where, name, action)
			}
		}
		sort.Strings(gotAllowed)
		w := append([]string(nil), wantAllowed...)
		sort.Strings(w)
		if !reflect.DeepEqual(gotAllowed, w) {
			t.Errorf("%s: allows %v, want %v", where, gotAllowed, w)
		}
	}
	check("the top level", doc, AllowedTools)
	for _, name := range names {
		entry, _ := agents[name].(map[string]any)
		wantAllowed := AllowedTools
		if name == review.FactCheckAgentName {
			// Production gives fact-check no tool access: none of the
			// reading tools, no task, and no shell, so no request tool.
			wantAllowed = []string{"todowrite", "todoread"}
		}
		check("agent "+name, entry, wantAllowed)
	}
	// The runtime reads a permission map in its order, the last matching
	// rule deciding: the deny of everything comes first.
	for _, obj := range []string{`"permission": {`} {
		i := strings.Index(string(raw), obj)
		star, read := strings.Index(string(raw[i:]), `"*": "deny"`), strings.Index(string(raw[i:]), `"read": "allow"`)
		if star < 0 || read < 0 || star > read {
			t.Errorf("the first permission map does not deny everything before its allows")
		}
	}
	if doc["lsp"] != false || doc["formatter"] != false || doc["snapshot"] != false {
		t.Errorf("lsp = %v, formatter = %v, snapshot = %v, want all false", doc["lsp"], doc["formatter"], doc["snapshot"])
	}

	mcp, _ := doc["mcp"].(map[string]any)
	if len(mcp) != 1 {
		t.Fatalf("mcp = %v, want the bench's server alone", mcp)
	}
	server, _ := mcp[MCPServerName].(map[string]any)
	if server["type"] != "remote" || server["url"] != "http://127.0.0.1:4242/mcp" || server["enabled"] != true {
		t.Errorf("the bench's MCP server = %v", server)
	}
	if doc["small_model"] != "anthropic/claude-sonnet-5" {
		t.Errorf("small_model = %v", doc["small_model"])
	}

	counter, _ := agents[review.CounterReviewerAgentName].(map[string]any)
	if counter["model"] != "openai/gpt-5.5" || counter["mode"] != "subagent" {
		t.Errorf("counter-reviewer = %v, want production's entry with its model", counter)
	}
	factCheck, _ := agents[review.FactCheckAgentName].(map[string]any)
	if tools, _ := factCheck["tools"].(map[string]any); tools["read"] != false || tools["task"] != false {
		t.Errorf("fact-check tools = %v, want production's no-tool access kept", tools)
	}

	light, err := Overlay("", "anthropic/claude-sonnet-5", "http://127.0.0.1:4242/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(light), "gpt-5.5") {
		t.Error("an overlay with no counter-reviewer model still names one")
	}
}

// TestProfile is the hashed text: the overlay with fixed placeholders and
// the tool's name, description and schema, the same bytes every time.
func TestProfile(t *testing.T) {
	a, err := Profile()
	if err != nil {
		t.Fatal(err)
	}
	b, err := Profile()
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("Profile() renders different bytes on two calls")
	}
	for _, want := range []string{MCPServerName + "_" + ToolName, ToolDescription, ToolInputSchema, `"small_model": "provider/small-model"`} {
		if !strings.Contains(a, want) {
			t.Errorf("Profile() does not hold %q", want)
		}
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(ToolInputSchema), &schema); err != nil {
		t.Errorf("ToolInputSchema is not JSON: %v", err)
	}
}
