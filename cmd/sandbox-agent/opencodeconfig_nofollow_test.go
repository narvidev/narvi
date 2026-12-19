package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
)

const outsideConfigBytes = `{"outside":"never read or written through a link"}`

// outsideConfig is a directory outside the workspace and the runtime's
// home, holding opencode/opencode.json, whose bytes a test checks never
// change.
func outsideConfig(t *testing.T) (dir, file string) {
	t.Helper()
	dir = t.TempDir()
	file = filepath.Join(dir, "opencode", "opencode.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(outsideConfigBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, file
}

func assertOutsideConfigUnchanged(t *testing.T, dir, file string) {
	t.Helper()
	if got, err := os.ReadFile(file); err != nil || string(got) != outsideConfigBytes {
		t.Errorf("the file outside is %q (%v), want it unchanged", got, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "opencode")); len(entries) != 1 {
		t.Errorf("the directory outside holds %d entries, want only its own file", len(entries))
	}
}

// TestMergeWorkspaceOpenCodeConfig: the workspace's opencode.json is read
// (none is an empty document), merged and written back as a regular file;
// a link at its name is neither read nor written through, so the merge is
// skipped with an error and the link's target keeps its bytes; a merge
// that fails writes nothing.
func TestMergeWorkspaceOpenCodeConfig(t *testing.T) {
	merged := []byte(`{"merged":true}`)
	mergeErr := errors.New("merge refused")
	cases := []struct {
		name         string
		prepare      func(t *testing.T, workspace, outsideFile string)
		merge        func([]byte) ([]byte, error)
		wantExisting string
		wantErr      bool
		wantFile     string
	}{
		{name: "no opencode.json yet", prepare: func(*testing.T, string, string) {}, wantFile: string(merged)},
		{name: "an earlier opencode.json", prepare: func(t *testing.T, workspace, _ string) {
			if err := os.WriteFile(filepath.Join(workspace, "opencode.json"), []byte(`{"earlier":true}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}, wantExisting: `{"earlier":true}`, wantFile: string(merged)},
		{name: "a link at its name", prepare: func(t *testing.T, workspace, outsideFile string) {
			if err := os.Symlink(outsideFile, filepath.Join(workspace, "opencode.json")); err != nil {
				t.Fatal(err)
			}
		}, wantErr: true},
		{name: "a merge that fails", prepare: func(t *testing.T, workspace, _ string) {
			if err := os.WriteFile(filepath.Join(workspace, "opencode.json"), []byte(`{"earlier":true}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}, merge: func([]byte) ([]byte, error) { return nil, mergeErr }, wantErr: true, wantFile: `{"earlier":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			outsideDir, outsideFile := outsideConfig(t)
			tc.prepare(t, workspace, outsideFile)

			var sawExisting string
			merge := tc.merge
			if merge == nil {
				merge = func(existing []byte) ([]byte, error) {
					sawExisting = string(existing)
					return merged, nil
				}
			}
			err := mergeWorkspaceOpenCodeConfig(workspace, merge)
			if (err != nil) != tc.wantErr {
				t.Fatalf("mergeWorkspaceOpenCodeConfig = %v, want an error: %v", err, tc.wantErr)
			}
			if sawExisting != tc.wantExisting {
				t.Errorf("merge saw %q, want %q", sawExisting, tc.wantExisting)
			}
			if tc.wantFile != "" {
				path := filepath.Join(workspace, "opencode.json")
				info, err := os.Lstat(path)
				if err != nil || !info.Mode().IsRegular() {
					t.Fatalf("opencode.json: %v, %v; want a regular file", info, err)
				}
				if got, _ := os.ReadFile(path); string(got) != tc.wantFile {
					t.Errorf("opencode.json = %q, want %q", got, tc.wantFile)
				}
			}
			assertOutsideConfigUnchanged(t, outsideDir, outsideFile)
		})
	}
}

// TestApplyOpenCodeConfig_GlobalDocumentFollowsNoLinkUnderTheHome: the
// global document under the runtime's home is written, or removed when
// the control plane has none, without following a link there: a link at
// the document's name is replaced, or removed itself; a link at a
// directory on the way is refused; and nothing outside the home changes.
func TestApplyOpenCodeConfig_GlobalDocumentFollowsNoLinkUnderTheHome(t *testing.T) {
	doc := []byte(`{"global":true}`)
	cases := []struct {
		name     string
		global   []byte
		prepare  func(t *testing.T, home, outsideDir, outsideFile string)
		wantFile string
		wantGone bool
	}{
		{name: "write: a link at the document's name is replaced", global: doc, prepare: func(t *testing.T, home, _, outsideFile string) {
			mustSymlink(t, outsideFile, filepath.Join(home, openCodeGlobalConfigRelPath))
		}, wantFile: string(doc)},
		{name: "write: .config is a link", global: doc, prepare: func(t *testing.T, home, outsideDir, _ string) {
			mustSymlink(t, outsideDir, filepath.Join(home, ".config"))
		}},
		{name: "remove: a link at the document's name is removed itself", prepare: func(t *testing.T, home, _, outsideFile string) {
			mustSymlink(t, outsideFile, filepath.Join(home, openCodeGlobalConfigRelPath))
		}, wantGone: true},
		{name: "remove: .config is a link", prepare: func(t *testing.T, home, outsideDir, _ string) {
			mustSymlink(t, outsideDir, filepath.Join(home, ".config"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			envConfigPath := filepath.Join(t.TempDir(), "opencode-environment-config.json")
			outsideDir, outsideFile := outsideConfig(t)
			tc.prepare(t, home, outsideDir, outsideFile)

			applyOpenCodeConfig(credentials.OpenCodeConfigDelivery{Global: tc.global}, true, home, envConfigPath)

			path := filepath.Join(home, openCodeGlobalConfigRelPath)
			if tc.wantFile != "" {
				info, err := os.Lstat(path)
				if err != nil || !info.Mode().IsRegular() {
					t.Fatalf("the global document: %v, %v; want a regular file", info, err)
				}
				if got, _ := os.ReadFile(path); string(got) != tc.wantFile {
					t.Errorf("the global document = %q, want %q", got, tc.wantFile)
				}
			}
			if tc.wantGone {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("the link at the global document's name is still there: %v", err)
				}
			}
			assertOutsideConfigUnchanged(t, outsideDir, outsideFile)
		})
	}
}

func mustSymlink(t *testing.T, target, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}
