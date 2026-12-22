package postgres

import (
	_ "github.com/narvidev/narvi/internal/app/requeststore" // want `importing "github.com/narvidev/narvi/internal/app/requeststore" is allowed only`
	_ "github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// allowed: the store reads and writes the trace's tables, and holds no
// stored request's rules.
func allowed() {}
