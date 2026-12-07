package skilllint

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// skill is one skill's directory: its SKILL.md and every file under it,
// keyed by its path relative to the directory.
type skill struct {
	dir     string // "" when SKILL.md sits at the scanned root
	skillMD string // SKILL.md's full path
	files   map[string]File
	dirs    map[string]bool
	// strict is true when the skill is linted under the strict profile.
	strict bool
}

// newSkill gathers the skill whose SKILL.md is at skillMD. It is linted
// under the strict profile when strict names its directory.
func newSkill(skillMD string, byPath map[string]File, strict map[string]bool) *skill {
	s := &skill{skillMD: skillMD, files: map[string]File{}, dirs: map[string]bool{"": true}}
	if d := path.Dir(skillMD); d != "." {
		s.dir = d
		s.strict = strict[path.Base(d)]
	}
	for p, f := range byPath {
		rel, ok := s.rel(p)
		if !ok {
			continue
		}
		s.files[rel] = f
		for d := path.Dir(rel); d != "."; d = path.Dir(d) {
			s.dirs[d] = true
		}
	}
	return s
}

// rel returns p relative to the skill's directory, and whether p is under
// it.
func (s *skill) rel(p string) (string, bool) {
	if s.dir == "" {
		return p, true
	}
	return strings.CutPrefix(p, s.dir+"/")
}

func (s *skill) full(rel string) string {
	if s.dir == "" {
		return rel
	}
	return s.dir + "/" + rel
}

// The open format's frontmatter fields.
var knownFields = map[string]bool{
	"name": true, "description": true, "license": true,
	"compatibility": true, "metadata": true, "allowed-tools": true,
}

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// lint returns the skill's findings and the estimated tokens of its name
// and description, what the set budget counts.
func (s *skill) lint() ([]Finding, int) {
	f := s.files[SkillFile]
	if f.Symlink {
		return []Finding{newFinding(RuleFrontmatter, s.skillMD, 0,
			"SKILL.md is a symlink (to %q); a skill's SKILL.md is a regular file", f.Target)}, 0
	}
	var out []Finding
	add := func(rule string, line int, format string, args ...any) {
		out = append(out, newFinding(rule, s.skillMD, line, format, args...))
	}

	doc := splitFrontmatter(f.Content)
	tokens := 0
	switch {
	case !doc.opened:
		add(RuleFrontmatter, 1, "SKILL.md does not open with a frontmatter: its first line is not ---")
	case !doc.closed:
		add(RuleFrontmatter, 1, "the frontmatter opened on line 1 is never closed by a --- line")
	default:
		tokens = s.lintFrontmatter(doc, add)
	}

	lines, cut := bodyLines(doc.body)
	if lines > MaxBodyLines {
		add(RuleBodyLines, doc.bodyLine+MaxBodyLines, "the body holds %d lines, over the %d the open format recommends; this is its line %d. Move detail into files the body links to",
			lines, MaxBodyLines, MaxBodyLines+1)
	}
	if bt := EstimateTokens(len(doc.body)); bt > MaxBodyTokens {
		add(RuleBodyTokens, doc.bodyLine+cut, "the body holds %d estimated tokens (ceil(UTF-8 bytes / 4)), over the %d the open format recommends; it passes them on this line. Move detail into files the body links to",
			bt, MaxBodyTokens)
	}

	for _, l := range bodyLinks(doc.body, doc.bodyLine) {
		out = append(out, s.checkLink(l)...)
	}
	out = append(out, s.checkSymlinks()...)
	out = append(out, s.lintProcedures(doc)...)
	out = append(out, s.lintContract()...)
	return out, tokens
}

// finding is a finding of rule at the severity the skill's profile gives
// it, its message saying so when the strict profile raised it.
func (s *skill) finding(rule, p string, line int, format string, args ...any) Finding {
	r, _ := lookupRule(rule)
	f := Finding{Rule: rule, Severity: r.severityOf(s.strict), Path: p, Line: line, Message: fmt.Sprintf(format, args...)}
	if s.strict && r.StrictSeverity != r.Severity {
		f.Message += " (the skill is linted under the strict profile)"
	}
	return f
}

// lintFrontmatter checks the open format's fields and returns the
// estimated tokens of the name and description.
func (s *skill) lintFrontmatter(doc document, add func(string, int, string, ...any)) int {
	var root yaml.Node
	if err := yaml.Unmarshal(doc.frontmatter, &root); err != nil {
		line, msg := yamlErrorLine(err.Error())
		add(RuleFrontmatter, line+doc.frontmatterLine-1, "the frontmatter does not parse as YAML: %s", msg)
		return 0
	}
	// An empty frontmatter is an empty mapping: its fields are missing.
	var m *yaml.Node
	if len(root.Content) > 0 {
		m = root.Content[0]
		if m.Kind != yaml.MappingNode {
			add(RuleFrontmatter, m.Line+doc.frontmatterLine-1, "the frontmatter is not a mapping of fields")
			return 0
		}
	} else {
		m = &yaml.Node{Kind: yaml.MappingNode}
	}
	at := func(n *yaml.Node) int { return n.Line + doc.frontmatterLine - 1 }

	seen := map[string]int{}
	var name, description *yaml.Node
	var nameLine, descriptionLine int
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		key, ok := stringValue(k)
		if !ok {
			add(RuleFrontmatter, at(k), "a frontmatter key is not a string")
			continue
		}
		if first, dup := seen[key]; dup {
			add(RuleFrontmatter, at(k), "the field %q is set twice, first on line %d", key, first)
			continue
		}
		seen[key] = at(k)
		switch key {
		case "name":
			name, nameLine = v, at(k)
		case "description":
			description, descriptionLine = v, at(k)
		case "license", "allowed-tools":
			if _, ok := stringValue(v); !ok {
				add(RuleFrontmatter, at(k), "%s must be a string", key)
			}
		case "compatibility":
			c, ok := stringValue(v)
			switch {
			case !ok:
				add(RuleCompatibility, at(k), "compatibility must be a string")
			case utf8.RuneCountInString(c) > MaxCompatibilityChars:
				add(RuleCompatibility, at(k), "compatibility holds %d characters, over %d", utf8.RuneCountInString(c), MaxCompatibilityChars)
			}
		case "metadata":
			checkMetadata(v, at, add)
		default:
			if !knownFields[key] {
				add(RuleUnknownField, at(k), "%q is not a field of the open format, whose fields are name, description, license, compatibility, metadata and allowed-tools; a client may ignore it. Put it under metadata", key)
			}
		}
	}

	nameText, nameOK := "", false
	if name == nil {
		add(RuleName, 1, "the frontmatter has no name")
	} else {
		nameText, nameOK = stringValue(name)
		switch n := utf8.RuneCountInString(nameText); {
		case !nameOK:
			add(RuleName, nameLine, "name must be a string")
		case n == 0:
			add(RuleName, nameLine, "name is empty")
		case n > MaxNameChars:
			add(RuleName, nameLine, "name holds %d characters, over %d", n, MaxNameChars)
		case !namePattern.MatchString(nameText):
			add(RuleName, nameLine, "name %q must hold only a-z, 0-9 and single inner hyphens, with no leading or trailing hyphen", nameText)
		}
		if nameOK && nameText != "" {
			switch dirName := path.Base(s.dir); {
			case s.dir == "":
				add(RuleNameDirectory, nameLine, "SKILL.md sits at the scanned root, so its directory has no name to compare name %q with: lint the directory that holds the skill", nameText)
			case nameText != dirName:
				add(RuleNameDirectory, nameLine, "name %q differs from its directory's name %q", nameText, dirName)
			}
		}
	}

	descriptionText, descriptionOK := "", false
	if description == nil {
		add(RuleDescription, 1, "the frontmatter has no description")
	} else {
		descriptionText, descriptionOK = stringValue(description)
		switch n := utf8.RuneCountInString(descriptionText); {
		case !descriptionOK:
			add(RuleDescription, descriptionLine, "description must be a string")
		case strings.TrimSpace(descriptionText) == "":
			add(RuleDescription, descriptionLine, "description is empty")
		case n > MaxDescriptionChars:
			add(RuleDescription, descriptionLine, "description holds %d characters, over %d", n, MaxDescriptionChars)
		}
	}

	tokens := EstimateTokens(len(nameText) + len(descriptionText))
	if tokens > MaxNameDescriptionTokens {
		line := cmpOr(descriptionLine, nameLine, 1)
		add(RuleNameDescriptionBudget, line, "the name and description hold %d estimated tokens (ceil(UTF-8 bytes / 4)), over the %d the open format recommends for what every session loads",
			tokens, MaxNameDescriptionTokens)
	}
	return tokens
}

func checkMetadata(v *yaml.Node, at func(*yaml.Node) int, add func(string, int, string, ...any)) {
	v = deref(v)
	if v.Kind != yaml.MappingNode {
		add(RuleMetadata, at(v), "metadata must be a mapping of strings to strings")
		return
	}
	for i := 0; i+1 < len(v.Content); i += 2 {
		k, val := v.Content[i], v.Content[i+1]
		key, ok := stringValue(k)
		if !ok {
			add(RuleMetadata, at(k), "a metadata key is not a string")
			continue
		}
		if _, ok := stringValue(val); !ok {
			add(RuleMetadata, at(k), "metadata %q must be a string; quote it", key)
		}
	}
}

func deref(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		return n.Alias
	}
	return n
}

// stringValue returns a scalar's text when YAML reads it as a string: a
// number, a boolean or a null is not one.
func stringValue(n *yaml.Node) (string, bool) {
	n = deref(n)
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
		return "", false
	}
	return n.Value, true
}

func cmpOr(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

var yamlLinePattern = regexp.MustCompile(`^yaml: line (\d+): (.*)$`)

// yamlErrorLine splits a YAML error into the frontmatter's line it names
// (1 when it names none) and the rest of its message.
func yamlErrorLine(msg string) (int, string) {
	if m := yamlLinePattern.FindStringSubmatch(msg); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 1 {
			return n, m[2]
		}
	}
	return 1, strings.TrimPrefix(msg, "yaml: ")
}

// document is a SKILL.md split into its frontmatter and its body.
type document struct {
	opened, closed  bool
	frontmatter     []byte
	frontmatterLine int // the file's line holding the frontmatter's first line
	body            []byte
	bodyLine        int // the file's line holding the body's first line
}

var bom = []byte("\xef\xbb\xbf")

// splitFrontmatter splits content at the --- lines that open and close the
// frontmatter. With no frontmatter, or one never closed, the whole file is
// the body.
func splitFrontmatter(content []byte) document {
	content = bytes.TrimPrefix(content, bom)
	whole := document{body: content, bodyLine: 1, frontmatterLine: 2}
	first, rest, ok := bytes.Cut(content, []byte("\n"))
	if !isDelimiter(first) {
		return whole
	}
	whole.opened = true
	if !ok {
		return whole
	}
	offset := len(first) + 1
	line := 2
	for len(rest) > 0 {
		l, after, more := bytes.Cut(rest, []byte("\n"))
		if isDelimiter(l) {
			doc := document{
				opened: true, closed: true,
				frontmatter:     content[len(first)+1 : offset],
				frontmatterLine: 2,
				body:            after,
				bodyLine:        line + 1,
			}
			if !more {
				doc.body = nil
			}
			return doc
		}
		offset += len(l) + 1
		rest = after
		line++
	}
	return whole
}

func isDelimiter(line []byte) bool {
	return string(bytes.TrimRight(line, " \t\r")) == "---"
}

// bodyLines counts the body's lines and returns the 0-based index of the
// line on which its estimated tokens pass MaxBodyTokens (0 when they never
// do).
func bodyLines(body []byte) (int, int) {
	if len(body) == 0 {
		return 0, 0
	}
	n := bytes.Count(body, []byte("\n"))
	if body[len(body)-1] != '\n' {
		n++
	}
	limit := MaxBodyTokens * 4
	if len(body) <= limit {
		return n, 0
	}
	return n, bytes.Count(body[:limit], []byte("\n"))
}

// checkSymlinks reports every symlink under the skill's directory that
// leaves it, whether the body links to it or not: anything read through it
// is outside the skill.
func (s *skill) checkSymlinks() []Finding {
	var rels []string
	for rel, f := range s.files {
		if f.Symlink {
			rels = append(rels, rel)
		}
	}
	slices.Sort(rels)
	var out []Finding
	for _, rel := range rels {
		res := s.resolve(rel)
		switch {
		case res.loops:
			out = append(out, newFinding(RuleLinkSymlink, s.full(rel), 0,
				"the symlink points to %q through symlinks that loop", s.files[rel].Target))
		case res.escapes:
			out = append(out, newFinding(RuleLinkSymlink, s.full(rel), 0,
				"the symlink points to %q, which leaves the skill's directory %q", s.files[rel].Target, s.dirName()))
		}
	}
	return out
}

func (s *skill) dirName() string {
	if s.dir == "" {
		return "."
	}
	return s.dir
}
