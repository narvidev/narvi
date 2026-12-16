package opencodelive

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
)

// MCPServerName is the name the overlay gives the bench's MCP server;
// OpenCode names its tool MCPServerName + "_" + ToolName.
const MCPServerName = "narvi_review_bench"

// ToolName is the request tool's name.
const ToolName = "http_request"

// BenchToolID is the name OpenCode gives the request tool, and the
// permission it decides it by.
const BenchToolID = MCPServerName + "_" + ToolName

// AllowedTools are the only tools an agent of a live review may hold
// (the read-only profile): it reads the tree, searches and lists it,
// keeps its to-do list, spawns its sub-agents, and makes the requests its
// instructions ask for through the bench's tool. Everything else is
// denied: no shell, no file write, no fetch or search beyond the tree,
// no language server, no question nobody answers. An agent production
// already withholds one of them from (fact-check holds none of the
// reading tools) keeps it withheld.
var AllowedTools = []string{"read", "grep", "glob", "list", "task", "todowrite", "todoread", BenchToolID}

// DeniedTools are tools the overlay also names as withheld, beside its
// denial of every tool not in AllowedTools: the ones that write, run,
// fetch, search beyond the tree, ask, or plan, which the pinned binary or
// a model's provider may offer.
var DeniedTools = []string{
	"apply_patch", "bash", "batch", "codesearch", "edit", "lsp", "multiedit", "patch",
	"plan_enter", "plan_exit", "question", "skill", "webfetch", "websearch", "write",
}

// nativeAgents are OpenCode's own agents a review could run as or spawn:
// the overlay restricts each by name, beside the restriction for every
// agent, and the profile check reads every agent the running binary
// holds, these and any other.
var nativeAgents = []string{"build", "plan", "general", "explore"}

// ToolDescription is what the reviewer reads about the request tool. The
// review prompt asks for HTTP requests and names curl as one way to make
// them; a live review has no shell, so this tool is how it makes them.
const ToolDescription = "Makes one HTTP request to this review's own local endpoints and returns the response's status and body. " +
	"Use it wherever your instructions ask you to make an HTTP request (they may suggest curl; this review has no shell): " +
	"the POST that posts your verdict, with the headers and JSON body the instructions give, and the GET of the cost-budget URL they name. " +
	"Any other method, URL or host is refused."

// ToolInputSchema is the request tool's input: the method, the URL, the
// headers and the body of the one request it makes.
const ToolInputSchema = `{"type":"object","properties":{` +
	`"method":{"type":"string","enum":["GET","POST"],"description":"The HTTP method."},` +
	`"url":{"type":"string","description":"The full URL, exactly as your instructions give it."},` +
	`"headers":{"type":"object","additionalProperties":{"type":"string"},"description":"Request headers, by name."},` +
	`"body":{"type":"string","description":"The request body, for a POST."}},` +
	`"required":["method","url"],"additionalProperties":false}`

// Overlay is the opencode.json a live review runs under: production's
// review sub-agents (opencode.MergeReviewSubAgentsConfig with
// counterReviewer, as sandbox-agent writes them for every session), then
// the read-only profile, at the top level and by name for each review
// sub-agent and each of OpenCode's own agents: every permission denied,
// then AllowedTools allowed (less what production withholds from the
// agent, and the bench's tool from one production gives no shell), and
// DeniedTools named off; no language server, no formatter, no snapshot
// of the workspace; the bench's MCP server at mcpURL as the only one;
// and smallModel as the model a side call OpenCode makes would run on
// (a case's session is created with a title, so none writes one), a
// model the target names rather than one it does not price.
func Overlay(counterReviewer, smallModel, mcpURL string) ([]byte, error) {
	merged, err := opencode.MergeReviewSubAgentsConfig(nil, counterReviewer)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(merged, &doc); err != nil {
		return nil, err
	}
	agents, ok := doc["agent"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("opencodelive: the review sub-agents configuration has no agent object")
	}
	for _, name := range nativeAgents {
		if _, ok := agents[name]; !ok {
			agents[name] = map[string]any{}
		}
	}
	names := make([]string, 0, len(agents))
	for name := range agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry, ok := agents[name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("opencodelive: agent %q is not an object", name)
		}
		readOnly(entry)
	}
	readOnly(doc)
	doc["mcp"] = map[string]any{
		MCPServerName: map[string]any{"type": "remote", "url": mcpURL, "enabled": true},
	}
	doc["small_model"] = smallModel
	doc["lsp"] = false
	doc["formatter"] = false
	doc["snapshot"] = false
	return json.MarshalIndent(doc, "", "  ")
}

// readOnly puts the read-only profile on one configuration object, the
// top level or an agent's. Its "permission" map denies every permission
// ("*", which the encoder writes first, so the runtime reads it before
// the allows: the last rule that matches decides) and allows each of
// AllowedTools the object's "tools" map does not already turn off; a
// rule already there (the review sub-agents deny edit for every pattern)
// is kept. Its "tools" map turns off every DeniedTools entry.
func readOnly(obj map[string]any) {
	tools, _ := obj["tools"].(map[string]any)
	if tools == nil {
		tools = map[string]any{}
	}
	withheld := map[string]bool{}
	for name, on := range tools {
		if on == false {
			withheld[name] = true
		}
	}
	for _, t := range DeniedTools {
		tools[t] = false
	}
	obj["tools"] = tools
	perm, _ := obj["permission"].(map[string]any)
	if perm == nil {
		perm = map[string]any{}
	}
	perm["*"] = "deny"
	// The bench's tool makes the requests a shell would: an agent
	// production gives no shell (fact-check) gets no tool either.
	if withheld["bash"] {
		withheld[BenchToolID] = true
	}
	for _, t := range AllowedTools {
		if !withheld[t] {
			perm[t] = "allow"
		}
	}
	obj["permission"] = perm
}

// Profile is the read-only profile as one text, for the prompts' hash
// (evals/prompt-hashes.json's live-opencode-profile entry): the overlay
// rendered with fixed placeholders for the values each run fills in, and
// the request tool's name, description and input schema. A change to any
// of them changes what a live reviewer reads or may do, so it moves the
// stamp, as a prompt change does.
func Profile() (string, error) {
	overlay, err := Overlay("provider/counter-reviewer-model", "provider/small-model", "http://127.0.0.1:0/mcp")
	if err != nil {
		return "", err
	}
	return string(overlay) + "\n" + MCPServerName + "_" + ToolName + "\n" + ToolDescription + "\n" + ToolInputSchema + "\n", nil
}
