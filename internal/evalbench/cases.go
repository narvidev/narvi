package evalbench

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/narvidev/narvi/internal/domain/evalscore"
)

// Case kinds.
const (
	KindReview = "review"
	KindClean  = "clean"
)

// Case is one bench case as stored under evals/cases/, one JSON file per
// case named after its id. Its schema is evals/case.schema.json.
type Case struct {
	ID string `json:"id"`
	// Kind is KindReview (at least one defect) or KindClean (none).
	Kind string `json:"kind"`
	// Title is the pull request's or commit's title, the one piece of its
	// description a reviewer is given.
	Title string `json:"title"`
	// PullRequest is the pull request of this repository the pair comes
	// from.
	PullRequest int `json:"pullRequest"`
	// FetchRef is the ref a run fetches to reach Head: refs/heads/main for
	// a commit on main, refs/pull/<n>/head for one only on a pull request.
	FetchRef string `json:"fetchRef"`
	// Base and Head are full commit ids; the reviewer reviews Base..Head.
	Base string `json:"base"`
	Head string `json:"head"`
	// Defects are the defects this project's reviews confirmed in
	// Base..Head, present at Head.
	Defects []Defect `json:"defects"`
	// Provenance says how the pair and its defects were established.
	Provenance string `json:"provenance"`
}

// Defect is one confirmed defect of a case.
type Defect struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	// SeverityRecorded is true when the review recorded Severity, false
	// when it was judged when the case was pinned.
	SeverityRecorded bool `json:"severityRecorded"`
	// Statement is one line describing the defect, not its fix.
	Statement string `json:"statement"`
	// ConfirmedBy names the review that confirmed it.
	ConfirmedBy string `json:"confirmedBy"`
	// FixedBy is the commit that fixed it.
	FixedBy   string     `json:"fixedBy"`
	Locations []Location `json:"locations"`
}

// Location is one place a defect lives, at the case's head.
type Location struct {
	Path      string `json:"path"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
}

// Score converts the case into what evalscore reads.
func (c Case) Score() evalscore.Case {
	out := evalscore.Case{ID: c.ID}
	for _, d := range c.Defects {
		sd := evalscore.Defect{ID: d.ID}
		for _, l := range d.Locations {
			sd.Locations = append(sd.Locations, evalscore.Location(l))
		}
		out.Defects = append(out.Defects, sd)
	}
	return out
}

// CaseHash fingerprints a case: its commits, title, defects and the rest
// of the file, as decoded. A recorded run carries the hash of the case it
// ran, and a run whose case changed since measures nothing.
func CaseHash(c Case) string {
	raw, err := json.Marshal(c)
	if err != nil {
		// A Case holds only strings, ints, bools and slices of them:
		// Marshal cannot fail on it.
		panic(fmt.Sprintf("evalbench: marshal case %q: %v", c.ID, err))
	}
	return hashBytes(raw)
}

// LoadCaseSchema compiles the case schema at path.
func LoadCaseSchema(path string) (*jsonschema.Schema, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("evalbench: read case schema: %w", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("evalbench: parse case schema: %w", err)
	}
	const url = "https://narvi.invalid/evals/case.schema.json"
	c := jsonschema.NewCompiler()
	if err := c.AddResource(url, doc); err != nil {
		return nil, fmt.Errorf("evalbench: add case schema: %w", err)
	}
	sch, err := c.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("evalbench: compile case schema: %w", err)
	}
	return sch, nil
}

// LoadCases reads every *.json file in dir, validates each against
// schema, and returns the cases sorted by id. It refuses a file that
// fails the schema, whose id is not its file name, or that breaks a rule
// the schema cannot state (a line range ending before it starts, a base
// equal to its head, two defects with one id).
func LoadCases(dir string, schema *jsonschema.Schema) ([]Case, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, fmt.Errorf("evalbench: list cases: %w", err)
	}
	sort.Strings(paths)
	cases := make([]Case, 0, len(paths))
	for _, p := range paths {
		c, err := loadCase(p, schema)
		if err != nil {
			return nil, err
		}
		cases = append(cases, c)
	}
	return cases, nil
}

func loadCase(path string, schema *jsonschema.Schema) (Case, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Case{}, fmt.Errorf("evalbench: read case %s: %w", path, err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return Case{}, fmt.Errorf("evalbench: case %s is not JSON: %w", path, err)
	}
	if err := schema.Validate(inst); err != nil {
		return Case{}, fmt.Errorf("evalbench: case %s fails evals/case.schema.json: %w", path, err)
	}
	var c Case
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Case{}, fmt.Errorf("evalbench: decode case %s: %w", path, err)
	}
	if want := strings.TrimSuffix(filepath.Base(path), ".json"); c.ID != want {
		return Case{}, fmt.Errorf("evalbench: case %s has id %q, want its file name %q", path, c.ID, want)
	}
	if c.Base == c.Head {
		return Case{}, fmt.Errorf("evalbench: case %s has the same base and head", c.ID)
	}
	seen := make(map[string]bool, len(c.Defects))
	for _, d := range c.Defects {
		if seen[d.ID] {
			return Case{}, fmt.Errorf("evalbench: case %s has two defects %q", c.ID, d.ID)
		}
		seen[d.ID] = true
		for _, l := range d.Locations {
			if l.EndLine < l.StartLine {
				return Case{}, fmt.Errorf("evalbench: case %s defect %s has line range %d-%d", c.ID, d.ID, l.StartLine, l.EndLine)
			}
		}
	}
	return c, nil
}
