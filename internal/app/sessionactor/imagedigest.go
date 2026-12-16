package sessionactor

import (
	"github.com/narvidev/narvi/internal/domain/imagebuild"
)

// baseImage is the image reference this actor's spawns and restores start
// from (technical plan §27.7): the one its Registry was configured with
// (RegistryOptions.SandboxBaseImage, NARVI_SANDBOX_BASE_IMAGE), or
// defaultBaseImage when it was given none.
func (a *Actor) baseImage() string {
	if a.sandboxBaseImage == "" {
		return defaultBaseImage
	}
	return a.sandboxBaseImage
}

// stateImageDigest states in plan's SESSION_CONFIG the digest the gen
// reports as its image's (technical plan §5.3, §6.4): the one named by the
// reference plan hands the provider, read once that reference is final,
// after resolveAndSetImage. An image cannot carry its own digest, so the
// control plane states it, and states none when it cannot know it
// (bootImageDigest).
func (a *Actor) stateImageDigest(plan *spawnPlan) {
	digest, err := bootImageDigest(plan.restore, plan.spec.Image)
	if err != nil {
		a.logger.Warn("sessionactor: the image reference handed to the provider names a malformed digest; the gen reports its image digest unknown",
			"gen", plan.gen, "image", plan.spec.Image, "error", err)
	}
	plan.spec.SessionConfig.ImageDigest = digest
}

// bootImageDigest is the digest a gen booted from image is told it runs:
// none for a restore, since a snapshot is not the image it was spawned
// from, and none for a reference that names no digest (a tag, a
// provider's own image id) or a malformed one, never a guessed digest or
// the base image's. The gen reports "unknown" for none.
func bootImageDigest(restore bool, image string) (*string, error) {
	if restore {
		return nil, nil
	}
	digest, err := imagebuild.ReferenceDigest(image)
	if err != nil || digest == "" {
		return nil, err
	}
	return &digest, nil
}
