// This file (droppednames.go) says, in the boot notes AGENTS.md holds,
// which stored variables this session is not given because of their names.
// A provider that joins Narvi's credential table takes its key variable
// with it (technical plan §27.1), so a sandbox secret, an automation's
// variable or a cloud identity binding stored under that name before is
// dropped, though Settings still lists it: without a note, what needs it
// fails with nothing to explain it. A note names the variable, never its
// value.

package main

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/narvidev/narvi/internal/domain/cloudidentity"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/sandboxsecret"
	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
)

// The kinds of stored variable a note names.
const (
	droppedSandboxSecret = "sandbox secret"
	droppedAutomationVar = "automation variable"
	droppedCloudIdentity = "generic cloud identity binding's variable"
)

// droppedNameNote is the note of the kind of variable stored under name,
// refused for err. The name is quoted, so whatever it holds stays on the
// note's one line.
func droppedNameNote(kind, name string, err error) string {
	why := err.Error()
	if p, ok := providercredential.ProviderOfEnvVar(name); ok {
		why = fmt.Sprintf("the name is reserved for the key of provider %s, which is stored as that provider's credential; store what a command needs under another name", p)
	}
	return fmt.Sprintf("%s %q: stored, but not given to this session: %s", kind, name, why)
}

// dropRefusedNames removes from vars, the stored variables of kind, every
// one whose name validate refuses, and returns a note for each, sorted.
func dropRefusedNames(kind string, vars map[string]string, validate func(string) error) []string {
	var notes []string
	for name := range vars {
		if err := validate(name); err != nil {
			notes = append(notes, droppedNameNote(kind, name, err))
			delete(vars, name)
		}
	}
	sort.Strings(notes)
	return notes
}

// cloudIdentityNameNotes is the note of each generic binding whose
// variable applyCloudIdentityBinding refuses for its name.
func cloudIdentityNameNotes(bindings []credentials.CloudIdentityConfigBinding) []string {
	var notes []string
	for _, b := range bindings {
		if cloudidentity.Kind(b.Kind) != cloudidentity.KindGeneric {
			continue
		}
		var p cloudidentity.GenericParams
		if json.Unmarshal(b.Params, &p) != nil || p.EnvVar == "" {
			continue
		}
		if err := sandboxsecret.ValidateName(p.EnvVar); err != nil {
			notes = append(notes, droppedNameNote(droppedCloudIdentity, p.EnvVar, err))
		}
	}
	return notes
}
