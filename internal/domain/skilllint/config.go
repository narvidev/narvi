package skilllint

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// Config is what a repository's configuration sets: the set budget, the
// rules it disables, each with its written reason, and the skills linted
// under the strict profile.
type Config struct {
	// SetBudget bounds, in estimated tokens, the names and descriptions of
	// every skill linted together.
	SetBudget int
	// Disabled maps a rule's id to the written reason it is disabled.
	Disabled map[string]string
	// StrictSkills names the skills linted under the strict profile, by
	// the name of their directory, which format/name-directory holds equal
	// to their name.
	StrictSkills []string
	// Source is the configuration file's path, as File.Path names a file:
	// the finding that a strict skill is not among those linted names it.
	// It is needed only when StrictSkills names such a skill.
	Source string
}

// DefaultConfig is the configuration of a repository that writes none.
func DefaultConfig() Config { return Config{SetBudget: DefaultSetBudget} }

// Validate refuses a set budget below 1, a rule that does not exist, a
// rule disabled with no written reason, budget/set disabled at all (its
// budget is raised, never switched off), and a strict skill that is no
// skill's name or is listed twice.
func (c Config) Validate() error {
	if c.SetBudget < 1 {
		return fmt.Errorf("skilllint: the set budget is %d estimated tokens; it must be at least 1", c.SetBudget)
	}
	ids := make([]string, 0, len(c.Disabled))
	for id := range c.Disabled {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if _, ok := lookupRule(id); !ok {
			return fmt.Errorf("skilllint: rule %q is disabled but no such rule exists", id)
		}
		if id == RuleSetBudget {
			return fmt.Errorf("skilllint: rule %q cannot be disabled: raise setBudgetEstimatedTokens instead", id)
		}
		if strings.TrimSpace(c.Disabled[id]) == "" {
			return fmt.Errorf("skilllint: rule %q is disabled with no written reason", id)
		}
	}
	seen := map[string]bool{}
	for _, name := range c.StrictSkills {
		if utf8.RuneCountInString(name) > MaxNameChars || !namePattern.MatchString(name) {
			return fmt.Errorf("skilllint: strictSkills lists %q, which is no skill's name: 1 to 64 characters of a-z, 0-9 and single inner hyphens", name)
		}
		if seen[name] {
			return fmt.Errorf("skilllint: strictSkills lists %q twice", name)
		}
		seen[name] = true
	}
	return nil
}

// configFile is the configuration file's format. Every key is optional;
// an unknown one is refused.
type configFile struct {
	SetBudgetEstimatedTokens *int              `json:"setBudgetEstimatedTokens"`
	DisabledRules            map[string]string `json:"disabledRules"`
	StrictSkills             []string          `json:"strictSkills"`
}

// ParseConfig reads a configuration file:
//
//	{
//	  "setBudgetEstimatedTokens": 2000,
//	  "disabledRules": {"budget/body-lines": "the written reason"},
//	  "strictSkills": ["release-notes"]
//	}
//
// An absent key keeps its default. An unknown key, trailing data, or a
// configuration Validate refuses is an error. The caller sets Source.
func ParseConfig(data []byte) (Config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f configFile
	if err := dec.Decode(&f); err != nil {
		return Config{}, fmt.Errorf("skilllint: configuration: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("skilllint: configuration: data after the object")
	}
	cfg := DefaultConfig()
	if f.SetBudgetEstimatedTokens != nil {
		cfg.SetBudget = *f.SetBudgetEstimatedTokens
	}
	cfg.Disabled = f.DisabledRules
	cfg.StrictSkills = f.StrictSkills
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
