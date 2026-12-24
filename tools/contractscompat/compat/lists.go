package compat

import (
	"encoding/json"
	"fmt"
	"slices"
)

// manifestList is one of manifest.json's lists of what a later pull request
// may change in place (COMPATIBILITY.md, "Relaxations" and "Retiring a route
// or a definition").
type manifestList struct {
	name    string
	entries func(Manifest) []string
	names   string // what an entry names, and how it is written
	allows  string // what a listing lets a later pull request do
}

var manifestLists = []manifestList{
	{"openEnums", func(m Manifest) []string { return m.OpenEnums },
		`a node with an enum, "<surface path>#<json pointer>"`, "add a value to that enum"},
	{"openPatterns", func(m Manifest) []string { return m.OpenPatterns },
		`a node with a pattern, "<surface path>#<json pointer>"`, "widen that pattern"},
	{"retiredRoutes", func(m Manifest) []string { return m.RetiredRoutes },
		`a line of routes.golden, "METHOD /path"`, "remove that route"},
	{"retiredDefs", func(m Manifest) []string { return m.RetiredDefs },
		`a root $defs entry, "<surface path>#/$defs/<name>"`, "remove that definition"},
}

// checkLists reads every entry of the HEAD manifest's lists against the head
// tree, routes and files:
//
//   - one that names nothing there fails closed. A typo is caught in the
//     pull request that writes it, and an entry leaves with what it names:
//     one left behind would open a later enum or pattern, or let a later
//     route or definition go, of the same name, that nobody listed.
//   - one the MERGE-BASE manifest does not hold is reported, a PATCH, so the
//     review of the pull request that lists it sees what it allows later.
//
// The merge-base's own entries are not checked here: one that names nothing
// allows nothing, and refusing it would refuse the pull request that takes
// it out.
func checkLists(base, head Manifest, routes []byte, files map[string][]byte) ([]Finding, error) {
	named, err := listable(routes, files)
	if err != nil {
		return nil, err
	}
	var out []Finding
	for _, list := range manifestLists {
		for _, entry := range list.entries(head) {
			f := Finding{Pointer: "#/" + list.name}
			switch {
			case !named[list.name][entry]:
				f.RuleID, f.Severity = "fc-list-entry", SeverityFailClosed
				f.Message = fmt.Sprintf("head manifest.json: %s entry %q is not %s: an entry names what is still there, and is taken out with it", list.name, entry, list.names)
			case !slices.Contains(list.entries(base), entry):
				f.RuleID, f.Severity = "list-entry-added", SeverityPatch
				f.Message = fmt.Sprintf("%q is now listed: a later pull request may %s", entry, list.allows)
			default:
				continue
			}
			out = append(out, f)
		}
	}
	return out, nil
}

// listable is every entry each list could hold over one tree, by the list's
// name.
func listable(routes []byte, files map[string][]byte) (map[string]map[string]bool, error) {
	served, _ := parseRoutes("head", routes) // DiffRoutes reports a line it cannot read
	enums, patterns, defs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	// A union's members are never walked: each is a $ref or null
	// (COMPATIBILITY.md, "Permitted `oneOf`/`anyOf` shapes").
	var walk func(node any, entry string)
	walk = func(node any, entry string) {
		obj, _ := node.(map[string]any)
		// The value's type tells the keyword from a property that is merely
		// named "enum" or "pattern", whose value is a schema.
		if _, ok := obj["enum"].([]any); ok {
			enums[entry] = true
		}
		if _, ok := obj["pattern"].(string); ok {
			patterns[entry] = true
		}
		for key, child := range obj {
			walk(child, entry+"/"+jsonPointerEscape(key))
		}
	}
	for path, raw := range files {
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("parse head %s: %w", path, err)
		}
		walk(doc, path+"#")
		root, _ := doc["$defs"].(map[string]any)
		for name := range root {
			defs[path+"#/$defs/"+jsonPointerEscape(name)] = true
		}
	}
	return map[string]map[string]bool{
		"openEnums": enums, "openPatterns": patterns, "retiredRoutes": served, "retiredDefs": defs,
	}, nil
}

// allowRetired regrades to MINOR each removed route (row 40) and removed
// $defs entry (row 31) that m, the MERGE-BASE manifest, lists, and reports
// whether it regraded any: such a removal needs a MAJOR version bump. It
// regrades nothing else, so what still used a removed definition (a
// property, a union member, a retargeted $ref) keeps its own grade. A route
// that carries it is not among them: no $ref ties the two, so nothing here
// sees that a route which stays loses its body. Whoever lists a definition
// answers for that (COMPATIBILITY.md, "Retiring a route or a definition").
func (m Manifest) allowRetired(findings []Finding) bool {
	allowed := false
	for i, f := range findings {
		var list string
		switch {
		case f.RuleID == "40" && slices.Contains(m.RetiredRoutes, f.Pointer):
			list = "retiredRoutes"
		case f.RuleID == "31" && slices.Contains(m.RetiredDefs, f.Surface+f.Pointer):
			list = "retiredDefs"
		default:
			continue
		}
		findings[i].Severity = SeverityMinor
		findings[i].Message += ", listed in the merge-base manifest's " + list
		allowed = true
	}
	return allowed
}
