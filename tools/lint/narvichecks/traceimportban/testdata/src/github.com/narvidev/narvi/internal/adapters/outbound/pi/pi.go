package pi

import (
	_ "github.com/narvidev/narvi/internal/app/requeststore" // want `importing "github.com/narvidev/narvi/internal/app/requeststore" is allowed only`
	_ "github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// manifest stands for pi's adapter in the sandbox agent, which builds each
// step's manifest and sends it to the control plane: allowed; the control
// plane's request store is not its to import.
func manifest() {}
