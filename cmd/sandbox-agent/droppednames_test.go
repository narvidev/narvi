package main

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/automation"
	"github.com/narvidev/narvi/internal/domain/sandboxsecret"
	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
)

// TestDropRefusedNames: a stored variable whose name is refused is removed
// and said in AGENTS.md by its name, on one line, with the provider the name
// is reserved for when there is one, never its value; every other variable
// is kept, with no note.
func TestDropRefusedNames(t *testing.T) {
	t.Parallel()
	const value = "stored-value"
	for _, tc := range []struct {
		name     string
		kind     string
		validate func(string) error
		vars     []string
		kept     []string
		// want is, per note in order, what it holds.
		want [][]string
	}{
		{name: "nothing stored", kind: droppedSandboxSecret, validate: sandboxsecret.ValidateName},
		{name: "ordinary names", kind: droppedSandboxSecret, validate: sandboxsecret.ValidateName, vars: []string{"DATABASE_URL", "ZAI_API_KEY"}, kept: []string{"DATABASE_URL", "ZAI_API_KEY"}},
		{
			name: "sandbox secrets", kind: droppedSandboxSecret, validate: sandboxsecret.ValidateName,
			vars: []string{"HF_TOKEN", "DATABASE_URL", "GROQ_API_KEY", "PATH"}, kept: []string{"DATABASE_URL"},
			want: [][]string{{`sandbox secret "GROQ_API_KEY"`, "provider groq"}, {`sandbox secret "HF_TOKEN"`, "provider huggingface"}, {`sandbox secret "PATH"`, "reserved"}},
		},
		{
			name: "an automation's variables, one whose name holds a line break", kind: droppedAutomationVar, validate: automation.ValidateEnvVarShapeAndReservation,
			vars: []string{"MISTRAL_API_KEY", "target_env", "A\n## Heading"}, kept: []string{"target_env"},
			want: [][]string{{`automation variable "A\n## Heading"`}, {`automation variable "MISTRAL_API_KEY"`, "provider mistral"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			vars := map[string]string{}
			for _, name := range tc.vars {
				vars[name] = value
			}
			notes := dropRefusedNames(tc.kind, vars, tc.validate)
			if got := slices.Sorted(maps.Keys(vars)); !slices.Equal(got, tc.kept) {
				t.Errorf("kept %q, want %q", got, tc.kept)
			}
			if len(notes) != len(tc.want) {
				t.Fatalf("notes = %q, want %d", notes, len(tc.want))
			}
			manifest := gitclone.RenderAgentsManifest(nil, notes)
			for i, note := range notes {
				for _, w := range append(tc.want[i], "not given to this session") {
					if !strings.Contains(note, w) {
						t.Errorf("note %q does not hold %q", note, w)
					}
				}
				if strings.Contains(note, value) || strings.Contains(note, "\n") || !strings.Contains(manifest, "\n- "+note+"\n") {
					t.Errorf("note %q holds the value or a line break, or is not a line of the manifest", note)
				}
			}
		})
	}
}

// TestCloudIdentityNameNotes: a generic binding publishing its token's path
// under a refused name is noted, and only that one: another generic binding,
// another kind's fixed variables, and parameters that do not read are not.
func TestCloudIdentityNameNotes(t *testing.T) {
	t.Parallel()
	binding := func(kind, params string) credentials.CloudIdentityConfigBinding {
		return credentials.CloudIdentityConfigBinding{Kind: kind, Audience: "aud", Params: json.RawMessage(params)}
	}
	notes := cloudIdentityNameNotes([]credentials.CloudIdentityConfigBinding{
		binding("aws", `{"roleArn":"arn:aws:iam::123456789012:role/narvi","envVar":"HF_TOKEN"}`),
		binding("generic", `{"envVar":"VAULT_TOKEN_PATH"}`),
		binding("generic", `{"envVar":"XAI_API_KEY"}`),
		binding("generic", `{`),
		binding("generic", `{}`),
	})
	if len(notes) != 1 || !strings.Contains(notes[0], `"XAI_API_KEY"`) || !strings.Contains(notes[0], "provider xai") {
		t.Errorf("notes = %q, want one naming XAI_API_KEY and xai", notes)
	}
}
