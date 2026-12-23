package reviewattempt_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestNoLaneComposesItsOwn keeps the four review lanes on this package's
// composer, so the same pull request and words give the same attempt
// whichever lane asked: no other production file decides a review's depth,
// reads its context blocks or renders its prompt. The bench renders one to
// hash it, and is let through for the prompt alone.
func TestNoLaneComposesItsOwn(t *testing.T) {
	steps := map[string][]string{
		"reviewtriage.ComputeDecision(":             {"internal/app/reviewattempt/reviewattempt.go"},
		"reviewcontext.FetchAlreadyAnswered(":       {"internal/app/reviewattempt/reviewattempt.go"},
		"reviewcontext.FetchFalsePositivePatterns(": {"internal/app/reviewattempt/reviewattempt.go"},
		"reviewcontext.FetchPriorArchDecisions(":    {"internal/app/reviewattempt/reviewattempt.go"},
		"reviewcontext.ComposeReviewTurnPrompt(":    {"internal/app/reviewattempt/reviewattempt.go", "internal/evalbench/liveprompt.go"},
	}
	callers := map[string][]string{}
	root := filepath.Join("..", "..", "..")
	for _, top := range []string{"internal", "controlplane", "cmd", "extension"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for line := range strings.Lines(string(src)) {
				if strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				for step := range steps {
					if file, _ := filepath.Rel(root, path); strings.Contains(line, step) && !slices.Contains(callers[step], file) {
						callers[step] = append(callers[step], file)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for step, want := range steps {
		slices.Sort(callers[step])
		if !slices.Equal(callers[step], want) {
			t.Errorf("%s...) is called by %v, want %v alone", step, callers[step], want)
		}
	}
}
