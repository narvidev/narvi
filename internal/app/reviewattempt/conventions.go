package reviewattempt

import (
	"context"
	"fmt"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/platform"
)

// conventionsPaths are the files a repository states its conventions in, at
// its root alone (docs/DECISIONS.md, the owner's).
var conventionsPaths = [reviewengine.MaxConventionsFiles]string{"AGENTS.md", "CLAUDE.md"}

// Conventions are a repository's conventions files at its default branch,
// never at the pull request's head: a pull request that rewrites them is
// reviewed against the rules it would change (D-15).
type Conventions struct {
	Branch, SHA string
	// Files are those of conventionsPaths that exist, in their order.
	Files []ConventionsFile
}

// ConventionsFile is one of them, its content storable text (platform.
// StorableText) of at most reviewengine.MaxConventionsFileBytes, cut at a
// line when Truncated.
type ConventionsFile struct {
	Path, BlobSHA, Content string
	Truncated              bool
}

// ConventionsReader is what ReadConventions reads through
// (githubapi.Adapter).
type ConventionsReader interface {
	ResolveBranchSHA(ctx context.Context, spec ports.ResolveBranchSHASpec) (sha, branch string, err error)
	GetTextFile(ctx context.Context, owner, repo, path, ref, token string, maxBytes int) (file githubapi.TextFile, found bool, err error)
}

// ReadConventions reads repoFullName's conventions files at the commit its
// default branch is at: pr's own base when the pull request targets that
// branch, otherwise resolved here. A file that does not exist is left out;
// any other failure is an error, since "none" and "not read" must not look
// alike.
func ReadConventions(ctx context.Context, reader ConventionsReader, timeouts platform.Timeouts, repoFullName, token string, pr review.PreFetchedContext) (Conventions, error) {
	owner, repo, ok := reposource.SplitFullName(repoFullName)
	if !ok {
		return Conventions{}, fmt.Errorf("reviewattempt: read conventions: %q is not owner/name", repoFullName)
	}
	ctx, cancel := context.WithTimeout(ctx, timeouts.GitHubConventionsTimeout)
	defer cancel()

	out := Conventions{Branch: pr.DefaultBranch, SHA: pr.BaseSHA}
	if pr.DefaultBranch == "" || pr.DefaultBranch != pr.BaseRef || pr.BaseSHA == "" {
		sha, branch, err := reader.ResolveBranchSHA(ctx, ports.ResolveBranchSHASpec{Owner: owner, Repo: repo, Branch: pr.DefaultBranch, Token: token})
		if err != nil {
			return Conventions{}, fmt.Errorf("reviewattempt: read conventions: %w", err)
		}
		out.Branch, out.SHA = branch, sha
	}

	var files [len(conventionsPaths)]*ConventionsFile
	group, ctx := errgroup.WithContext(ctx)
	for i, path := range conventionsPaths {
		group.Go(func() error {
			// A few bytes past the bound: a large file's head may end inside
			// a character, which the cut then leaves out.
			file, found, err := reader.GetTextFile(ctx, owner, repo, path, out.SHA, token, reviewengine.MaxConventionsFileBytes+4)
			if err != nil || !found {
				return err
			}
			content, cut := cutLines(platform.StorableText([]byte(file.Content)), reviewengine.MaxConventionsFileBytes, !file.Whole)
			files[i] = &ConventionsFile{Path: path, BlobSHA: file.BlobSHA, Content: content, Truncated: cut}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return Conventions{}, fmt.Errorf("reviewattempt: read conventions: %w", err)
	}
	for _, f := range files {
		if f != nil {
			out.Files = append(out.Files, *f)
		}
	}
	return out, nil
}
