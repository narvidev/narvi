package evalbench

import (
	"fmt"
	"os"

	"github.com/narvidev/narvi/internal/domain/evalscore"
)

// Baseline is a stored result a later run is compared with, case by case:
// a repository file under evals/baselines/, JSON.
type Baseline struct {
	Stamp evalscore.Stamp
	Cases []evalscore.CaseScore
}

type baselineJSON struct {
	Stamp evalscore.Stamp    `json:"stamp"`
	Cases []baselineCaseJSON `json:"cases"`
}

type baselineCaseJSON struct {
	CaseID string `json:"caseId"`
	// CaseHash is the version of the case the result is for: a baseline
	// compares a case only with the same version (evalscore.Compare).
	CaseHash string `json:"caseHash"`
	// Depth is the depth the case was reviewed at, "" when not run.
	Depth            string            `json:"depth"`
	Clean            bool              `json:"clean"`
	Outcome          evalscore.Outcome `json:"outcome"`
	Defects          int               `json:"defects"`
	Found            []string          `json:"found"`
	Missed           []string          `json:"missed"`
	Findings         int               `json:"findings"`
	MatchingFindings int               `json:"matchingFindings"`
}

// LoadBaseline reads a baseline file.
func LoadBaseline(path string) (Baseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Baseline{}, fmt.Errorf("evalbench: read baseline: %w", err)
	}
	var bj baselineJSON
	if err := decodeStrict(raw, &bj); err != nil {
		return Baseline{}, fmt.Errorf("evalbench: decode baseline %s: %w", path, err)
	}
	if missing := bj.Stamp.Missing(); len(missing) > 0 {
		return Baseline{}, fmt.Errorf("evalbench: baseline %s: stamp lacks %v", path, missing)
	}
	b := Baseline{Stamp: bj.Stamp}
	seen := make(map[string]bool, len(bj.Cases))
	for _, c := range bj.Cases {
		if c.CaseID == "" || seen[c.CaseID] {
			return Baseline{}, fmt.Errorf("evalbench: baseline %s: empty or repeated case id %q", path, c.CaseID)
		}
		if !caseHashPattern.MatchString(c.CaseHash) {
			return Baseline{}, fmt.Errorf("evalbench: baseline %s: case %q has case hash %q, want sha256:<64 hex>", path, c.CaseID, c.CaseHash)
		}
		if c.Depth != "" && c.Depth != evalscore.DepthLight && c.Depth != evalscore.DepthDeep {
			return Baseline{}, fmt.Errorf("evalbench: baseline %s: case %q has depth %q, want light, deep or none", path, c.CaseID, c.Depth)
		}
		if !c.Outcome.Known() {
			return Baseline{}, fmt.Errorf("evalbench: baseline %s: case %q has unknown outcome %q", path, c.CaseID, c.Outcome)
		}
		seen[c.CaseID] = true
		b.Cases = append(b.Cases, evalscore.CaseScore(c))
	}
	return b, nil
}

// WriteBaseline stores a result as a baseline at path.
func WriteBaseline(path string, stamp evalscore.Stamp, scores []evalscore.CaseScore) error {
	bj := baselineJSON{Stamp: stamp, Cases: []baselineCaseJSON{}}
	for _, s := range scores {
		c := baselineCaseJSON(s)
		if c.Found == nil {
			c.Found = []string{}
		}
		if c.Missed == nil {
			c.Missed = []string{}
		}
		bj.Cases = append(bj.Cases, c)
	}
	return writeJSON(path, bj)
}
