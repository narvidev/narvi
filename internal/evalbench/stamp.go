package evalbench

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/narvidev/narvi/internal/domain/evalscore"
)

// PromptHashes is evals/prompt-hashes.json: the hash of every rendered
// review prompt, from fixed inputs, and their combination, which is the
// stamp's prompts field. A test renders the prompts and fails when this
// file does not match them, so the committed file is the current value.
type PromptHashes struct {
	Prompts  map[string]string `json:"prompts"`
	Combined string            `json:"combined"`
}

// HashPrompt hashes one rendered prompt.
func HashPrompt(text string) string { return hashBytes([]byte(text)) }

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CombinePromptHashes hashes the prompts' names and hashes in name order.
func CombinePromptHashes(prompts map[string]string) string {
	names := make([]string, 0, len(prompts))
	for name := range prompts {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte(' ')
		b.WriteString(prompts[name])
		b.WriteByte('\n')
	}
	return HashPrompt(b.String())
}

// LoadPromptHashes reads path and refuses a file whose combined hash does
// not match its entries.
func LoadPromptHashes(path string) (PromptHashes, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return PromptHashes{}, fmt.Errorf("evalbench: read prompt hashes: %w", err)
	}
	var ph PromptHashes
	if err := decodeStrict(raw, &ph); err != nil {
		return PromptHashes{}, fmt.Errorf("evalbench: decode %s: %w", path, err)
	}
	if len(ph.Prompts) == 0 {
		return PromptHashes{}, fmt.Errorf("evalbench: %s names no prompt", path)
	}
	if want := CombinePromptHashes(ph.Prompts); ph.Combined != want {
		return PromptHashes{}, fmt.Errorf("evalbench: %s: combined is %s, its prompts combine to %s", path, ph.Combined, want)
	}
	return ph, nil
}

// Target is evals/target.json: what the bench measures besides the
// prompts, named explicitly because the review's models are deployment
// configuration, not code. It names the model and effort per depth, as
// production resolves them (reviewtriage.ModelAndEffort): the light path
// runs the default model and effort, the deep path the deep model at high
// effort, with the counter-reviewer model for its counter-review. A pull
// request that changes it is named as needing a live run.
type Target struct {
	Light   TargetLight   `json:"light"`
	Deep    TargetDeep    `json:"deep"`
	Runtime TargetRuntime `json:"runtime"`
	// ExtensionLockfile is the repository-relative path of the runtime
	// extension's lockfile, or null when the runtime loads no extension.
	ExtensionLockfile *string `json:"extensionLockfile"`
	// PolicyVersion is the routing policy's version for a routed target,
	// "" for none.
	PolicyVersion string `json:"policyVersion"`
}

// TargetLight names the light path's model and effort, each null until a
// live run names it.
type TargetLight struct {
	Model  *string `json:"model"`
	Effort *string `json:"effort"`
}

// TargetDeep names the deep path's model, effort and counter-reviewer
// model, each null until a live run names it; a counter-reviewer model of
// NoCounterReviewer says none is pinned.
type TargetDeep struct {
	Model                *string `json:"model"`
	Effort               *string `json:"effort"`
	CounterReviewerModel *string `json:"counterReviewerModel"`
}

// TargetRuntime names the agent runtime.
type TargetRuntime struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// noExtension is the stamp's extensionLockfile when the runtime loads no
// extension.
const noExtension = "none"

// NoCounterReviewer is the target's, the stamp's and a deep run's
// counterReviewerModel when no counter-reviewer model is pinned, so the
// counter-review runs on the session's own model: production's case for a
// human-authored pull request and for a single-provider deployment
// (internal/app/sessionactor's session configuration). It is a name, not
// null: a target naming it measures.
const NoCounterReviewer = "none"

// LoadTarget reads path. It refuses a target without the runtime's name
// or version, and a model, effort or extension lockfile that is present
// but empty: an unnamed one is null.
func LoadTarget(path string) (Target, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Target{}, fmt.Errorf("evalbench: read target: %w", err)
	}
	var t Target
	if err := decodeStrict(raw, &t); err != nil {
		return Target{}, fmt.Errorf("evalbench: decode %s: %w", path, err)
	}
	if t.Runtime.Name == "" || t.Runtime.Version == "" {
		return Target{}, fmt.Errorf("evalbench: %s must name the runtime's name and version", path)
	}
	for _, f := range t.named() {
		if f.value != nil && *f.value == "" {
			return Target{}, fmt.Errorf("evalbench: target's %s is empty; use null until a live run names it", f.name)
		}
	}
	if t.ExtensionLockfile != nil && *t.ExtensionLockfile == "" {
		return Target{}, errors.New("evalbench: target's extensionLockfile is empty; use null when there is no extension")
	}
	return t, nil
}

type targetField struct {
	name  string
	value *string
}

// named lists the target's per-depth fields, in a fixed order.
func (t Target) named() []targetField {
	return []targetField{
		{"light.model", t.Light.Model},
		{"light.effort", t.Light.Effort},
		{"deep.model", t.Deep.Model},
		{"deep.effort", t.Deep.Effort},
		{"deep.counterReviewerModel", t.Deep.CounterReviewerModel},
	}
}

// CurrentValues is what a recorded set must match to measure the code.
type CurrentValues struct {
	Stamp evalscore.Stamp
	// Unnamed lists the target fields left null ("light.model", ...);
	// while any is, every case reads "not measured".
	Unnamed []string
	// ExtensionLockfile is the lockfile path the target names, "" for
	// none.
	ExtensionLockfile string
}

// CurrentStamp computes the values a recorded set must carry to be read
// as a measurement of the code at root: the prompts' combined hash, the
// target's model, effort, runtime and policy version, and the extension
// lockfile's hash when the target names one.
//
// The prompts' hash is read from the committed evals/prompt-hashes.json,
// not recomputed here: rendering the prompts takes the session actor and
// the agent runtime's adapter, which this command does not import.
// TestPromptHashes, in the required checks job, fails whenever that file
// does not match the rendered prompts, so a stale one cannot reach main;
// this command trusts it on that ground.
func CurrentStamp(l Layout) (CurrentValues, error) {
	ph, err := LoadPromptHashes(l.PromptHashes())
	if err != nil {
		return CurrentValues{}, err
	}
	t, err := LoadTarget(l.Target())
	if err != nil {
		return CurrentValues{}, err
	}
	cur := CurrentValues{Stamp: evalscore.Stamp{
		Prompts:           ph.Combined,
		RuntimeName:       t.Runtime.Name,
		RuntimeVersion:    t.Runtime.Version,
		ExtensionLockfile: noExtension,
		PolicyVersion:     t.PolicyVersion,
	}}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	cur.Stamp.LightModel, cur.Stamp.LightEffort = deref(t.Light.Model), deref(t.Light.Effort)
	cur.Stamp.DeepModel, cur.Stamp.DeepEffort = deref(t.Deep.Model), deref(t.Deep.Effort)
	cur.Stamp.CounterReviewerModel = deref(t.Deep.CounterReviewerModel)
	for _, f := range t.named() {
		if f.value == nil {
			cur.Unnamed = append(cur.Unnamed, f.name)
		}
	}
	if t.ExtensionLockfile != nil {
		raw, err := os.ReadFile(filepath.Join(l.Root, filepath.FromSlash(*t.ExtensionLockfile)))
		if err != nil {
			return CurrentValues{}, fmt.Errorf("evalbench: read the target's extension lockfile: %w", err)
		}
		cur.Stamp.ExtensionLockfile = hashBytes(raw)
		cur.ExtensionLockfile = *t.ExtensionLockfile
	}
	return cur, nil
}
