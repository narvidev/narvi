package piruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/sentinelfix"
)

// TestSentinelFixEditPatterns: §17.2's list, the same globs in the same
// order as OpenCode's sentinel-fix agent was configured with, returned as
// a copy a caller cannot change the list through.
func TestSentinelFixEditPatterns(t *testing.T) {
	want := []string{"**/*_test.go", "**/testdata/**", "docs/**", "**/*.md", "**/*.mdx"}
	got := SentinelFixEditPatterns()
	if !slices.Equal(got, want) {
		t.Fatalf("SentinelFixEditPatterns() = %q, want %q", got, want)
	}
	got[0] = "**/*.go"
	if again := SentinelFixEditPatterns(); again[0] != want[0] {
		t.Error("SentinelFixEditPatterns returns its own slice")
	}
	for _, p := range want {
		if !ValidSentinelFixPattern(p) {
			t.Errorf("%q is outside the grammar", p)
		}
	}
}

// TestValidSentinelFixPattern: the grammar the extension's matcher reads
// holds "**" segments, "*" within a segment and literals, nothing else; the
// shared table's rows, which the extension's own test checks too.
func TestValidSentinelFixPattern(t *testing.T) {
	grammar := readVectorTable(t).Grammar
	valid := map[bool]int{}
	for _, g := range grammar {
		if got := ValidSentinelFixPattern(g.Pattern); got != g.Valid {
			t.Errorf("ValidSentinelFixPattern(%q) = %v, the table says %v", g.Pattern, got, g.Valid)
		}
		valid[g.Valid]++
	}
	if valid[true] == 0 || valid[false] == 0 {
		t.Errorf("the grammar table holds %d valid and %d invalid patterns, want both", valid[true], valid[false])
	}
}

// TestSentinelPatternsGenerated: the committed extension/
// sentinel-fix-paths.json is exactly what `make pi-extension-data`
// renders from SentinelFixEditPatterns, so the extension reads the Go
// list and nothing else; a stale file fails here as in CI.
func TestSentinelPatternsGenerated(t *testing.T) {
	committed, err := fs.ReadFile(files, "extension/"+SentinelFixPathsFile)
	if err != nil {
		t.Fatalf("the extension's %s is missing (run make pi-extension-data): %v", SentinelFixPathsFile, err)
	}
	want, err := SentinelFixPathsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committed, want) {
		t.Fatalf("extension/%s is stale against SentinelFixEditPatterns: run make pi-extension-data and commit it\ncommitted:\n%s\ngenerated:\n%s", SentinelFixPathsFile, committed, want)
	}
	var got sentinelFixPaths
	dec := json.NewDecoder(bytes.NewReader(committed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Patterns, SentinelFixEditPatterns()) {
		t.Errorf("the file's patterns %q, want %q", got.Patterns, SentinelFixEditPatterns())
	}
}

// TestSentinelFixPathsJSON_RefusesOutsideTheGrammar: a list the
// extension's matcher would read otherwise, or an empty one, is never
// rendered.
func TestSentinelFixPathsJSON_RefusesOutsideTheGrammar(t *testing.T) {
	saved := sentinelFixEditPatterns
	t.Cleanup(func() { sentinelFixEditPatterns = saved })
	for _, list := range [][]string{nil, {"**/*.md", "src/[a-z].go"}, {"docs/**", "/etc/**"}} {
		sentinelFixEditPatterns = list
		if data, err := SentinelFixPathsJSON(); !errors.Is(err, ErrInvalidSentinelFixPattern) {
			t.Errorf("SentinelFixPathsJSON() over %q = %s, %v; want a refusal", list, data, err)
		}
	}
}

// vectorTable is testdata/sentinel-fix-path-vectors.json, which the
// extension's own test reads too.
type vectorTable struct {
	About   string `json:"about"`
	Grammar []struct {
		Pattern string `json:"pattern"`
		Valid   bool   `json:"valid"`
	} `json:"grammar"`
	Vectors []struct {
		Path    string `json:"path"`
		Allowed bool   `json:"allowed"`
	} `json:"vectors"`
}

func readVectorTable(t *testing.T) vectorTable {
	t.Helper()
	raw, err := os.ReadFile("testdata/sentinel-fix-path-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var table vectorTable
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&table); err != nil {
		t.Fatal(err)
	}
	return table
}

// matchSentinelPattern is the grammar SentinelFixEditPatterns states,
// written in Go: "**" any number of whole segments, a segment otherwise
// matched by path.Match, which reads "*" as any run of characters but "/"
// and, the grammar holding no other operator, everything else as itself.
func matchSentinelPattern(pattern, p string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(p, "/"))
}

func matchSegments(pattern, segments []string) bool {
	if len(pattern) == 0 {
		return len(segments) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(segments); i++ {
			if matchSegments(pattern[1:], segments[i:]) {
				return true
			}
		}
		return false
	}
	if len(segments) == 0 {
		return false
	}
	ok, err := path.Match(pattern[0], segments[0])
	return err == nil && ok && matchSegments(pattern[1:], segments[1:])
}

// TestSentinelFixPathVectors: the vector table, which the extension's own
// test checks its matcher against too, holds for the list in Go; every
// path it allows, §17.4's merge gate (a separate implementation, the
// authority) classifies as test or documentation as well, so the guard is
// never wider than the gate; and every pattern decides at least one row.
func TestSentinelFixPathVectors(t *testing.T) {
	vectors := readVectorTable(t).Vectors
	patterns := SentinelFixEditPatterns()
	outcomes := map[bool]int{}
	decides := map[string]bool{}
	for _, v := range vectors {
		var matched []string
		for _, p := range patterns {
			if matchSentinelPattern(p, v.Path) {
				matched = append(matched, p)
			}
		}
		if got := len(matched) > 0; got != v.Allowed {
			t.Errorf("%q: allowed = %v (matched by %q), the table says %v", v.Path, got, matched, v.Allowed)
		}
		if v.Allowed && !sentinelfix.IsTestOrDocPath(v.Path) {
			t.Errorf("%q is allowed by the list but not a test or doc path to the merge gate", v.Path)
		}
		if len(matched) == 1 {
			decides[matched[0]] = true
		}
		outcomes[v.Allowed]++
	}
	if outcomes[true] == 0 || outcomes[false] == 0 {
		t.Errorf("the table holds %d allowed and %d refused paths, want both", outcomes[true], outcomes[false])
	}
	for _, p := range patterns {
		if !decides[p] {
			t.Errorf("no row of the table is allowed by %q alone", p)
		}
	}
}
