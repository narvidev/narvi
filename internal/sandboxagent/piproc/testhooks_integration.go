//go:build integration

package piproc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/narvidev/narvi/piruntime"
)

// SetTestAgentFiles makes every slot laid out from now on hold files, by
// name, in its agent directory, read-only, once the slot is laid out and
// checked: the models.json a real-binary test points pi's providers at its
// loopback fake with. When PrepareSlot already wrote a models.json for the
// spawn's declared models, the test's is merged into it: each of its
// providers' keys set on the written provider, its models appended to the
// written ones, so the declared models keep their entries and reach the
// fake. It exists only in integration builds, never in the sandbox agent's
// own binary. restore puts the hook back.
func SetTestAgentFiles(files map[string]string) (restore func()) {
	previous := afterSlotPrepared
	afterSlotPrepared = func(slot piruntime.Slot) {
		dir := slot.AgentDir()
		if err := os.Chmod(dir, 0o755); err != nil {
			panic(fmt.Sprintf("piproc: test agent files: %v", err))
		}
		for name, content := range files {
			path := filepath.Join(dir, name)
			if name == piruntime.ModelsFileName {
				merged, err := mergeModelsFile(path, content)
				if err != nil {
					panic(fmt.Sprintf("piproc: test agent files: %v", err))
				}
				content = merged
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				panic(fmt.Sprintf("piproc: test agent files: %v", err))
			}
			if err := os.WriteFile(path, []byte(content), 0o444); err != nil {
				panic(fmt.Sprintf("piproc: test agent files: %v", err))
			}
		}
		if err := os.Chmod(dir, agentDirMode); err != nil {
			panic(fmt.Sprintf("piproc: test agent files: %v", err))
		}
	}
	return func() { afterSlotPrepared = previous }
}

// mergeModelsFile returns the models.json at path, when there is one, with
// test's providers merged in; test itself otherwise.
func mergeModelsFile(path, test string) (string, error) {
	written, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return test, nil
	}
	if err != nil {
		return "", err
	}
	type doc struct {
		Providers map[string]map[string]any `json:"providers"`
	}
	var base, extra doc
	if err := json.Unmarshal(written, &base); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(test), &extra); err != nil {
		return "", err
	}
	for id, provider := range extra.Providers {
		into := base.Providers[id]
		if into == nil {
			into = map[string]any{}
			base.Providers[id] = into
		}
		for key, value := range provider {
			if key == "models" {
				have, _ := into["models"].([]any)
				add, _ := value.([]any)
				into["models"] = append(have, add...)
				continue
			}
			into[key] = value
		}
	}
	out, err := json.Marshal(base)
	return string(out), err
}
