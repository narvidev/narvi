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
// prompts, named explicitly because the review's model is deployment
// configuration, not code. A pull request that changes it is named as
// needing a live run, like one that changes a prompt.
type Target struct {
	Model   string        `json:"model"`
	Effort  string        `json:"effort"`
	Runtime TargetRuntime `json:"runtime"`
	// ExtensionLockfile is the repository-relative path of the runtime
	// extension's lockfile, or null when the runtime loads no extension.
	ExtensionLockfile *string `json:"extensionLockfile"`
	// PolicyVersion is the routing policy's version for a routed target,
	// "" for none.
	PolicyVersion string `json:"policyVersion"`
}

// TargetRuntime names the agent runtime.
type TargetRuntime struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// noExtension is the stamp's extensionLockfile when the runtime loads no
// extension.
const noExtension = "none"

// LoadTarget reads path and refuses a target missing a model, an effort,
// or the runtime's name or version.
func LoadTarget(path string) (Target, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Target{}, fmt.Errorf("evalbench: read target: %w", err)
	}
	var t Target
	if err := decodeStrict(raw, &t); err != nil {
		return Target{}, fmt.Errorf("evalbench: decode %s: %w", path, err)
	}
	if t.Model == "" || t.Effort == "" || t.Runtime.Name == "" || t.Runtime.Version == "" {
		return Target{}, fmt.Errorf("evalbench: %s must name a model, an effort, and the runtime's name and version", path)
	}
	if t.ExtensionLockfile != nil && *t.ExtensionLockfile == "" {
		return Target{}, errors.New("evalbench: target's extensionLockfile is empty; use null when there is no extension")
	}
	return t, nil
}

// CurrentStamp computes the stamp a recorded set must carry to be read as
// a measurement of the code at root: the prompts' combined hash from
// evals/prompt-hashes.json, the rest from evals/target.json, the
// extension lockfile hashed when the target names one.
func CurrentStamp(l Layout) (evalscore.Stamp, error) {
	ph, err := LoadPromptHashes(l.PromptHashes())
	if err != nil {
		return evalscore.Stamp{}, err
	}
	t, err := LoadTarget(l.Target())
	if err != nil {
		return evalscore.Stamp{}, err
	}
	lock := noExtension
	if t.ExtensionLockfile != nil {
		raw, err := os.ReadFile(filepath.Join(l.Root, filepath.FromSlash(*t.ExtensionLockfile)))
		if err != nil {
			return evalscore.Stamp{}, fmt.Errorf("evalbench: read the target's extension lockfile: %w", err)
		}
		lock = hashBytes(raw)
	}
	return evalscore.Stamp{
		Prompts:           ph.Combined,
		Model:             t.Model,
		Effort:            t.Effort,
		RuntimeName:       t.Runtime.Name,
		RuntimeVersion:    t.Runtime.Version,
		ExtensionLockfile: lock,
		PolicyVersion:     t.PolicyVersion,
	}, nil
}
