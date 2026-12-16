package opencodelive

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// TestReadOnlyOverlay: after production's review sub-agents are merged,
// every agent the overlay names, OpenCode's own included, and the top
// level withhold the five tools; the bench's server is the one MCP
// server; production's sub-agents keep what production gives them.
func TestReadOnlyOverlay(t *testing.T) {
	// The read-only profile's tools, as the owner's decision names them.
	readOnly := []string{"bash", "edit", "write", "patch", "webfetch"}
	if !reflect.DeepEqual(DeniedTools, readOnly) {
		t.Fatalf("DeniedTools = %v, want %v", DeniedTools, readOnly)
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
	check := func(where string, obj map[string]any) {
		tools, _ := obj["tools"].(map[string]any)
		perm, _ := obj["permission"].(map[string]any)
		for _, tool := range readOnly {
			if tools[tool] != false {
				t.Errorf("%s: tools.%s = %v, want false", where, tool, tools[tool])
			}
		}
		for _, p := range []string{"bash", "webfetch"} {
			if perm[p] != "deny" {
				t.Errorf("%s: permission.%s = %v, want deny", where, p, perm[p])
			}
		}
		switch edit := perm["edit"].(type) {
		case string:
			if edit != "deny" {
				t.Errorf("%s: permission.edit = %q, want deny", where, edit)
			}
		case map[string]any:
			if len(edit) != 1 || edit["*"] != "deny" {
				t.Errorf("%s: permission.edit = %v, want every pattern denied", where, edit)
			}
		default:
			t.Errorf("%s: permission.edit = %v, want deny", where, perm["edit"])
		}
	}
	check("the top level", doc)
	for _, name := range names {
		entry, _ := agents[name].(map[string]any)
		check("agent "+name, entry)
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
