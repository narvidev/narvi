package skilllint

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Config is what a repository's configuration sets: the set budget and the
// rules it disables, each with its written reason.
type Config struct {
	// SetBudget bounds, in estimated tokens, the names and descriptions of
	// every skill linted together.
	SetBudget int
	// Disabled maps a rule's id to the written reason it is disabled.
	Disabled map[string]string
}

// DefaultConfig is the configuration of a repository that writes none.
func DefaultConfig() Config { return Config{SetBudget: DefaultSetBudget} }

// Validate refuses a set budget below 1, a rule that does not exist, a
// rule disabled with no written reason, and budget/set disabled at all:
// its budget is raised, never switched off.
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
	return nil
}

// configFile is the configuration file's format. Every key is optional;
// an unknown one is refused.
type configFile struct {
	SetBudgetEstimatedTokens *int              `json:"setBudgetEstimatedTokens"`
	DisabledRules            map[string]string `json:"disabledRules"`
}

// ParseConfig reads a configuration file:
//
//	{
//	  "setBudgetEstimatedTokens": 2000,
//	  "disabledRules": {"budget/body-lines": "the written reason"}
//	}
//
// An absent key keeps its default. An unknown key, trailing data, or a
// configuration Validate refuses is an error.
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
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
