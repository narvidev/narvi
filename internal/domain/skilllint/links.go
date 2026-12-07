package skilllint

import (
	"net/url"
	"regexp"
	"strings"
)

// link is a link or image destination found in a SKILL.md's body.
type link struct {
	line   int
	target string
}

// referenceDefinition matches a link reference definition, `[label]: dest`;
// a footnote, `[^1]: text`, is not one.
var referenceDefinition = regexp.MustCompile(`^ {0,3}\[([^\]^][^\]]*)\]:[ \t]*(<[^>]*>|\S+)`)

// bodyLinks returns the destination of every inline link and image
// (`[text](dest)`, `![alt](dest)`) and every link reference definition in
// the body, with the file's line it sits on. Fenced code blocks and code
// spans are skipped: what they hold is code, not a link.
func bodyLinks(body []byte, firstLine int) []link {
	var out []link
	fence := ""
	for i, raw := range strings.Split(string(body), "\n") {
		ln := firstLine + i
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) <= 3 {
			if run := fenceRun(trimmed); run != "" {
				switch {
				case fence == "":
					fence = run
					continue
				case run[0] == fence[0] && len(run) >= len(fence) && strings.TrimSpace(trimmed[len(run):]) == "":
					fence = ""
					continue
				}
			}
		}
		if fence != "" {
			continue
		}
		line = blankCodeSpans(line)
		if m := referenceDefinition.FindStringSubmatch(line); m != nil {
			out = append(out, link{ln, strings.TrimSuffix(strings.TrimPrefix(m[2], "<"), ">")})
			continue
		}
		for _, t := range inlineDestinations(line) {
			out = append(out, link{ln, t})
		}
	}
	return out
}

// fenceRun returns the run of backticks or tildes opening a code fence, at
// least three long; "" when the line opens none.
func fenceRun(s string) string {
	if !strings.HasPrefix(s, "```") && !strings.HasPrefix(s, "~~~") {
		return ""
	}
	n := 0
	for n < len(s) && s[n] == s[0] {
		n++
	}
	return s[:n]
}

// blankCodeSpans replaces every code span, its backticks included, with
// spaces. A run of backticks with no closing run of the same length is
// literal text and stays.
func blankCodeSpans(s string) string {
	b := []byte(s)
	for i := 0; i < len(b); {
		if b[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(b) && b[i+n] == '`' {
			n++
		}
		closing := -1
		for j := i + n; j < len(b); {
			if b[j] != '`' {
				j++
				continue
			}
			m := 0
			for j+m < len(b) && b[j+m] == '`' {
				m++
			}
			if m == n {
				closing = j
				break
			}
			j += m
		}
		if closing < 0 {
			i += n
			continue
		}
		end := closing + n
		for k := i; k < end; k++ {
			b[k] = ' '
		}
		i = end
	}
	return string(b)
}

// inlineDestinations returns the destination following each `](` on the
// line, so an image nested in a link's text yields both destinations.
func inlineDestinations(line string) []string {
	var out []string
	for i := 0; i < len(line); {
		j := strings.Index(line[i:], "](")
		if j < 0 {
			break
		}
		start := i + j + 2
		dest, end := destination(line, start)
		if dest != "" {
			out = append(out, dest)
		}
		i = max(end, start)
	}
	return out
}

// destination reads a link destination starting at i: `<...>`, or a run
// with no space and balanced parentheses. A backslash escapes the next
// character.
func destination(s string, i int) (string, int) {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i < len(s) && s[i] == '<' {
		end := strings.IndexByte(s[i:], '>')
		if end < 0 {
			return "", i + 1
		}
		return s[i+1 : i+end], i + end + 1
	}
	var b strings.Builder
	depth := 0
	j := i
loop:
	for ; j < len(s); j++ {
		c := s[j]
		switch {
		case c == '\\' && j+1 < len(s):
			j++
			b.WriteByte(s[j])
			continue
		case c == ' ' || c == '\t':
			break loop
		case c == '(':
			depth++
		case c == ')':
			if depth == 0 {
				break loop
			}
			depth--
		}
		b.WriteByte(c)
	}
	return b.String(), j
}

var (
	schemePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	drivePattern  = regexp.MustCompile(`^[A-Za-z]:[/\\]`)
)

// localTarget returns the path a link destination names inside the skill:
// skip is true for a URL, a pure fragment or an empty destination, which
// name no file of the skill; absolute is true for an absolute path, a
// file: URL or a drive letter.
func localTarget(dest string) (p string, absolute, skip bool) {
	if k := strings.IndexAny(dest, "#?"); k >= 0 {
		dest = dest[:k]
	}
	if dest == "" || strings.HasPrefix(dest, "//") {
		return "", false, true
	}
	if m := schemePattern.FindString(dest); m != "" {
		scheme := strings.ToLower(strings.TrimSuffix(m, ":"))
		if scheme == "file" || len(scheme) == 1 {
			return dest, true, false
		}
		return "", false, true
	}
	if u, err := url.PathUnescape(dest); err == nil {
		dest = u
	}
	if strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, `\`) {
		return dest, true, false
	}
	return dest, false, false
}

// checkLink holds one body link to the link rules.
func (s *skill) checkLink(l link) []Finding {
	p, absolute, skip := localTarget(l.target)
	if skip {
		return nil
	}
	if absolute {
		return []Finding{newFinding(RuleLinkAbsolute, s.skillMD, l.line,
			"link %q names an absolute path; a skill links to its own files by relative path", l.target)}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return []Finding{newFinding(RuleLinkParent, s.skillMD, l.line,
				"link %q goes through '..'; a skill links only to files inside its own directory", l.target)}
		}
	}
	res := s.resolve(p)
	switch {
	case res.loops:
		return []Finding{newFinding(RuleLinkSymlink, s.skillMD, l.line,
			"link %q goes through symlinks that loop", l.target)}
	case res.escapes:
		return []Finding{newFinding(RuleLinkSymlink, s.skillMD, l.line,
			"link %q goes through the symlink %q, which leaves the skill's directory", l.target, s.full(res.via))}
	case !s.exists(res.path):
		return []Finding{newFinding(RuleLinkMissing, s.skillMD, l.line,
			"link %q names a file the skill's directory does not hold", l.target)}
	}
	return nil
}

// exists reports whether rel, resolved, is a file or a directory of the
// skill.
func (s *skill) exists(rel string) bool {
	if s.dirs[rel] {
		return true
	}
	f, ok := s.files[rel]
	return ok && !f.Symlink
}

// resolution is where a path inside the skill's directory leads once every
// symlink on it is followed.
type resolution struct {
	path    string // relative to the skill's directory, when it stays inside
	escapes bool   // it leaves the directory
	loops   bool   // it follows more than maxSymlinkHops symlinks
	via     string // the symlink whose target it was following when it left
}

// resolve follows rel the way the operating system would, one segment at a
// time, substituting each symlink's target relative to the symlink's own
// directory: a `..` above the skill's directory, or an absolute target,
// leaves it.
func (s *skill) resolve(rel string) resolution {
	segs := strings.Split(rel, "/")
	var stack []string
	hops := 0
	via := ""
	for len(segs) > 0 {
		seg := segs[0]
		segs = segs[1:]
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(stack) == 0 {
				return resolution{escapes: true, via: via}
			}
			stack = stack[:len(stack)-1]
			continue
		}
		cand := strings.Join(append(stack[:len(stack):len(stack)], seg), "/")
		f, ok := s.files[cand]
		if !ok || !f.Symlink {
			stack = append(stack, seg)
			continue
		}
		hops++
		if hops > maxSymlinkHops {
			return resolution{loops: true, via: cand}
		}
		via = cand
		target := f.Target
		if strings.HasPrefix(target, "/") || strings.HasPrefix(target, `\`) || drivePattern.MatchString(target) {
			return resolution{escapes: true, via: via}
		}
		segs = append(strings.Split(target, "/"), segs...)
	}
	return resolution{path: strings.Join(stack, "/")}
}
