package pi

import (
	_ "github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// manifest stands for pi's adapter in the sandbox agent, which builds each
// step's manifest and sends it to the control plane: allowed.
func manifest() {}
