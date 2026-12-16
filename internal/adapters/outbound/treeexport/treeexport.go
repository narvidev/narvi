// Package treeexport reads the two things the review bench's live run
// needs from a case's commits (evals/README.md, technical plan §21.5): the
// head's tree, written into a directory a reviewer reads, and the diff of
// base...head the reviewer is given.
//
// The export is written from the repository's objects, never through a
// checkout or `git archive`:
//
//   - no `.git`: the repository a live run reads holds the commits that
//     fixed each case's defects, so a reviewer with a `.git` in reach could
//     read the answer. A `git worktree` would leave a `.git` file pointing
//     at that whole history.
//   - no attribute applied: `git archive` honours the tree's own
//     `export-ignore` and `export-subst`, and a checkout its filters and
//     end-of-line rules, so the tree a reviewer read would not be the
//     commit's. `git ls-tree` and `git cat-file --batch` apply none.
//   - a symbolic link whose target leaves the tree, through the tree's
//     own links, is refused, and so is a path naming `.git`: the export
//     never reaches outside its directory.
//
// It is the one export the bench and the review engine share, the engine
// reading a pull request's head the same way.
package treeexport

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// commitPattern is a full commit id, SHA-1 or SHA-256: a commit id that
// is not one is refused before git runs, so it can never be read as an
// option.
var commitPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// maxLinkTarget bounds a symbolic link's target, the most a path may hold
// on the systems the bench runs on.
const maxLinkTarget = 4096

// maxLinkHops bounds how many links one resolution follows, as the kernel
// does: a cycle is refused, never followed forever.
const maxLinkHops = 40

// ErrLeavesTree is what Export's error wraps when the tree holds a
// symbolic link whose target leaves it, or a path that would.
var ErrLeavesTree = errors.New("treeexport: the tree holds a path that leaves it")

// entry is one blob or gitlink of a tree, as `git ls-tree -r` lists it.
type entry struct {
	mode, kind, oid, path string
}

// Export writes the tree of commit, read from the objects of the
// repository at repoDir, into dest, which must not exist: regular files
// with their executable bit, symbolic links, and an empty directory for a
// submodule (its commit is not in this repository). It writes no `.git`
// and applies no attribute. A tree holding a symbolic link whose target
// leaves it, or a path naming `.git`, is refused with ErrLeavesTree; on
// any error dest is removed, so nothing half-written remains.
func Export(ctx context.Context, repoDir, commit, dest string) (err error) {
	if !commitPattern.MatchString(commit) {
		return fmt.Errorf("treeexport: %q is not a full commit id", commit)
	}
	entries, err := listTree(ctx, repoDir, commit)
	if err != nil {
		return err
	}
	links := map[string]string{}
	var blobs []entry
	for _, e := range entries {
		if err := checkPath(e.path); err != nil {
			return err
		}
		switch {
		case e.mode == "160000" && e.kind == "commit":
		case e.kind == "blob" && (e.mode == "100644" || e.mode == "100755" || e.mode == "120000"):
			blobs = append(blobs, e)
		default:
			return fmt.Errorf("treeexport: %s has mode %s and type %s, which an export does not write", e.path, e.mode, e.kind)
		}
	}

	if err := os.Mkdir(dest, 0o755); err != nil {
		return fmt.Errorf("treeexport: create %s: %w", dest, err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dest)
		}
	}()
	root, err := os.OpenRoot(dest)
	if err != nil {
		return fmt.Errorf("treeexport: open %s: %w", dest, err)
	}
	defer func() { _ = root.Close() }()

	for _, e := range entries {
		if e.kind != "commit" {
			continue
		}
		if err := root.MkdirAll(e.path, 0o755); err != nil {
			return fmt.Errorf("treeexport: create the submodule directory %s: %w", e.path, err)
		}
	}
	// Every file is written before any link exists, so no write ever
	// passes through one.
	if err := writeBlobs(ctx, repoDir, blobs, root, links); err != nil {
		return err
	}
	for linkPath := range links {
		if leaves(links, linkPath) {
			return fmt.Errorf("%w: the symbolic link %s points at %q", ErrLeavesTree, linkPath, links[linkPath])
		}
	}
	for linkPath, target := range links {
		if dir := path.Dir(linkPath); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("treeexport: create %s: %w", dir, err)
			}
		}
		if err := root.Symlink(target, linkPath); err != nil {
			return fmt.Errorf("treeexport: link %s: %w", linkPath, err)
		}
	}
	return nil
}

// checkPath refuses a path git should never list and the export must
// never write: absolute, empty, holding "", "." or "..", or naming `.git`
// in any case (a case-insensitive file system reads .GIT as .git).
func checkPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") {
		return fmt.Errorf("%w: %q", ErrLeavesTree, p)
	}
	for _, c := range strings.Split(p, "/") {
		if c == "" || c == "." || c == ".." || strings.EqualFold(c, ".git") {
			return fmt.Errorf("%w: %q", ErrLeavesTree, p)
		}
	}
	return nil
}

// listTree lists every blob and gitlink of commit's tree, recursively.
func listTree(ctx context.Context, repoDir, commit string) ([]entry, error) {
	var stdout, stderr bytes.Buffer
	cmd := gitCommand(ctx, repoDir, "ls-tree", "-r", "-z", "--full-tree", commit)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("treeexport: list the tree of %s: %w: %s", commit, err, strings.TrimSpace(stderr.String()))
	}
	var entries []entry
	for _, rec := range strings.Split(stdout.String(), "\x00") {
		if rec == "" {
			continue
		}
		meta, p, ok := strings.Cut(rec, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("treeexport: unexpected ls-tree record %q", rec)
		}
		entries = append(entries, entry{mode: fields[0], kind: fields[1], oid: fields[2], path: p})
	}
	return entries, nil
}

// writeBlobs reads every blob through one `git cat-file --batch`, in the
// order of blobs, writing each regular file into root with its mode and
// collecting each link's target into links.
func writeBlobs(ctx context.Context, repoDir string, blobs []entry, root *os.Root, links map[string]string) error {
	if len(blobs) == 0 {
		return nil
	}
	var ids strings.Builder
	for _, b := range blobs {
		ids.WriteString(b.oid)
		ids.WriteByte('\n')
	}
	var stderr bytes.Buffer
	cmd := gitCommand(ctx, repoDir, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(ids.String())
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("treeexport: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("treeexport: start git cat-file: %w", err)
	}
	readErr := readBatch(bufio.NewReader(stdout), blobs, root, links)
	if readErr != nil {
		// Unblock git if it is still writing, then reap it.
		_, _ = io.Copy(io.Discard, stdout)
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return readErr
	}
	if waitErr != nil {
		return fmt.Errorf("treeexport: git cat-file: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func readBatch(r *bufio.Reader, blobs []entry, root *os.Root, links map[string]string) error {
	for _, b := range blobs {
		header, err := r.ReadString('\n')
		if err != nil {
			return fmt.Errorf("treeexport: read the object of %s: %w", b.path, err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[0] != b.oid || fields[1] != "blob" {
			return fmt.Errorf("treeexport: unexpected object header %q for %s", strings.TrimSpace(header), b.path)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return fmt.Errorf("treeexport: unexpected object size in %q", strings.TrimSpace(header))
		}
		if b.mode == "120000" {
			if size > maxLinkTarget {
				return fmt.Errorf("treeexport: the symbolic link %s has a %d-byte target", b.path, size)
			}
			target := make([]byte, size)
			if _, err := io.ReadFull(r, target); err != nil {
				return fmt.Errorf("treeexport: read the target of %s: %w", b.path, err)
			}
			if bytes.IndexByte(target, 0) >= 0 || len(target) == 0 {
				return fmt.Errorf("%w: the symbolic link %s has an empty or NUL-holding target", ErrLeavesTree, b.path)
			}
			links[b.path] = string(target)
		} else if err := writeFile(r, size, b, root); err != nil {
			return err
		}
		if nl, err := r.ReadByte(); err != nil || nl != '\n' {
			return fmt.Errorf("treeexport: unterminated object for %s", b.path)
		}
	}
	return nil
}

func writeFile(r io.Reader, size int64, b entry, root *os.Root) error {
	if dir := path.Dir(b.path); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("treeexport: create %s: %w", dir, err)
		}
	}
	mode := fs.FileMode(0o644)
	if b.mode == "100755" {
		mode = 0o755
	}
	f, err := root.OpenFile(b.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("treeexport: create %s: %w", b.path, err)
	}
	_, copyErr := io.CopyN(f, r, size)
	closeErr := f.Close()
	if copyErr != nil {
		return fmt.Errorf("treeexport: write %s: %w", b.path, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("treeexport: write %s: %w", b.path, closeErr)
	}
	// The umask may have narrowed the mode the file was created with.
	if err := root.Chmod(b.path, mode); err != nil {
		return fmt.Errorf("treeexport: chmod %s: %w", b.path, err)
	}
	return nil
}

// leaves reports whether following the symbolic link at linkPath leaves
// the tree, resolving it as the kernel would through the tree's own links
// (links, by path): a path is read component by component from the link's
// directory, each component naming a link is replaced by that link's
// target, and a ".." above the tree's root leaves it. An absolute target
// leaves it; so does a cycle, which the kernel refuses too. A lexical
// check of the link's own target is not enough: through a link to the
// tree's root, "root/.." names the tree's parent.
func leaves(links map[string]string, linkPath string) bool {
	stack := strings.Split(path.Dir(linkPath), "/")
	if path.Dir(linkPath) == "." {
		stack = nil
	}
	queue := strings.Split(links[linkPath], "/")
	if strings.HasPrefix(links[linkPath], "/") {
		return true
	}
	for hops := 0; len(queue) > 0; {
		c := queue[0]
		queue = queue[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if len(stack) == 0 {
				return true
			}
			stack = stack[:len(stack)-1]
			continue
		}
		stack = append(stack, c)
		target, ok := links[strings.Join(stack, "/")]
		if !ok {
			continue
		}
		if hops++; hops > maxLinkHops || strings.HasPrefix(target, "/") {
			return true
		}
		stack = stack[:len(stack)-1]
		queue = append(strings.Split(target, "/"), queue...)
	}
	return false
}

// DiffOptions are the options every diff of a case is made with: the
// compare GitHub serves (Myers, a/ and b/ prefixes, renames found, three
// lines of context), with every option a git configuration could change
// pinned and no attributes file read, exactly as `make eval-triage` pins
// them (TestDiffOptionsMatchTheMakefile), so the diff a live reviewer is
// given is the one the case's triage signals were computed from.
var DiffOptions = []string{
	"-c", "core.attributesFile=/dev/null", "-c", "diff.algorithm=myers", "-c", "diff.indentHeuristic=true",
	"-c", "diff.srcPrefix=a/", "-c", "diff.dstPrefix=b/", "-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false",
	"-c", "diff.relative=false", "-c", "diff.renames=true", "-c", "diff.renameLimit=0", "-c", "diff.context=3",
	"-c", "diff.interHunkContext=0", "-c", "diff.suppressBlankEmpty=false", "-c", "diff.ignoreSubmodules=none",
	"-c", "core.quotePath=true",
	"diff", "--no-color", "--no-ext-diff", "--no-textconv", "-O/dev/null",
}

// Diff returns `git diff base...head` in the repository at repoDir, made
// with DiffOptions and no system attributes file.
func Diff(ctx context.Context, repoDir, base, head string) (string, error) {
	if !commitPattern.MatchString(base) || !commitPattern.MatchString(head) {
		return "", fmt.Errorf("treeexport: %q...%q is not a pair of full commit ids", base, head)
	}
	var stdout, stderr bytes.Buffer
	cmd := gitCommand(ctx, repoDir, append(append([]string{}, DiffOptions...), base+"..."+head)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("treeexport: diff %s...%s: %w: %s", base, head, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// gitCommand runs git in repoDir with a minimal environment: PATH and
// HOME from this process's, GIT_ATTR_NOSYSTEM=1 and GIT_CONFIG_NOSYSTEM=1
// so no system attributes or configuration file is read, and nothing
// else. No GIT_ variable of this process reaches it (one could point it
// at another repository or object store), and no credential does: a
// live run holds provider keys in its environment, which only the
// runtime's process gets.
func gitCommand(ctx context.Context, repoDir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repoDir}, args...)...)
	cmd.Env = gitEnv(os.Getenv)
	return cmd
}

// gitEnv is gitCommand's environment, read through getenv.
func gitEnv(getenv func(string) string) []string {
	env := []string{"GIT_ATTR_NOSYSTEM=1", "GIT_CONFIG_NOSYSTEM=1"}
	for _, name := range []string{"HOME", "PATH"} {
		if v := getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// rootCommitDate is the fixed date of InitProjectRoot's commit, so two
// workspaces made from one tree hold the same repository.
const rootCommitDate = "2000-01-01T00:00:00Z"

// InitProjectRoot makes dir, an exported tree, the root of a git
// repository holding one empty commit and nothing else: none of the
// tree's files is added, and none of the history of the repository the
// tree came from is there. A runtime that takes the nearest repository
// above its working directory as its project's root (OpenCode does) then
// stops at dir: a path outside it is outside the project, and no
// configuration above it is read. dir must hold no .git yet.
func InitProjectRoot(ctx context.Context, dir string) error {
	if _, err := os.Lstat(dir + "/.git"); err == nil {
		return fmt.Errorf("treeexport: %s already holds a .git", dir)
	}
	steps := [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=review bench", "-c", "user.email=review-bench@localhost", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null",
			"commit", "-q", "--allow-empty", "--no-verify", "-m", "review bench: project root"},
	}
	for _, args := range steps {
		var stderr bytes.Buffer
		cmd := gitCommand(ctx, dir, args...)
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE="+rootCommitDate, "GIT_COMMITTER_DATE="+rootCommitDate)
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("treeexport: git %s in %s: %w: %s", args[0], dir, err, strings.TrimSpace(stderr.String()))
		}
	}
	return nil
}
