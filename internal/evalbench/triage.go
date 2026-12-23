package evalbench

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// TriageFromDiff computes a case's triage signals from its full diff with
// production's own parsers: the changed paths reviewcontext.Fetch
// extracts (reviewtriage.ExtractChangedPaths), each file's added and
// deleted lines (reviewtriage.ExtractFileLines, as the triage's signal
// assembly reads them), and their sums as the additions and deletions.
func TriageFromDiff(diff string) Triage {
	t := Triage{ChangedPaths: []string{}, FileLines: []FileLines{}}
	if paths := reviewtriage.ExtractChangedPaths(diff); paths != nil {
		t.ChangedPaths = paths
	}
	for _, f := range reviewtriage.ExtractFileLines(diff) {
		t.FileLines = append(t.FileLines, FileLines(f))
		t.Additions += f.Added
		t.Deletions += f.Deleted
	}
	return t
}

// diffFile is the name a case's diff carries in a diff directory: the
// output of `git diff <base>...<head>` (make eval-triage writes them).
func diffFile(dir, caseID string) string { return filepath.Join(dir, caseID+".diff") }

// CheckTriage recomputes every case's triage signals from its diff in
// diffDir and returns one error per case whose stored signals differ,
// whose diff is missing (a commit that could not be read, never a case to
// skip), or whose diff is longer than production reads
// (githubapi.MaxPRDiffResponseBytes: production cuts it and routes the
// review deep, which signals from the whole diff would not say). It
// refuses an empty case list. Run in CI's fast-checks job (make
// eval-triage), which the required checks job needs, it keeps a stored
// signal from outliving a change to production's parsers.
func CheckTriage(cases []Case, diffDir string) []error {
	if len(cases) == 0 {
		return []error{errors.New("evalbench: no case to check")}
	}
	var errs []error
	for _, c := range cases {
		raw, err := os.ReadFile(diffFile(diffDir, c.ID))
		if err != nil {
			errs = append(errs, fmt.Errorf("evalbench: case %s: read its diff: %w", c.ID, err))
			continue
		}
		if len(raw) > githubapi.MaxPRDiffResponseBytes {
			errs = append(errs, fmt.Errorf("evalbench: case %s: its diff is %d bytes, past the %d production reads before cutting it", c.ID, len(raw), githubapi.MaxPRDiffResponseBytes))
			continue
		}
		if got := TriageFromDiff(string(raw)); !reflect.DeepEqual(normalizeTriage(c.Triage), normalizeTriage(got)) {
			errs = append(errs, fmt.Errorf("evalbench: case %s: its stored triage signals differ from its diff's (%d files, +%d/-%d stored; %d files, +%d/-%d now): regenerate them with EVAL_TRIAGE_UPDATE=1 make eval-triage",
				c.ID, len(c.Triage.FileLines), c.Triage.Additions, c.Triage.Deletions, len(got.FileLines), got.Additions, got.Deletions))
		}
	}
	return errs
}

func normalizeTriage(t Triage) Triage {
	if t.ChangedPaths == nil {
		t.ChangedPaths = []string{}
	}
	if t.FileLines == nil {
		t.FileLines = []FileLines{}
	}
	return t
}

// UpdateTriage rewrites the triage signals of every case file in casesDir
// from its diff in diffDir, re-encoding the whole file canonically.
func UpdateTriage(casesDir, diffDir string) error {
	paths, err := filepath.Glob(filepath.Join(casesDir, "*.json"))
	if err != nil {
		return fmt.Errorf("evalbench: list cases: %w", err)
	}
	sort.Strings(paths)
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("evalbench: read case %s: %w", p, err)
		}
		var c Case
		if err := decodeStrict(raw, &c); err != nil {
			return fmt.Errorf("evalbench: decode case %s: %w", p, err)
		}
		diff, err := os.ReadFile(diffFile(diffDir, c.ID))
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("evalbench: case %s has no diff in %s", c.ID, diffDir)
		}
		if err != nil {
			return fmt.Errorf("evalbench: read the diff of %s: %w", c.ID, err)
		}
		c.Triage = TriageFromDiff(string(diff))
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(c); err != nil {
			return fmt.Errorf("evalbench: encode case %s: %w", c.ID, err)
		}
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			return fmt.Errorf("evalbench: write case %s: %w", p, err)
		}
	}
	return nil
}
