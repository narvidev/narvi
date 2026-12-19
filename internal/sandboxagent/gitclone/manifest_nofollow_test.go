package gitclone_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
)

// TestWriteAgentsManifest_ReplacesWhateverHasItsName: AGENTS.md is
// written as a regular file whatever entry had its name -- none, a file,
// or a link, whose target keeps its bytes and gets no new sibling.
func TestWriteAgentsManifest_ReplacesWhateverHasItsName(t *testing.T) {
	const outsideBytes = "outside the workspace\n"
	cases := []struct {
		name    string
		prepare func(t *testing.T, workspace, outsideFile string)
	}{
		{name: "nothing there", prepare: func(*testing.T, string, string) {}},
		{name: "an earlier AGENTS.md", prepare: func(t *testing.T, workspace, _ string) {
			if err := os.WriteFile(filepath.Join(workspace, "AGENTS.md"), []byte("earlier"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a link to a file outside the workspace", prepare: func(t *testing.T, workspace, outsideFile string) {
			if err := os.Symlink(outsideFile, filepath.Join(workspace, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a link to a name outside the workspace that does not exist yet", prepare: func(t *testing.T, workspace, outsideFile string) {
			if err := os.Symlink(filepath.Join(filepath.Dir(outsideFile), "never-created"), filepath.Join(workspace, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workspace, outside := t.TempDir(), t.TempDir()
			outsideFile := filepath.Join(outside, "target")
			if err := os.WriteFile(outsideFile, []byte(outsideBytes), 0o644); err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, workspace, outsideFile)

			results := []gitclone.CloneResult{{Repo: sessionconfig.SessionConfigReposElem{Name: "app"}, Primary: true, Dir: filepath.Join(workspace, "app")}}
			if err := gitclone.WriteAgentsManifest(workspace, results, nil); err != nil {
				t.Fatalf("WriteAgentsManifest = %v, want nil", err)
			}

			path := filepath.Join(workspace, "AGENTS.md")
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("AGENTS.md: %v, %v; want a regular file", info, err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(got), "| app |") {
				t.Errorf("AGENTS.md = %q (%v), want the rendered manifest", got, err)
			}
			if b, err := os.ReadFile(outsideFile); err != nil || string(b) != outsideBytes {
				t.Errorf("the file outside the workspace is %q (%v), want it unchanged", b, err)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 1 {
				t.Errorf("the directory outside the workspace holds %d entries, want only its own file", len(entries))
			}
		})
	}
}
