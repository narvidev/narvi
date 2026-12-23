package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
)

// TestBuildPiAgentConfig: what a pi session is given of its two documents:
// their servers merged, an environment server replacing global's of its
// name; global's instructions first; a server whose secret the session
// lacks left out and warned of; a document this agent cannot read left out
// and warned of; a failed fetch nothing but its warning.
func TestBuildPiAgentConfig(t *testing.T) {
	const home = "/workspace/.narvi-runtime-home"
	tests := []struct {
		name             string
		global, env      string
		fetchOK          bool
		secrets          map[string]string
		wantServers      []string
		wantInstructions []string
		wantWarnings     []string // each a substring of one warning, in order
		wantInFile       string
		wantNotInFile    string
	}{
		{name: "the fetch failed", fetchOK: false, global: `{"instructions":["never read"]}`, wantWarnings: []string{"could not be fetched"}},
		{name: "neither document", fetchOK: true},
		{
			name: "both merged", fetchOK: true,
			global:           `{"mcpServers":{"docs":{"url":"https://g.test"},"shared":{"command":"global-cmd"}},"instructions":["global one","global two"]}`,
			env:              `{"mcpServers":{"shared":{"command":"env-cmd"}},"instructions":["environment"]}`,
			wantServers:      []string{"docs", "shared"},
			wantInstructions: []string{"global one", "global two", "environment"},
			wantInFile:       "env-cmd",
			wantNotInFile:    "global-cmd",
		},
		{
			name: "a missing secret leaves its server out", fetchOK: true,
			global:       `{"mcpServers":{"docs":{"url":"https://g.test","secretHeaders":{"Authorization":{"secret":"DOCS_TOKEN","prefix":"Bearer "}}},"gh":{"command":"gh-mcp","secretEnv":{"GITHUB_TOKEN":{"secret":"GH_PAT"}}}}}`,
			secrets:      map[string]string{"GH_PAT": "ghp"},
			wantServers:  []string{"gh"},
			wantWarnings: []string{`"docs"`},
		},
		{
			// MISTRAL_API_KEY became Mistral's key variable after the
			// document was stored: no session holds a secret of that name.
			name: "a secret name reserved since leaves its server out, not its document", fetchOK: true,
			global:           `{"mcpServers":{"docs":{"url":"https://g.test","secretHeaders":{"Authorization":{"secret":"MISTRAL_API_KEY"}}},"gh":{"command":"gh-mcp"}},"instructions":["kept"]}`,
			wantServers:      []string{"gh"},
			wantInstructions: []string{"kept"},
			wantWarnings:     []string{"names the sandbox secret MISTRAL_API_KEY, which no session is given: the name is reserved for the key of provider mistral"},
		},
		{
			name: "a document this agent cannot read", fetchOK: true,
			global:           `{"mcpServers":{"docs":{"url":"https://g.test","oauth":{}}},"instructions":["dropped with its document"]}`,
			env:              `{"instructions":["kept"]}`,
			wantInstructions: []string{"kept"},
			wantWarnings:     []string{"The global agent configuration document was left out"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			delivery := credentials.AgentConfigDelivery{}
			if tc.global != "" {
				delivery.Global = json.RawMessage(tc.global)
			}
			if tc.env != "" {
				delivery.Environment = json.RawMessage(tc.env)
			}
			got, err := buildPiAgentConfig(delivery, tc.fetchOK, tc.secrets, home)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.MCP.Servers, tc.wantServers) {
				t.Errorf("MCP servers = %v, want %v", got.MCP.Servers, tc.wantServers)
			}
			if (got.MCP.File != nil) != (len(tc.wantServers) > 0) {
				t.Errorf("MCP file = %s, want one exactly when a server is kept", got.MCP.File)
			}
			if !reflect.DeepEqual(got.Instructions, tc.wantInstructions) {
				t.Errorf("Instructions = %q, want %q", got.Instructions, tc.wantInstructions)
			}
			if len(got.Warnings) != len(tc.wantWarnings) {
				t.Fatalf("Warnings = %q, want %d", got.Warnings, len(tc.wantWarnings))
			}
			for i, w := range tc.wantWarnings {
				if !strings.Contains(got.Warnings[i], w) {
					t.Errorf("Warnings[%d] = %q, want it to hold %q", i, got.Warnings[i], w)
				}
			}
			if tc.wantInFile != "" && !strings.Contains(string(got.MCP.File), tc.wantInFile) {
				t.Errorf("the MCP file does not hold %q:\n%s", tc.wantInFile, got.MCP.File)
			}
			if tc.wantNotInFile != "" && strings.Contains(string(got.MCP.File), tc.wantNotInFile) {
				t.Errorf("the MCP file holds %q:\n%s", tc.wantNotInFile, got.MCP.File)
			}
		})
	}
}
