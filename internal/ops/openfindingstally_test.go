package ops

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// blocksMergeCall matches a call of reviewpost.FindingStatus.BlocksMerge.
var blocksMergeCall = regexp.MustCompile(`\.BlocksMerge\(\)`)

// TestBlocksMergeHasOneHome pins §26.1's one definition of "a pull
// request's open findings": FindingStatus.BlocksMerge is called from
// internal/domain/reviewpost/standing.go alone (StoredFinding.Standing,
// which TallyOpenFindings and BuildFindingsView read), so the verdict's
// class, the decision inbox and the merge path all count through one
// predicate. A second call site anywhere in the production Go source -- an
// inbox, a worker or an endpoint counting open findings by its status
// alone, which misses a finding's kind -- fails here.
func TestBlocksMergeHasOneHome(t *testing.T) {
	root := repoRoot(t)
	const home = "internal/domain/reviewpost/standing.go"
	var outside []string
	inHome := 0
	for _, dir := range []string{"internal", "cmd", "controlplane", "test", "tools"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			n := len(blocksMergeCall.FindAllIndex(src, -1))
			if n == 0 {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if filepath.ToSlash(rel) == home {
				inHome += n
				return nil
			}
			outside = append(outside, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if len(outside) > 0 {
		t.Errorf("FindingStatus.BlocksMerge is called outside %s, in %v: ask reviewpost.StoredFinding.Standing, and count open findings through reviewpost.TallyOpenFindings (internal/app/reviewverdict.CountOpenFindings for a live count) instead", home, outside)
	}
	if inHome == 0 {
		t.Errorf("found no BlocksMerge call in %s: the scan is looking in the wrong place", home)
	}
}
