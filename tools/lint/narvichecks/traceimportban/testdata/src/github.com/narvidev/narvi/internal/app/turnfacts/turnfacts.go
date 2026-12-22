package turnfacts

import (
	_ "github.com/narvidev/narvi/internal/app/requeststore"     // want `importing "github.com/narvidev/narvi/internal/app/requeststore" is allowed only in the packages that record and serve a step's manifest or its stored request`
	_ "github.com/narvidev/narvi/internal/domain/decisiontrace" // want `importing "github.com/narvidev/narvi/internal/domain/decisiontrace" is allowed only in the packages that record and serve a step's manifest or its stored request`
)

// project stands for the OTel projection and the cursor feed of a turn's
// facts, which must never reach a step's manifest or its stored request.
func project() {}
