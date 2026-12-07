package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/skilllint"
)

// defaultSkillLintConfig is the repository's configuration of the skill
// linter, read from the working directory when -config is not given and
// the file exists (§46.3).
const defaultSkillLintConfig = ".narvi/skill-lint.json"

const skillsUsage = "usage: narvi-eval skills lint [-config FILE] [-format text|json|sarif] PATH [PATH ...]"

// runSkills runs `narvi-eval skills lint`: it reads every skill under each
// PATH, lints them together, prints the report, and returns an error when
// an error-severity finding survives, so the command exits non-zero.
func runSkills(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "lint" {
		return errors.New(skillsUsage)
	}
	flags := flag.NewFlagSet("skills lint", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "", "the linter's configuration (default: "+defaultSkillLintConfig+" when it exists)")
	format := flags.String("format", "text", "the report's format: text, json or sarif")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() == 0 {
		return errors.New(skillsUsage)
	}
	render, ok := skillRenderers[*format]
	if !ok {
		return fmt.Errorf("skills lint: unknown format %q: text, json or sarif", *format)
	}
	cfg, err := loadSkillLintConfig(*configPath)
	if err != nil {
		return err
	}
	files, err := scanSkills(flags.Args())
	if err != nil {
		return err
	}
	rep, err := skilllint.Lint(files, cfg)
	if err != nil {
		return err
	}
	out, err := render(rep)
	if err != nil {
		return err
	}
	if _, err := stdout.Write(out); err != nil {
		return err
	}
	if n := rep.Count(skilllint.SeverityError); n > 0 {
		return fmt.Errorf("skills lint: %s", plural(n, "error"))
	}
	return nil
}

// loadSkillLintConfig reads the configuration at p, or the default file
// when p is empty; a missing default file is the default configuration,
// a missing named one an error.
func loadSkillLintConfig(p string) (skilllint.Config, error) {
	named := p != ""
	if !named {
		p = defaultSkillLintConfig
	}
	data, err := os.ReadFile(p)
	if !named && errors.Is(err, fs.ErrNotExist) {
		return skilllint.DefaultConfig(), nil
	}
	if err != nil {
		return skilllint.Config{}, fmt.Errorf("skills lint: read configuration: %w", err)
	}
	cfg, err := skilllint.ParseConfig(data)
	if err != nil {
		return skilllint.Config{}, fmt.Errorf("skills lint: %s: %w", p, err)
	}
	// A finding about the configuration names it relative to the working
	// directory, as every other path in the report is; one outside it
	// keeps the path as given, which the linter refuses only if it must
	// name it.
	cfg.Source = filepath.ToSlash(p)
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := displayRoot(cwd, p); err == nil {
			cfg.Source = rel
		}
	}
	return cfg, nil
}

// scanSkills builds the linter's model of the files: every file under a
// directory holding a SKILL.md, found recursively under each root, named
// by its path relative to the working directory, so the report names no
// absolute path. A symlink is recorded with its target, never followed;
// only the bytes of a SKILL.md and of a skill's contract,
// SKILL.contract.json, are read. A root outside the working directory is
// refused, since the report could not name its files.
func scanSkills(roots []string) ([]skilllint.File, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	type entry struct {
		osPath, name string
		mode         fs.FileMode
	}
	seen := map[string]bool{}
	var files []skilllint.File
	for _, root := range roots {
		display, err := displayRoot(cwd, root)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(root)
		if err != nil {
			return nil, fmt.Errorf("skills lint: %w", err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("skills lint: %s is a symlink; pass the directory it points to", root)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("skills lint: %s is not a directory", root)
		}
		var entries []entry
		var skillDirs []string
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == ".git" && p != root {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			name := path.Join(display, filepath.ToSlash(rel))
			if d.Name() == skilllint.SkillFile {
				skillDirs = append(skillDirs, path.Dir(name))
			}
			entries = append(entries, entry{osPath: p, name: name, mode: d.Type()})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("skills lint: %w", err)
		}
		for _, e := range entries {
			if seen[e.name] || !underAny(e.name, skillDirs) {
				continue
			}
			f := skilllint.File{Path: e.name}
			switch {
			case e.mode&fs.ModeSymlink != 0:
				target, err := os.Readlink(e.osPath)
				if err != nil {
					return nil, fmt.Errorf("skills lint: %w", err)
				}
				f.Symlink, f.Target = true, filepath.ToSlash(target)
			case e.mode.IsRegular():
				if base := path.Base(e.name); base == skilllint.SkillFile || base == skilllint.ContractFile {
					if f.Content, err = os.ReadFile(e.osPath); err != nil {
						return nil, fmt.Errorf("skills lint: %w", err)
					}
				}
			default:
				continue
			}
			seen[e.name] = true
			files = append(files, f)
		}
	}
	return files, nil
}

// displayRoot returns root relative to the working directory,
// slash-separated, "." for the directory itself.
func displayRoot(cwd, root string) (string, error) {
	p := root
	if filepath.IsAbs(p) {
		rel, err := filepath.Rel(cwd, p)
		if err != nil {
			return "", fmt.Errorf("skills lint: %s: %w", root, err)
		}
		p = rel
	}
	p = filepath.Clean(p)
	if p != "." && !filepath.IsLocal(p) {
		return "", fmt.Errorf("skills lint: %s is outside the working directory; run the linter from a directory that holds it, so the report names its files relative to it", root)
	}
	return filepath.ToSlash(p), nil
}

func underAny(name string, dirs []string) bool {
	for _, d := range dirs {
		if d == "." || strings.HasPrefix(name, d+"/") {
			return true
		}
	}
	return false
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

var skillRenderers = map[string]func(skilllint.Report) ([]byte, error){
	"text":  renderSkillText,
	"json":  renderSkillJSON,
	"sarif": renderSkillSARIF,
}

// renderSkillText is the report for a person: one line per finding, the
// suppressed ones last with their reason, then a summary.
func renderSkillText(rep skilllint.Report) ([]byte, error) {
	var b bytes.Buffer
	var suppressed []skilllint.Finding
	for _, f := range rep.Findings {
		if f.Suppressed != "" {
			suppressed = append(suppressed, f)
			continue
		}
		fmt.Fprintf(&b, "%s: %s %s: %s\n", location(f), f.Severity, f.Rule, f.Message)
	}
	for _, f := range suppressed {
		fmt.Fprintf(&b, "%s: suppressed %s %s: %s (disabled: %s)\n", location(f), f.Severity, f.Rule, f.Message, f.Suppressed)
	}
	fmt.Fprintf(&b, "%s linted; names and descriptions hold %d of %d estimated tokens (ceil(UTF-8 bytes / 4)); %s, %s, %d suppressed\n",
		plural(rep.Skills, "skill"), rep.SetTokens, rep.SetBudget,
		plural(rep.Count(skilllint.SeverityError), "error"), plural(rep.Count(skilllint.SeverityWarning), "warning"), rep.Suppressed())
	return b.Bytes(), nil
}

func location(f skilllint.Finding) string {
	if f.Line > 0 {
		return fmt.Sprintf("%s:%d", f.Path, f.Line)
	}
	return f.Path
}

// renderSkillJSON is /contracts' SkillLintReport (§46.9). A suppressed
// finding keeps its severity and carries its written reason in
// `suppressed`; it never fails the run.
func renderSkillJSON(rep skilllint.Report) ([]byte, error) {
	out := restdtos.SkillLintReport{Findings: []restdtos.SkillLintFinding{}}
	for _, f := range rep.Findings {
		var line restdtos.SkillLintFindingLine
		if f.Line > 0 {
			n := f.Line
			line = &n
		}
		finding := restdtos.SkillLintFinding{
			RuleId: f.Rule, Severity: restdtos.SkillLintFindingSeverity(f.Severity), Path: f.Path, Line: line, Message: f.Message,
		}
		if f.Suppressed != "" {
			finding.Suppressed = &restdtos.SkillLintFindingSuppressed{Reason: f.Suppressed}
		}
		out.Findings = append(out.Findings, finding)
	}
	return marshalIndent(out)
}

func marshalIndent(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// sarifSchema is the URI of the OASIS SARIF 2.1.0 schema, errata 01.
const sarifSchema = "https://docs.oasis-open.org/sarif/sarif/v2.1.0/errata01/os/schemas/sarif-schema-2.1.0.json"

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID                   string             `json:"id"`
	ShortDescription     sarifMessage       `json:"shortDescription"`
	DefaultConfiguration sarifConfiguration `json:"defaultConfiguration"`
}

type sarifConfiguration struct {
	Level string `json:"level"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	RuleIndex int             `json:"ruleIndex"`
	Level     string          `json:"level"`
	Message   sarifMessage    `json:"message"`
	Locations []sarifLocation `json:"locations"`
	// Suppressions is empty for a result known not to be suppressed: SARIF
	// reads an absent array as "unknown".
	Suppressions []sarifSuppression `json:"suppressions"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysicalLocation `json:"physicalLocation"`
}

type sarifPhysicalLocation struct {
	ArtifactLocation sarifArtifactLocation `json:"artifactLocation"`
	Region           *sarifRegion          `json:"region,omitempty"`
}

type sarifArtifactLocation struct {
	URI       string `json:"uri"`
	URIBaseID string `json:"uriBaseId"`
}

type sarifRegion struct {
	StartLine int `json:"startLine"`
}

type sarifSuppression struct {
	Kind          string `json:"kind"`
	Justification string `json:"justification"`
}

// renderSkillSARIF is the report in SARIF 2.1.0: one run, every rule in
// the driver, each finding a result located by its path relative to the
// source root and its line when it has one. A suppressed finding keeps its
// level and carries an external suppression with the written reason.
func renderSkillSARIF(rep skilllint.Report) ([]byte, error) {
	driver := sarifDriver{Name: "narvi-eval skills lint", InformationURI: "https://github.com/narvidev/narvi"}
	index := map[string]int{}
	for i, r := range skilllint.Rules() {
		index[r.ID] = i
		driver.Rules = append(driver.Rules, sarifRule{
			ID: r.ID, ShortDescription: sarifMessage{Text: r.Summary}, DefaultConfiguration: sarifConfiguration{Level: string(r.Severity)},
		})
	}
	results := []sarifResult{}
	for _, f := range rep.Findings {
		loc := sarifPhysicalLocation{ArtifactLocation: sarifArtifactLocation{URI: (&url.URL{Path: f.Path}).String(), URIBaseID: "%SRCROOT%"}}
		if f.Line > 0 {
			loc.Region = &sarifRegion{StartLine: f.Line}
		}
		res := sarifResult{
			RuleID: f.Rule, RuleIndex: index[f.Rule], Level: string(f.Severity), Message: sarifMessage{Text: f.Message},
			Locations: []sarifLocation{{PhysicalLocation: loc}}, Suppressions: []sarifSuppression{},
		}
		if f.Suppressed != "" {
			res.Suppressions = append(res.Suppressions, sarifSuppression{Kind: "external", Justification: f.Suppressed})
		}
		results = append(results, res)
	}
	return marshalIndent(sarifLog{
		Schema: sarifSchema, Version: "2.1.0",
		Runs: []sarifRun{{Tool: sarifTool{Driver: driver}, Results: results}},
	})
}
