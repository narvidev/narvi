package turnfacts

import (
	_ "github.com/narvidev/narvi/internal/domain/decisiontrace" // want `importing "github.com/narvidev/narvi/internal/domain/decisiontrace" is allowed only in the packages that record and serve a step's manifest`
)

// project stands for the OTel projection and the cursor feed of a turn's
// facts, which must never reach a step's manifest.
func project() {}
