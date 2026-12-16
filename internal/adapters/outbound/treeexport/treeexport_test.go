package treeexport

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// gitRepo is a throwaway repository, its git isolated from the machine's
// configuration.
type gitRepo struct {
	t   *testing.T
	dir string
	env []string
}

func newRepo(t *testing.T) *gitRepo {
	t.Helper()
	home := t.TempDir()
	r := &gitRepo{t: t, dir: t.TempDir(), env: []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH"),
		"GIT_AUTHOR_NAME=bench", "GIT_AUTHOR_EMAIL=bench@example.invalid",
		"GIT_COMMITTER_NAME=bench", "GIT_COMMITTER_EMAIL=bench@example.invalid",
	}}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *gitRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	cmd.Env = r.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *gitRepo) write(p, content string, mode fs.FileMode) {
	r.t.Helper()
	full := filepath.Join(r.dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), mode); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Chmod(full, mode); err != nil {
		r.t.Fatal(err)
	}
}

func (r *gitRepo) link(p, target string) {
	r.t.Helper()
	full := filepath.Join(r.dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		r.t.Fatal(err)
	}
}

func (r *gitRepo) commit(msg string) string {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

// TestTreeExport: the export is the commit's tree as its objects hold it:
// no .git, no attribute applied (an export-ignore path is present, an
// export-subst placeholder unexpanded, no end-of-line conversion), modes
// and links inside the tree kept; a link leaving the tree is refused, and
// a refused export leaves nothing behind.
func TestTreeExport(t *testing.T) {
	repo := newRepo(t)
	repo.write(".gitattributes", "ignored.txt export-ignore\nsubst.txt export-subst\n*.txt text eol=crlf\n", 0o644)
	repo.write("ignored.txt", "kept although export-ignore\n", 0o644)
	repo.write("subst.txt", "$Format:%H$\n", 0o644)
	repo.write("dir/run.sh", "#!/bin/sh\necho hi\n", 0o755)
	repo.write("dir/plain.go", "package dir\n", 0o644)
	repo.link("dir/up", "../ignored.txt")
	repo.link("self", ".")
	repo.link("dangling", "dir/nothing-here")
	head := repo.commit("the head")

	dest := filepath.Join(t.TempDir(), "export")
	if err := Export(context.Background(), repo.dir, head, dest); err != nil {
		t.Fatal(err)
	}

	var got []string
	err := filepath.WalkDir(dest, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dest, p)
		if rel != "." {
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".gitattributes", "dangling", "dir", "dir/plain.go", "dir/run.sh", "dir/up", "ignored.txt", "self", "subst.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("exported %v, want %v (no .git, nothing left out)", got, want)
	}
	for p, content := range map[string]string{
		"ignored.txt": "kept although export-ignore\n",
		"subst.txt":   "$Format:%H$\n",
	} {
		raw, err := os.ReadFile(filepath.Join(dest, p))
		if err != nil || string(raw) != content {
			t.Errorf("%s = %q (%v), want %q byte for byte", p, raw, err, content)
		}
	}
	for p, mode := range map[string]fs.FileMode{"dir/run.sh": 0o755, "dir/plain.go": 0o644} {
		info, err := os.Lstat(filepath.Join(dest, p))
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s mode = %v (%v), want %v", p, info.Mode().Perm(), err, mode)
		}
	}
	for p, target := range map[string]string{"dir/up": "../ignored.txt", "self": ".", "dangling": "dir/nothing-here"} {
		got, err := os.Readlink(filepath.Join(dest, p))
		if err != nil || got != target {
			t.Errorf("link %s -> %q (%v), want %q", p, got, err, target)
		}
	}

	for _, tc := range []struct {
		name, link, target string
	}{
		{"a link to the tree's parent", "escape", "../outside"},
		{"an absolute link", "abs", "/etc/passwd"},
		{"a link through a link to the root", "dir/through", "../self/../outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo.link(tc.link, tc.target)
			bad := repo.commit(tc.name)
			if err := os.Remove(filepath.Join(repo.dir, filepath.FromSlash(tc.link))); err != nil {
				t.Fatal(err)
			}
			repo.commit("remove " + tc.name)
			dest := filepath.Join(t.TempDir(), "export")
			err := Export(context.Background(), repo.dir, bad, dest)
			if !errors.Is(err, ErrLeavesTree) {
				t.Fatalf("Export = %v, want ErrLeavesTree", err)
			}
			if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused export left %s behind (%v)", dest, err)
			}
		})
	}

	t.Run("an existing destination", func(t *testing.T) {
		dest := t.TempDir()
		if err := Export(context.Background(), repo.dir, head, dest); err == nil {
			t.Fatal("Export into an existing directory succeeded")
		}
	})
	t.Run("not a commit id", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "export")
		if err := Export(context.Background(), repo.dir, "--output=/tmp/x", dest); err == nil {
			t.Fatal("Export accepted an option as a commit")
		}
		if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a refused export created %s", dest)
		}
	})
}

// TestLeaves resolves links through the tree's own links, as the kernel
// does: a check of each link's own target alone would accept the rows
// marked lexicalMisses.
func TestLeaves(t *testing.T) {
	for _, tc := range []struct {
		name          string
		links         map[string]string
		link          string
		want          bool
		lexicalMisses bool
	}{
		{name: "a sibling", links: map[string]string{"a": "b"}, link: "a"},
		{name: "the root", links: map[string]string{"d/a": ".."}, link: "d/a"},
		{name: "the root's parent", links: map[string]string{"d/a": "../.."}, link: "d/a", want: true},
		{name: "absolute", links: map[string]string{"a": "/tmp"}, link: "a", want: true},
		{name: "through a link to the root", links: map[string]string{"r": ".", "d/a": "../r/.."}, link: "d/a", want: true, lexicalMisses: true},
		{name: "through a link to an ancestor", links: map[string]string{"d/up": "..", "d/a": "up/../x"}, link: "d/a", want: true, lexicalMisses: true},
		{name: "through a link that goes deeper", links: map[string]string{"d/x": "e/f", "d/a": "x/../.."}, link: "d/a"},
		{name: "through an absolute link", links: map[string]string{"d/x": "/etc", "d/a": "x/passwd"}, link: "d/a", want: true, lexicalMisses: true},
		{name: "a cycle", links: map[string]string{"a": "b", "b": "a"}, link: "a", want: true, lexicalMisses: true},
		{name: "dangling inside", links: map[string]string{"a": "no/such/file"}, link: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := leaves(tc.links, tc.link); got != tc.want {
				t.Errorf("leaves(%v, %q) = %v, want %v", tc.links, tc.link, got, tc.want)
			}
			lexical := strings.HasPrefix(tc.links[tc.link], "/") ||
				strings.HasPrefix(filepath.ToSlash(filepath.Join(filepath.Dir(tc.link), tc.links[tc.link])), "..")
			if tc.lexicalMisses && lexical == tc.want {
				t.Errorf("row %q is marked as one a lexical check misses, but it does not", tc.name)
			}
		})
	}
}

// TestCheckPath refuses a path naming .git in any case, or leaving the
// tree.
func TestCheckPath(t *testing.T) {
	for p, ok := range map[string]bool{
		"a/b.go": true, ".github/x": true, "a/.gitignore": true,
		".git/config": false, "a/.GIT/HEAD": false, "a/../b": false, "/abs": false, "a//b": false, "": false, "./a": false,
	} {
		if err := checkPath(p); (err == nil) != ok {
			t.Errorf("checkPath(%q) = %v, want ok = %v", p, err, ok)
		}
	}
}

// TestDiff: the diff is base...head (from their merge base, so a commit
// on the base's side after the fork is not in it) with the pinned
// options, and a commit id that is not one is refused before git runs.
func TestDiff(t *testing.T) {
	repo := newRepo(t)
	repo.write("a.go", "package a\n", 0o644)
	fork := repo.commit("fork point")
	repo.git("checkout", "-q", "-b", "topic")
	repo.write("a.go", "package a\n\nvar X = 1\n", 0o644)
	head := repo.commit("head")
	repo.git("checkout", "-q", "main")
	repo.write("base-only.go", "package a\n\nvar OnlyOnTheBase = 2\n", 0o644)
	base := repo.commit("the base moved on")
	if base == fork {
		t.Fatal("the base did not move")
	}
	diff, err := Diff(context.Background(), repo.dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(diff, "diff --git a/a.go b/a.go\n") || !strings.Contains(diff, "+var X = 1\n") {
		t.Errorf("Diff = %q", diff)
	}
	if strings.Contains(diff, "OnlyOnTheBase") || strings.Contains(diff, "base-only.go") {
		t.Errorf("Diff holds the base's own commit after the fork, as base..head would: %q", diff)
	}
	if _, err := Diff(context.Background(), repo.dir, "--no-index", head); err == nil {
		t.Error("Diff accepted an option as a commit")
	}
}

// TestGitEnv: git gets PATH, HOME and the two NOSYSTEM switches, and
// nothing else of this process's environment: no GIT_ variable, no key.
func TestGitEnv(t *testing.T) {
	env := map[string]string{
		"PATH": "/usr/bin", "HOME": "/home/bench", "GIT_DIR": "/elsewhere/.git", "GIT_OBJECT_DIRECTORY": "/elsewhere/objects",
		"LIVE_ANTHROPIC_API_KEY": "sk-ant-x", "ANTHROPIC_API_KEY": "sk-ant-y", "GITHUB_TOKEN": "ghs-z",
	}
	got := gitEnv(func(name string) string { return env[name] })
	want := []string{"GIT_ATTR_NOSYSTEM=1", "GIT_CONFIG_NOSYSTEM=1", "HOME=/home/bench", "PATH=/usr/bin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("gitEnv = %q, want %q", got, want)
	}
}

// TestExport_IgnoresTheCallersGitDir: a GIT_DIR in this process's
// environment, naming another repository, changes nothing: the export
// and the diff read the repository they are given.
func TestExport_IgnoresTheCallersGitDir(t *testing.T) {
	repo := newRepo(t)
	repo.write("mine.txt", "mine\n", 0o644)
	base := repo.commit("base")
	repo.write("mine.txt", "mine, changed\n", 0o644)
	head := repo.commit("head")
	other := newRepo(t)
	other.write("theirs.txt", "theirs\n", 0o644)
	other.commit("other")
	t.Setenv("GIT_DIR", filepath.Join(other.dir, ".git"))
	t.Setenv("GIT_WORK_TREE", other.dir)

	dest := filepath.Join(t.TempDir(), "export")
	if err := Export(context.Background(), repo.dir, head, dest); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dest, "mine.txt")); err != nil || string(raw) != "mine, changed\n" {
		t.Errorf("mine.txt = %q (%v), want the given repository's", raw, err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "theirs.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the export holds the other repository's file (%v)", err)
	}
	if diff, err := Diff(context.Background(), repo.dir, base, head); err != nil || !strings.Contains(diff, "+mine, changed") {
		t.Errorf("Diff = %q, %v, want the given repository's", diff, err)
	}
}

// TestInitProjectRoot: the exported tree becomes the root of a
// repository holding one empty commit: its files untouched and tracked
// by nothing, no history of the case's repository, the same commit for
// any tree.
func TestInitProjectRoot(t *testing.T) {
	repo := newRepo(t)
	repo.write("a/b.go", "package b\n", 0o644)
	head := repo.commit("head")
	var commits []string
	for range 2 {
		dest := filepath.Join(t.TempDir(), "export")
		if err := Export(context.Background(), repo.dir, head, dest); err != nil {
			t.Fatal(err)
		}
		if err := InitProjectRoot(context.Background(), dest); err != nil {
			t.Fatal(err)
		}
		inner := &gitRepo{t: t, dir: dest, env: repo.env}
		top, _ := filepath.EvalSymlinks(dest)
		if got, _ := filepath.EvalSymlinks(inner.git("rev-parse", "--show-toplevel")); got != top {
			t.Errorf("the repository's root is %q, want %q", got, top)
		}
		if log := inner.git("log", "--format=%H %s"); strings.Count(log, "\n") != 0 || !strings.HasSuffix(log, "review bench: project root") {
			t.Errorf("history %q, want one commit", log)
		}
		if files := inner.git("ls-tree", "-r", "--name-only", "HEAD"); files != "" {
			t.Errorf("the root commit tracks %q, want nothing", files)
		}
		if raw, err := os.ReadFile(filepath.Join(dest, "a", "b.go")); err != nil || string(raw) != "package b\n" {
			t.Errorf("a/b.go = %q (%v)", raw, err)
		}
		if dates := inner.git("log", "-1", "--format=%at %ct"); dates != "946684800 946684800" {
			t.Errorf("the root commit's dates are %q, want the fixed 2000-01-01", dates)
		}
		commits = append(commits, inner.git("rev-parse", "HEAD"))
		if err := InitProjectRoot(context.Background(), dest); err == nil {
			t.Error("InitProjectRoot ran twice in one directory")
		}
	}
	if commits[0] != commits[1] {
		t.Errorf("two workspaces hold different root commits %v", commits)
	}
}

// TestDiffOptionsMatchTheMakefile: the options a live run's diff is made
// with are the ones `make eval-triage` computes every case's triage
// signals from.
func TestDiffOptionsMatchTheMakefile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(raw), "\\\n", " ")
	_, after, ok := strings.Cut(text, "GIT_ATTR_NOSYSTEM=1 git ")
	if !ok {
		t.Fatal("the Makefile's eval-triage target no longer runs git with GIT_ATTR_NOSYSTEM=1")
	}
	opts, _, ok := strings.Cut(after, `"$$base...$$head"`)
	if !ok {
		t.Fatal(`the Makefile's eval-triage diff no longer ends with "$$base...$$head"`)
	}
	if got := strings.Fields(opts); !reflect.DeepEqual(got, DiffOptions) {
		t.Errorf("make eval-triage diffs with\n%v\nand DiffOptions are\n%v", got, DiffOptions)
	}
}
