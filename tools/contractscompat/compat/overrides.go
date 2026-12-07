package compat

import (
	"encoding/json"
	"fmt"
	"sort"
)

// A by-suffix surface's directionOverrides (COMPATIBILITY.md, "Direction
// vocabulary") give a root $defs entry whose name cannot say its direction
// a fixed one. They are governed like the surface's own direction (C1):
//
//   - an override is valid only on a by-suffix row, with a value among
//     platform-to-client, client-to-platform and both, naming a $defs
//     entry of that side's own file; anything else fails closed
//     (fc-direction-override), on either side of the diff;
//   - a def the base file already holds is graded under the BASE
//     manifest's override (or its suffix, when base has none), never
//     head's, and an override added, removed or changed for a def present
//     on both sides is row 44, MAJOR, exactly as a flipped surface
//     direction is -- so no PR can regrade a def in the same diff that
//     changes it;
//   - a def new in head is graded under head's override, as a brand-new
//     surface's direction is read from head: there is no earlier grading
//     for it to escape.

// validateDirectionOverrides returns one fail-closed finding per invalid
// override on m's rows, side naming the manifest ("base" or "head") and
// files that side's schema files.
func validateDirectionOverrides(side string, m Manifest, files map[string][]byte) ([]Finding, error) {
	var out []Finding
	for _, s := range m.Surfaces {
		if len(s.DirectionOverrides) == 0 {
			continue
		}
		fail := func(ptr, format string, args ...any) {
			out = append(out, Finding{
				RuleID:   "fc-direction-override",
				Severity: SeverityFailClosed,
				Surface:  s.Path,
				Pointer:  ptr,
				Message:  side + " manifest.json: " + fmt.Sprintf(format, args...),
			})
		}
		if s.Direction != DirectiveBySuffix {
			fail("#", "directionOverrides on a %q surface: only a by-suffix surface may override a definition's direction", s.Direction)
			continue
		}
		names, err := defNamesOf(files[s.Path])
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", side, s.Path, err)
		}
		for _, name := range sortedNames(s.DirectionOverrides) {
			ptr := "#/$defs/" + jsonPointerEscape(name)
			if _, err := fixedDirection(s.DirectionOverrides[name]); err != nil {
				fail(ptr, "directionOverrides gives %q the direction %q; it must be platform-to-client, client-to-platform or both", name, s.DirectionOverrides[name])
			}
			if !names[name] {
				fail(ptr, "directionOverrides names %q, which is not a $defs entry of %s", name, s.Path)
			}
		}
	}
	return out, nil
}

// effectiveOverrides is the override each def is graded under: base's
// for a def baseDefs holds, head's for one it does not. An override whose
// value is not a direction is left out; validateDirectionOverrides has
// already failed the run closed on it.
func effectiveOverrides(base, head ManifestSurface, baseDefs map[string]bool) map[string]Direction {
	out := map[string]Direction{}
	for name, v := range base.DirectionOverrides {
		if d, err := fixedDirection(v); err == nil && baseDefs[name] {
			out[name] = d
		}
	}
	for name, v := range head.DirectionOverrides {
		if d, err := fixedDirection(v); err == nil && !baseDefs[name] {
			out[name] = d
		}
	}
	return out
}

// overrideChanges is row 44 for a def present on both sides whose
// override was added, removed or changed between the base and head
// manifest rows.
func overrideChanges(base, head ManifestSurface, baseDefs, headDefs map[string]bool) []Finding {
	names := map[string]string{}
	for n := range base.DirectionOverrides {
		names[n] = n
	}
	for n := range head.DirectionOverrides {
		names[n] = n
	}
	var out []Finding
	for _, name := range sortedNames(names) {
		if !baseDefs[name] || !headDefs[name] {
			continue
		}
		from, to := overrideOrSuffix(base.DirectionOverrides, name), overrideOrSuffix(head.DirectionOverrides, name)
		if from == to {
			continue
		}
		out = append(out, Finding{
			RuleID:   "44",
			Severity: SeverityMajor,
			Surface:  head.Path,
			Pointer:  "#/$defs/" + jsonPointerEscape(name),
			Message:  fmt.Sprintf("manifest direction override of %s changed: %s -> %s", name, from, to),
		})
	}
	return out
}

func overrideOrSuffix(overrides map[string]string, name string) string {
	if v, ok := overrides[name]; ok {
		return v
	}
	return DirectiveBySuffix
}

// defNamesOf returns the names of a schema file's root $defs entries.
func defNamesOf(raw []byte) (map[string]bool, error) {
	var doc struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse schema: %w", err)
	}
	out := make(map[string]bool, len(doc.Defs))
	for n := range doc.Defs {
		out[n] = true
	}
	return out, nil
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
