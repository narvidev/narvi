package opencodelive

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
)

// DeniedTools are the tools no agent of a live review holds (the
// read-only profile): no shell, no file write of any kind, no fetch. The
// reviewer reads the tree, searches it and spawns its sub-agents; the one
// request it makes goes through the bench's tool (ToolName).
var DeniedTools = []string{"bash", "edit", "write", "patch", "webfetch"}

// nativeAgents are OpenCode's own agents a review could run as or spawn:
// the overlay denies the tools to each by name, beside the denial for
// every agent, and the profile check reads every agent the running binary
// holds, these and any other.
var nativeAgents = []string{"build", "plan", "general", "explore"}

// MCPServerName is the name the overlay gives the bench's MCP server;
// OpenCode names its tool MCPServerName + "_" + ToolName.
const MCPServerName = "narvi_review_bench"

// ToolName is the request tool's name.
const ToolName = "http_request"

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
// the read-only profile: every DeniedTools entry withheld from every
// agent (for all agents at the top level, and by name for each review
// sub-agent and each of OpenCode's own agents), the bench's MCP server
// at mcpURL as the only one, and smallModel as the model OpenCode's own
// side calls (session titles) use, so they run on a model the target
// names rather than one it does not price.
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
		denyAll(entry)
	}
	denyAll(doc)
	doc["mcp"] = map[string]any{
		MCPServerName: map[string]any{"type": "remote", "url": mcpURL, "enabled": true},
	}
	doc["small_model"] = smallModel
	return json.MarshalIndent(doc, "", "  ")
}

// denyAll withholds every DeniedTools entry in one configuration object,
// the top level or an agent's: each tool off in its "tools" map (each
// becomes a deny rule on the running binary, reviewsubagents.go's point
// 3; write and patch become an "edit" rule, the permission they share),
// and "edit", "bash" and "webfetch" denied in its "permission" map,
// keeping an edit rule already there (the review sub-agents deny edit
// for every pattern).
func denyAll(obj map[string]any) {
	tools, _ := obj["tools"].(map[string]any)
	if tools == nil {
		tools = map[string]any{}
	}
	for _, t := range DeniedTools {
		tools[t] = false
	}
	obj["tools"] = tools
	perm, _ := obj["permission"].(map[string]any)
	if perm == nil {
		perm = map[string]any{}
	}
	if _, ok := perm["edit"]; !ok {
		perm["edit"] = "deny"
	}
	perm["bash"] = "deny"
	perm["webfetch"] = "deny"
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
