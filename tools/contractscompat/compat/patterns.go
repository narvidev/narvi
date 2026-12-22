package compat

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"unicode"
)

// This file decides whether one pattern accepts every string another one
// does, which is what an openPatterns entry lets a changed pattern be
// (row 22). It is a proof over the two patterns, not a check on sample
// values: a sample misses every narrowing nobody thought to write down,
// such as {0,127} becoming {0,63}.
//
// Both patterns are read as JSON Schema reads one, a search anywhere in
// the string unless anchored, and walked together one character at a time.
// Each is a set of positions of its compiled program, so the walk visits
// finitely many pairs of sets, and the first string the old pattern
// accepts and the new one refuses is a counterexample.

// maxPatternPairs bounds the walk. A pair of patterns needing more is not
// proven, so its change stays MAJOR.
const maxPatternPairs = 10_000

// readAlike matches the start of a pattern that ECMA-262, the dialect JSON
// Schema names, with its u flag or without, and Go's regexp, which the walk
// and the generated decoders read a pattern with, read as the same set.
// (Without u, a character beyond the BMP is read as two: a proof over every
// character covers these too, a pattern in ASCII naming none of them.) A
// proof about one dialect says nothing of the other, so a pattern is
// compared only when readAlike matches all of it. It lists what is known to
// be read alike, not what is known not to be: printable ASCII, the
// characters that have a meaning escaped where they stand for themselves,
// \d, \D, \w and \W, a class of characters, ranges and those escapes with a
// "-" first or last only, a group, plain or (?:...), and a repetition of
// one of these. So a "." outside a class, any other escape, a character
// beyond ASCII, a repeated anchor and {01} or {,2} are not.
var readAlike = func() *regexp.Regexp {
	const (
		set     = `\\[dDwW]`
		escaped = `\\[\^$\\.*+?()\[\]{}|/]`
		literal = `[^\x00-\x1f\x7f-\x{10ffff}\^$\\.*+?()\[\]{}|]`
		inClass = `(?:[^\x00-\x1f\x7f-\x{10ffff}\^\\\[\]-]|` + escaped + `|\\-)`
		class   = `\[\^?(?:-|-?(?:` + set + `|` + inClass + `(?:-` + inClass + `)?)+-?)\]`
		number  = `(?:0|[1-9][0-9]*)`
		repeat  = `(?:(?:[*+?]|\{` + number + `(?:,` + number + `?)?\})\??)?`
	)
	return regexp.MustCompile(`^(?:\^|\$|\||\((?:\?:)?|(?:\)|` + set + `|` + escaped + `|` + literal + `|` + class + `)` + repeat + `)*`)
}()

// patternRefusal says why head is not proven to accept every string base
// accepts, or "" when it is.
func patternRefusal(base, head string) string {
	b, err := compilePattern(base)
	if err != nil {
		return fmt.Sprintf("the old pattern cannot be compared: %v", err)
	}
	h, err := compilePattern(head)
	if err != nil {
		return fmt.Sprintf("the new pattern cannot be compared: %v", err)
	}

	type pair struct {
		b, h   positions
		prefix string
	}
	alphabet := representatives(b, h)
	queue := []pair{{b: positions{start: true}, h: positions{start: true}}}
	seen := map[string]bool{}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		bReads, bAnything, bHere := b.at(p.b)
		hReads, hAnything, hHere := h.at(p.h)
		if hAnything || (len(bReads) == 0 && !bHere) {
			// The new pattern accepts every string starting with this
			// prefix, or the old one accepts none.
			continue
		}
		if bHere && !hHere {
			return fmt.Sprintf("it refuses %q, which the old pattern accepts", p.prefix)
		}
		for _, r := range alphabet {
			next := pair{b: positions{done: bAnything}, h: h.after(hReads, r), prefix: p.prefix + string(r)}
			if !bAnything {
				next.b = b.after(bReads, r)
			}
			key := fmt.Sprint(next.b, next.h)
			if seen[key] {
				continue
			}
			if len(seen) == maxPatternPairs {
				return fmt.Sprintf("the patterns take more than %d steps to compare", maxPatternPairs)
			}
			seen[key] = true
			queue = append(queue, next)
		}
	}
	return ""
}

// program is one compiled pattern.
type program struct{ *syntax.Prog }

// positions is what a search holds between two characters: the
// instructions to run next, sorted, whether nothing was read yet, and
// whether the pattern already matched, every continuation being accepted
// then.
type positions struct {
	next        []uint32
	start, done bool
}

func compilePattern(pattern string) (program, error) {
	if rest := pattern[len(readAlike.FindString(pattern)):]; rest != "" {
		return program{}, fmt.Errorf("from %q on, not every regular expression dialect is known to read it alike", rest)
	}
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return program{}, err
	}
	prog, err := syntax.Compile(re.Simplify())
	if err != nil {
		return program{}, err
	}
	return program{prog}, nil
}

// at returns, for a search holding p, the instructions that read a
// character, whether every continuation is accepted, and whether the
// string is accepted if it ends here.
func (g program) at(p positions) (reads []uint32, anything, here bool) {
	if p.done {
		return nil, true, true
	}
	// A search may begin at any character.
	from := append([]uint32{uint32(g.Start)}, p.next...)
	var holds syntax.EmptyOp
	if p.start {
		holds = syntax.EmptyBeginText
	}
	reads, anything = g.follow(from, holds)
	if anything {
		return nil, true, true
	}
	_, here = g.follow(from, holds|syntax.EmptyEndText)
	return reads, false, here
}

// follow runs from every instruction in from up to the ones that read a
// character, passing the empty-width assertions true holds, and reports
// whether the pattern matches on the way.
func (g program) follow(from []uint32, holds syntax.EmptyOp) (reads []uint32, matched bool) {
	visited := map[uint32]bool{}
	stack := slices.Clone(from)
	for len(stack) > 0 {
		pc := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if visited[pc] {
			continue
		}
		visited[pc] = true
		switch inst := g.Inst[pc]; inst.Op {
		case syntax.InstMatch:
			matched = true
		case syntax.InstAlt, syntax.InstAltMatch:
			stack = append(stack, inst.Out, inst.Arg)
		case syntax.InstCapture, syntax.InstNop:
			stack = append(stack, inst.Out)
		case syntax.InstEmptyWidth:
			if syntax.EmptyOp(inst.Arg)&^holds == 0 {
				stack = append(stack, inst.Out)
			}
		case syntax.InstFail:
		default:
			reads = append(reads, pc)
		}
	}
	return reads, matched
}

// after is what the search holds once the instructions in reads have read
// r.
func (g program) after(reads []uint32, r rune) positions {
	var next []uint32
	for _, pc := range reads {
		if g.Inst[pc].MatchRune(r) {
			next = append(next, g.Inst[pc].Out)
		}
	}
	slices.Sort(next)
	return positions{next: slices.Compact(next)}
}

// representatives returns one character of each set of characters that no
// instruction of the programs tells apart.
func representatives(programs ...program) []rune {
	out := []rune{0}
	for _, g := range programs {
		for _, inst := range g.Inst {
			switch inst.Op {
			case syntax.InstRune, syntax.InstRune1, syntax.InstRuneAny:
			default:
				continue
			}
			if len(inst.Rune) == 1 && syntax.Flags(inst.Arg)&syntax.FoldCase != 0 {
				// [Aa] is compiled to the character A, its case ignored.
				for r := unicode.SimpleFold(inst.Rune[0]); r != inst.Rune[0]; r = unicode.SimpleFold(r) {
					out = append(out, r, r+1)
				}
			}
			for i := 0; i < len(inst.Rune); i += 2 {
				out = append(out, inst.Rune[i], inst.Rune[min(i+1, len(inst.Rune)-1)]+1)
			}
		}
	}
	slices.Sort(out)
	return slices.DeleteFunc(slices.Compact(out), func(r rune) bool { return r > unicode.MaxRune })
}
