//go:build integration

package piproc

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/narvidev/narvi/piruntime"
)

// SetTestAgentFiles makes every slot laid out from now on hold files, by
// name, in its agent directory, read-only, once the slot is laid out and
// checked: the models.json a real-binary test points pi's providers at its
// loopback fake with. It exists only in integration builds, never in the
// sandbox agent's own binary. restore puts the hook back.
func SetTestAgentFiles(files map[string]string) (restore func()) {
	previous := afterSlotPrepared
	afterSlotPrepared = func(slot piruntime.Slot) {
		dir := slot.AgentDir()
		if err := os.Chmod(dir, 0o755); err != nil {
			panic(fmt.Sprintf("piproc: test agent files: %v", err))
		}
		for name, content := range files {
			path := filepath.Join(dir, name)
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
