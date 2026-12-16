package controlplane

import (
	"log/slog"

	"github.com/narvidev/narvi/internal/domain/imagebuild"
)

// warnBaseImageWithoutDigest logs, once at start, a sandbox base image
// reference that names no digest (technical plan §5.3): the owner's
// decision of 2026-12-16 accepts it, and every gen booted from it reports
// its image digest "unknown", so the operator is told which reference it
// is and how to pin it. platform.Load has already refused a reference
// whose "@" is not followed by a digest, so a digest found here is valid.
func warnBaseImageWithoutDigest(logger *slog.Logger, ref string) {
	if digest, err := imagebuild.ReferenceDigest(ref); err == nil && digest != "" {
		return
	}
	logger.Warn("narvi control-plane: the sandbox base image names no digest, so every gen booted from it reports its image digest unknown; give NARVI_SANDBOX_BASE_IMAGE as name@sha256:<digest> to have it reported",
		"image", ref)
}
