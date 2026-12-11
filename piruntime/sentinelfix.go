package piruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// sentinelFixEditPatterns is §17.2's list: the paths a sentinel auto-fix
// may edit, test and documentation files only. Fixed, not per repository.
// The one copy: OpenCode's sentinel-fix agent is configured from it
// (internal/adapters/outbound/opencode, until OpenCode's removal, §45.3),
// and Narvi's pi extension reads it from SentinelFixPathsFile, rendered
// from it by `make pi-extension-data`. §17.4's merge gate classifies paths
// by an implementation of its own (internal/domain/sentinelfix), on
// purpose.
var sentinelFixEditPatterns = []string{
	"**/*_test.go",
	"**/testdata/**",
	"docs/**",
	"**/*.md",
	"**/*.mdx",
}

// SentinelFixEditPatterns returns §17.2's list, a fresh slice, in order.
//
// Each pattern is a path relative to a repository, "/"-separated, in a
// closed grammar (ValidSentinelFixPattern): a segment "**" stands for any
// number of whole segments, none included; "*" within a segment for any
// run of characters but "/", the empty run and a leading "." included;
// every other character is itself, case included. The pi extension's
// matcher implements exactly this grammar, and refuses a list holding
// anything else.
func SentinelFixEditPatterns() []string { return slices.Clone(sentinelFixEditPatterns) }

// SentinelFixPathsFile is the file, beside the extension's index.ts, the
// extension reads the list from: SentinelFixPathsJSON's bytes, never
// edited by hand.
const SentinelFixPathsFile = "sentinel-fix-paths.json"

// sentinelFixPaths is SentinelFixPathsFile's shape.
type sentinelFixPaths struct {
	GeneratedBy string   `json:"generatedBy"`
	Patterns    []string `json:"patterns"`
}

// sentinelFixPathsOrigin is what the file says of where it comes from.
const sentinelFixPathsOrigin = "piruntime.SentinelFixEditPatterns, by make pi-extension-data; never edit by hand"

// ErrInvalidSentinelFixPattern is wrapped by every refusal of
// SentinelFixPathsJSON.
var ErrInvalidSentinelFixPattern = errors.New("piruntime: invalid sentinel-fix pattern")

// SentinelFixPathsJSON renders SentinelFixPathsFile: the list, indented,
// with a final newline. It refuses an empty list, or a pattern outside the
// grammar, so the extension is never handed one its matcher would read
// otherwise.
func SentinelFixPathsJSON() ([]byte, error) {
	patterns := SentinelFixEditPatterns()
	if len(patterns) == 0 {
		return nil, fmt.Errorf("%w: the list is empty", ErrInvalidSentinelFixPattern)
	}
	for _, p := range patterns {
		if !ValidSentinelFixPattern(p) {
			return nil, fmt.Errorf("%w: %q is outside the grammar", ErrInvalidSentinelFixPattern, p)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(sentinelFixPaths{GeneratedBy: sentinelFixPathsOrigin, Patterns: patterns}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ValidSentinelFixPattern reports whether p is within the grammar
// SentinelFixEditPatterns states: "/"-separated segments, none empty, "."
// or "..", each either "**" or a run of characters holding no "**" and
// none of ? [ ] { } \ ! (which other glob dialects read as operators).
func ValidSentinelFixPattern(p string) bool {
	if p == "" {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		switch {
		case seg == "**":
		case seg == "", seg == ".", seg == "..":
			return false
		case strings.Contains(seg, "**"), strings.ContainsAny(seg, `?[]{}\!`):
			return false
		}
	}
	return true
}
