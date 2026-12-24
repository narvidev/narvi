package mcp

import (
	_ "github.com/narvidev/narvi/internal/app/requeststore"     // want `importing "github.com/narvidev/narvi/internal/app/requeststore" is allowed only`
	_ "github.com/narvidev/narvi/internal/domain/decisiontrace" // want `importing "github.com/narvidev/narvi/internal/domain/decisiontrace" is allowed only`
	_ "github.com/narvidev/narvi/internal/domain/influence"     // want `importing "github.com/narvidev/narvi/internal/domain/influence" is allowed only`
)

func tools() {}
