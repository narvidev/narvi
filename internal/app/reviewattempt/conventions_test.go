package reviewattempt_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/platform"
)

// files is a repository at one commit: what each path holds, and what it was
// asked.
type files struct {
	at         string // the only commit it answers at
	files      map[string]githubapi.TextFile
	fileErr    error
	resolveErr error

	mu       sync.Mutex
	resolved []string
	noLimit  bool
}

func (f *files) ResolveBranchSHA(ctx context.Context, spec ports.ResolveBranchSHASpec) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, spec.Owner+"/"+spec.Repo+"@"+spec.Branch+" as "+spec.Token)
	f.checkLimit(ctx)
	return f.at, "trunk", f.resolveErr
}

func (f *files) GetTextFile(ctx context.Context, owner, repo, path, ref, token string, maxBytes int) (githubapi.TextFile, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkLimit(ctx)
	if f.fileErr != nil && path == "CLAUDE.md" {
		return githubapi.TextFile{}, false, f.fileErr
	}
	if owner != "acme" || repo != "widgets" || ref != f.at || token != "bot-token" {
		return githubapi.TextFile{}, false, errors.New("asked of another repository, commit or as someone else")
	}
	file, found := f.files[path]
	if !file.Whole {
		file.Content = file.Content[:min(len(file.Content), maxBytes)]
	}
	return file, found, nil
}

// checkLimit notes a read that does not run under conventionsLimit's own.
func (f *files) checkLimit(ctx context.Context) {
	if deadline, bounded := ctx.Deadline(); !bounded || time.Until(deadline) > time.Hour || time.Until(deadline) < 50*time.Minute {
		f.noLimit = true
	}
}

// conventionsLimit is the default timeouts with one of its own for these
// reads, so that running under another shows.
func conventionsLimit() platform.Timeouts {
	timeouts := platform.DefaultTimeouts()
	timeouts.GitHubConventionsTimeout = time.Hour
	return timeouts
}

// TestReadConventions pins the commit the files are read at, which files,
// and their text: storable, within 64 KiB, cut at a line and said so.
func TestReadConventions(t *testing.T) {
	line := strings.Repeat("a", 1023) + "\n"
	for _, tc := range []struct {
		name         string
		pr           review.PreFetchedContext
		agents       *githubapi.TextFile
		wantBranch   string
		wantResolved []string
		wantContent  string
		wantCut      bool
	}{
		{name: "the pull request's own base", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "main", BaseSHA: base}, agents: &githubapi.TextFile{Content: "Be brief.\n", Whole: true},
			wantBranch: "main", wantContent: "Be brief.\n"},
		{name: "another base", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "release", BaseSHA: head}, agents: &githubapi.TextFile{Content: "Be brief.\n", Whole: true},
			wantBranch: "trunk", wantResolved: []string{"acme/widgets@main as bot-token"}, wantContent: "Be brief.\n"},
		{name: "a base whose commit is not known", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "main"},
			wantBranch: "trunk", wantResolved: []string{"acme/widgets@main as bot-token"}},
		{name: "a default branch not known", pr: review.PreFetchedContext{BaseRef: "", BaseSHA: head},
			wantBranch: "trunk", wantResolved: []string{"acme/widgets@ as bot-token"}},
		{name: "bytes Postgres refuses", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "main", BaseSHA: base}, agents: &githubapi.TextFile{Content: "caf\xe9\x00\n", Whole: true},
			wantBranch: "main", wantContent: "caf\uFFFD\n"},
		{name: "at the bound", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "main", BaseSHA: base}, agents: &githubapi.TextFile{Content: strings.Repeat(line, 64), Whole: true},
			wantBranch: "main", wantContent: strings.Repeat(line, 64)},
		{name: "one byte past it", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "main", BaseSHA: base}, agents: &githubapi.TextFile{Content: "b" + strings.Repeat(line, 64), Whole: true},
			wantBranch: "main", wantContent: "b" + strings.Repeat(line, 63), wantCut: true},
		{name: "one long line", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "main", BaseSHA: base}, agents: &githubapi.TextFile{Content: "b" + strings.Repeat("é", 40000), Whole: true},
			wantBranch: "main", wantContent: "b" + strings.Repeat("é", 32767), wantCut: true},
		{name: "the head of a large file", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "main", BaseSHA: base}, agents: &githubapi.TextFile{Content: "One.\nTwo, cut sho"},
			wantBranch: "main", wantContent: "One.\n", wantCut: true},
		{name: "a large file, as much of it as fits", pr: review.PreFetchedContext{DefaultBranch: "main", BaseRef: "main", BaseSHA: base}, agents: &githubapi.TextFile{Content: strings.Repeat(line, 70)},
			wantBranch: "main", wantContent: strings.Repeat(line, 64), wantCut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &files{at: base, files: map[string]githubapi.TextFile{}}
			var want []reviewattempt.ConventionsFile
			if tc.agents != nil {
				file := *tc.agents
				file.BlobSHA = head
				repo.files["AGENTS.md"] = file
				want = []reviewattempt.ConventionsFile{{Path: "AGENTS.md", BlobSHA: head, Content: tc.wantContent, Truncated: tc.wantCut}}
			}
			got, err := reviewattempt.ReadConventions(context.Background(), repo, conventionsLimit(), "acme/widgets", "bot-token", tc.pr)
			if err != nil {
				t.Fatal(err)
			}
			if got.Branch != tc.wantBranch || got.SHA != base || !reflect.DeepEqual(repo.resolved, tc.wantResolved) || repo.noLimit {
				t.Errorf("read %s at %s, resolved %v, with no limit %v; want %s at %s, %v", got.Branch, got.SHA, repo.resolved, repo.noLimit, tc.wantBranch, base, tc.wantResolved)
			}
			if !reflect.DeepEqual(got.Files, want) {
				t.Errorf("%d files, not the wanted ones: %.300s", len(got.Files), fmt.Sprintf("%+v", got.Files))
			}
			a, _ := attempt().Bound()
			if _, err := a.Bundle(models, got); err != nil {
				t.Errorf("they do not compose: %v", err)
			}
		})
	}

	t.Run("both files, in their order", func(t *testing.T) {
		repo := &files{at: base, files: map[string]githubapi.TextFile{"CLAUDE.md": {Content: "c", Whole: true}, "AGENTS.md": {Content: "a", Whole: true}, "README.md": {Content: "r", Whole: true}}}
		got, err := reviewattempt.ReadConventions(context.Background(), repo, conventionsLimit(), "acme/widgets", "bot-token", review.PreFetchedContext{})
		if err != nil || len(got.Files) != 2 || got.Files[0].Path != "AGENTS.md" || got.Files[1].Path != "CLAUDE.md" {
			t.Errorf("read %+v (%v), want AGENTS.md then CLAUDE.md", got.Files, err)
		}
	})
	broken := errors.New("502")
	for name, tc := range map[string]struct {
		repo *files
		name string
	}{
		"a file's read fails":   {&files{at: base, fileErr: broken, files: map[string]githubapi.TextFile{"AGENTS.md": {Content: "a", Whole: true}}}, "acme/widgets"},
		"the branch's fails":    {&files{at: base, resolveErr: broken}, "acme/widgets"},
		"not an owner and name": {&files{at: base}, "widgets"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := reviewattempt.ReadConventions(context.Background(), tc.repo, conventionsLimit(), tc.name, "bot-token", review.PreFetchedContext{})
			if err == nil || !reflect.DeepEqual(got, reviewattempt.Conventions{}) || (tc.name == "acme/widgets") != errors.Is(err, broken) {
				t.Errorf("read %+v, error %v; want nothing, and why", got, err)
			}
		})
	}
}
