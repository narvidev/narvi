package controlplane

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/runtimereferences"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// checkDeepReviewModel refuses to serve a deployment whose default runtime
// is pi and whose NARVI_REVIEW_MODEL_DEEP names a model pi does not run, or
// one that does not serve the effort of a deep review: every deep review
// would be refused at its dispatch, one by one (docs/DECISIONS.md, "The
// deep review model on a pi deployment"). It is the check the
// runtime-references report makes of the same variable, so the two agree.
//
// Two cases are logged and never refused. A model added in Settings that is
// not active now: an administrator retires one there, and a new pi pin
// makes each inactive until its probe passes, which takes a running control
// plane. And, with the variable unset, a default model that does not serve
// the effort: the deployment runs every other turn on it.
//
// It runs after the migrations, since it may read the models added in
// Settings, and only when pi's generated catalogue does not list the model.
func checkDeepReviewModel(ctx context.Context, logger *slog.Logger, cfg *platform.Config, added modelcatalog.AddedReader) error {
	offer, err := cfg.RuntimeOffer()
	if err != nil {
		return err
	}
	if offer.Default() != agentruntime.Pi {
		return nil
	}
	pin, err := piruntime.Pin()
	if err != nil {
		return fmt.Errorf("read pi's pinned version: %w", err)
	}
	resolver := modelcatalog.NewResolver(pin.PiVersion, cfg.Timeouts.AddedModelProbeMaxInconclusive)
	report, err := runtimereferences.Check(ctx, runtimereferences.Configured("", cfg.ReviewModelDeep), runtimereferences.PiAsOffered(offer), resolver, added)
	if err != nil {
		return fmt.Errorf("check the deep review model: %w", err)
	}
	for _, r := range report.Refused {
		if cfg.ReviewModelDeep != "" && r.Reason != agentruntime.RefusalModelInactive {
			return fmt.Errorf("%s=%q: every deep review would be refused: %s", r.ID, r.Model, r.Why)
		}
		logger.WarnContext(ctx, "narvi control-plane: every deep review will be refused as configured", "variable", r.ID, "model", r.Model, "why", r.Why)
	}
	return nil
}
