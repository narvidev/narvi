package skilllint

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/narvidev/narvi/internal/domain/skilleval"
)

// ContractFile is the name of a skill's contract, beside its SKILL.md
// (§46.2).
const ContractFile = "SKILL.contract.json"

// The patterns of /contracts' SkillContract: a tool's name, and an output's
// identifier. Every string a contract holds is bound by one, never free
// text.
const (
	ContractToolPattern   = `^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`
	ContractOutputPattern = `^[a-z0-9][a-z0-9_.-]{0,63}$`
)

var (
	contractTool   = regexp.MustCompile(ContractToolPattern)
	contractOutput = regexp.MustCompile(ContractOutputPattern)
)

// Contract is a skill's contract as its SKILL.contract.json states it
// (§46.2): the outputs the skill must produce, and the tools it requires
// and forbids after it is activated. An absent list declares nothing.
type Contract struct {
	Outputs  []string
	Requires []string
	Forbids  []string
}

// EvalContract is the contract as the evaluator of trajectories reads it
// (§46.6), for the skill it belongs to.
func (c Contract) EvalContract(skill string) skilleval.Contract {
	return skilleval.Contract{
		Skill:    skill,
		Requires: slices.Clone(c.Requires),
		Forbids:  slices.Clone(c.Forbids),
		Outputs:  slices.Clone(c.Outputs),
	}
}

// contractProblem is one reason a contract is invalid, on its file's
// 1-based line.
type contractProblem struct {
	line    int
	message string
}

// ParseContract reads a SKILL.contract.json. It holds a JSON object whose
// only fields are outputs, requires and forbids, each optional and each an
// array of distinct strings matching its pattern; no key twice, no tool
// both required and forbidden, at least one entry in all, and nothing
// after the object. /contracts' SkillContract publishes the shape; what its
// keywords cannot say (an item twice, a tool both required and forbidden,
// a key twice, a contract declaring nothing) this refuses too.
func ParseContract(data []byte) (Contract, error) {
	c, problems := parseContract(data)
	if len(problems) == 0 {
		return c, nil
	}
	msgs := make([]string, 0, len(problems))
	for _, p := range problems {
		msgs = append(msgs, fmt.Sprintf("line %d: %s", p.line, p.message))
	}
	return Contract{}, fmt.Errorf("skilllint: %s: %s", ContractFile, strings.Join(msgs, "; "))
}

func parseContract(data []byte) (Contract, []contractProblem) {
	var c Contract
	var problems []contractProblem
	at := func(offset int64) int { return 1 + bytes.Count(data[:min(int(offset), len(data))], []byte("\n")) }
	syntax := func(err error, offset int64) []contractProblem {
		var se *json.SyntaxError
		if errors.As(err, &se) {
			offset = se.Offset
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return append(problems, contractProblem{at(int64(len(data))), "the contract ends before its object closes"})
		}
		return append(problems, contractProblem{at(offset), "the contract does not parse as JSON: " + err.Error()})
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return c, syntax(err, 0)
	}
	if tok != json.Delim('{') {
		return c, []contractProblem{{at(dec.InputOffset()), "the contract is not a JSON object"}}
	}
	seen := map[string]int{}
	// Each member is read from its key's token until the token is the
	// object's closing brace. dec.More() is not the loop's test: since Go
	// 1.27 it answers true at the end of an input that stops inside the
	// object, and the Token after it then reports a syntax error where a
	// Token read directly reports io.EOF, the error syntax maps to the
	// contract ending before its object closes.
	for {
		keyTok, err := dec.Token()
		if err != nil {
			return c, syntax(err, dec.InputOffset())
		}
		if keyTok == json.Delim('}') {
			break
		}
		key, _ := keyTok.(string)
		line := at(dec.InputOffset())
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return c, syntax(err, dec.InputOffset())
		}
		if first, dup := seen[key]; dup {
			problems = append(problems, contractProblem{line, fmt.Sprintf("%q is set twice, first on line %d", key, first)})
			continue
		}
		seen[key] = line
		var list *[]string
		pattern, what := contractTool, "a tool's name"
		switch key {
		case "outputs":
			list, pattern, what = &c.Outputs, contractOutput, "an output's identifier"
		case "requires":
			list = &c.Requires
		case "forbids":
			list = &c.Forbids
		default:
			problems = append(problems, contractProblem{line, fmt.Sprintf("%q is not a field of a skill's contract, whose fields are outputs, requires and forbids", key)})
			continue
		}
		items, msgs := contractList(key, raw, pattern, what)
		*list = items
		for _, m := range msgs {
			problems = append(problems, contractProblem{line, m})
		}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		problems = append(problems, contractProblem{at(dec.InputOffset()), "data follows the contract's object"})
	}
	for _, tool := range c.Requires {
		if slices.Contains(c.Forbids, tool) {
			problems = append(problems, contractProblem{seen["forbids"], fmt.Sprintf("%q is both required and forbidden", tool)})
		}
	}
	if len(problems) == 0 && len(c.Outputs)+len(c.Requires)+len(c.Forbids) == 0 {
		problems = append(problems, contractProblem{1, "the contract declares no output, requires no tool and forbids none, so it checks nothing"})
	}
	return c, problems
}

// contractList reads one of a contract's lists: an array of distinct
// strings each matching pattern.
func contractList(key string, raw json.RawMessage, pattern *regexp.Regexp, what string) ([]string, []string) {
	var items []any
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &items) != nil {
		return nil, []string{fmt.Sprintf("%s must be an array of strings", key)}
	}
	var out, problems []string
	for i, item := range items {
		s, ok := item.(string)
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s[%d] is not a string", key, i))
		case !pattern.MatchString(s):
			problems = append(problems, fmt.Sprintf("%s[%d], %q, is not %s matching %s", key, i, s, what, pattern))
		case slices.Contains(out, s):
			problems = append(problems, fmt.Sprintf("%s lists %q twice", key, s))
		default:
			out = append(out, s)
		}
	}
	return out, problems
}

// lintContract checks the skill's contract when it has one, and requires
// one under the strict profile.
func (s *skill) lintContract() []Finding {
	p := s.full(ContractFile)
	f, ok := s.files[ContractFile]
	switch {
	case !ok && s.strict:
		return []Finding{s.finding(RuleContractMissing, s.skillMD, 0,
			"the skill is linted under the strict profile but has no %s beside its SKILL.md: declare the outputs it must produce and the tools it requires or forbids", ContractFile)}
	case !ok:
		return nil
	case f.Symlink:
		return []Finding{s.finding(RuleContractInvalid, p, 0, "%s is a symlink (to %q); a skill's contract is a regular file", ContractFile, f.Target)}
	}
	_, problems := parseContract(f.Content)
	out := make([]Finding, 0, len(problems))
	for _, pr := range problems {
		out = append(out, s.finding(RuleContractInvalid, p, pr.line, "%s", pr.message))
	}
	return out
}
