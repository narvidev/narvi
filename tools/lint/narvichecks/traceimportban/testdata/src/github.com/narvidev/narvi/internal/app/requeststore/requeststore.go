package requeststore

import (
	_ "github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// Service stands for the request store, which lays a step's request out
// by the trace's domain rules.
type Service struct{}
