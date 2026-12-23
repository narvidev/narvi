package pi

import (
	"context"
	"encoding/json"

	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// process is the part of a running pi the adapter uses: piproc.Process in
// production, a scripted fake in this package's unit tests.
type process interface {
	Call(ctx context.Context, cmd map[string]any) (json.RawMessage, error)
	Prompt(ctx context.Context, message string) (json.RawMessage, error)
	StreamErr() error
	State(ctx context.Context) (piproc.State, error)
	SetModel(ctx context.Context, provider, modelID, level string) error
	Stop(ctx context.Context) error
	Done() <-chan struct{}
	Exited() (supervisor.ExitResult, bool)
	Stderr() string
	Reaper() piproc.ReaperReport
	AnswerDialog(id string, fields map[string]any) error
	Kill() error
	OpenSpool() error
	ReadSpool(n, size int64) ([]byte, error)
	CloseSpool() error
}

// spawner starts one pi process from cfg, whose OnEvent and OnDialog are
// the adapter's.
type spawner func(ctx context.Context, cfg piproc.Config) (process, error)

// spawnPiproc is the production spawner.
func spawnPiproc(sup *supervisor.Supervisor) spawner {
	return func(ctx context.Context, cfg piproc.Config) (process, error) {
		p, err := piproc.Spawn(ctx, sup, cfg)
		if err != nil {
			return nil, err
		}
		return p, nil
	}
}

var _ process = (*piproc.Process)(nil)
