package services_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/nofollow"
	"github.com/narvidev/narvi/internal/sandboxagent/services"
)

const validManifest = "services:\n  - name: web\n    cmd: pnpm dev\n    readiness: { port: 3000 }\n    criticality: primary\n"

// TestRead: a repo's .narvi/services.yml is read, parsed and validated; a
// repo without one (no repo, no .narvi, no file) has none, with no error;
// everything else is a real error, propagated rather than folded into
// "absent" (mirroring internal/sandboxagent/boot/hooks.go's own
// hookScriptPresent distinction): a .narvi that is a file, a manifest that
// does not validate, and any entry on the way that is not what it should
// be -- the file, .narvi or the repo itself a link, or the file a FIFO --
// which is refused without being read through.
func TestRead(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		prepare   func(t *testing.T, workspace, outside string)
		wantFound bool
		wantErr   bool
		wantIs    error
	}{
		{name: "a valid manifest", prepare: func(t *testing.T, workspace, _ string) {
			write(t, filepath.Join(workspace, "repo", ".narvi", "services.yml"), validManifest)
		}, wantFound: true},
		{name: "no repository", prepare: func(*testing.T, string, string) {}},
		{name: "no .narvi directory", prepare: func(t *testing.T, workspace, _ string) {
			write(t, filepath.Join(workspace, "repo", "README.md"), "x")
		}},
		{name: "no services.yml", prepare: func(t *testing.T, workspace, _ string) {
			write(t, filepath.Join(workspace, "repo", ".narvi", "other.yml"), "x")
		}},
		{name: ".narvi is a file", prepare: func(t *testing.T, workspace, _ string) {
			write(t, filepath.Join(workspace, "repo", ".narvi"), "not a directory")
		}, wantErr: true},
		{name: "a manifest that does not validate", prepare: func(t *testing.T, workspace, _ string) {
			write(t, filepath.Join(workspace, "repo", ".narvi", "services.yml"), "services: []\n")
		}, wantErr: true},
		{name: "services.yml is a link", prepare: func(t *testing.T, workspace, outside string) {
			link(t, filepath.Join(outside, "services.yml"), filepath.Join(workspace, "repo", ".narvi", "services.yml"))
		}, wantErr: true},
		{name: ".narvi is a link", prepare: func(t *testing.T, workspace, outside string) {
			link(t, outside, filepath.Join(workspace, "repo", ".narvi"))
		}, wantErr: true},
		{name: "the repository is a link", prepare: func(t *testing.T, workspace, outside string) {
			write(t, filepath.Join(outside, ".narvi", "services.yml"), validManifest)
			link(t, outside, filepath.Join(workspace, "repo"))
		}, wantErr: true},
		{name: "services.yml is a FIFO", prepare: func(t *testing.T, workspace, _ string) {
			dir := filepath.Join(workspace, "repo", ".narvi")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(dir, "services.yml"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, wantErr: true, wantIs: nofollow.ErrNotRegular},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workspace, outside := t.TempDir(), t.TempDir()
			// A manifest outside the workspace that a followed link
			// would load: each refusal case must not reach it.
			write(t, filepath.Join(outside, "services.yml"), validManifest)
			tc.prepare(t, workspace, outside)

			manifest, found, err := services.Read(workspace, "repo")
			if (err != nil) != tc.wantErr {
				t.Fatalf("Read() error = %v, want an error: %v", err, tc.wantErr)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("Read() error = %v, want %v", err, tc.wantIs)
			}
			if err != nil && errors.Is(err, os.ErrNotExist) {
				t.Errorf("Read() error = %v, a not-exist error, want a real failure", err)
			}
			if found != tc.wantFound {
				t.Errorf("Read() found = %v, want %v", found, tc.wantFound)
			}
			if tc.wantFound && (len(manifest.Services) != 1 || manifest.Services[0].Name != "web") {
				t.Errorf("Read() manifest = %+v, want one service named web", manifest)
			}
			if !tc.wantFound && len(manifest.Services) != 0 {
				t.Errorf("Read() manifest = %+v, want none", manifest)
			}
		})
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}
