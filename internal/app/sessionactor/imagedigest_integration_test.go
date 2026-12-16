//go:build integration

package sessionactor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	domainimagebuild "github.com/narvidev/narvi/internal/domain/imagebuild"
	"github.com/narvidev/narvi/internal/platform"
)

// This file proves where a gen's image digest comes from (technical plan
// §5.3, §6.4): the control plane states in SESSION_CONFIG the digest named
// by the reference it hands the provider, once that reference is final,
// and states none for a restore or a reference that names no digest.

// newBaseImageTestRegistry is newImageBuildTestRegistry with a configured
// base image.
func newBaseImageTestRegistry(t *testing.T, ctx context.Context, pool *pgxpool.Pool, provider ports.SandboxProvider, base string) *Registry {
	t.Helper()
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, provider, "http://localhost:8080",
		&fakeSourceControl{}, testTokenEncryptionKey, testRuntimeVersion, nil, false,
		RegistryOptions{SandboxBaseImage: base})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	return r
}

// TestSpawn_StatesTheDigestOfTheReferenceHandedToTheProvider spawns a gen
// for each kind of reference it can be handed: the configured base image,
// by digest or by tag, and a built image a warm hit selects in its place.
// The digest stated is always the one the handed reference names, never
// the base image's when another image boots. On a miss, the image_builds
// row the spawn leaves pending names the configured base too, so the
// image later built for that fingerprint starts from the base it names.
func TestSpawn_StatesTheDigestOfTheReferenceHandedToTheProvider(t *testing.T) {
	baseDigest := "sha256:" + strings.Repeat("5e", 32)
	builtDigest := "sha256:" + strings.Repeat("b1", 32)
	pinnedBase := "registry.example/narvi/sandbox@" + baseDigest
	tests := []struct {
		name       string
		base       string
		builtRef   string // a ready image_builds row for the session's repos, when set
		wantImage  string
		wantDigest string // "" means none
	}{
		{name: "a digest-pinned base reference", base: pinnedBase, wantImage: pinnedBase, wantDigest: baseDigest},
		{name: "a base reference that names no digest", base: "registry.example/narvi/sandbox:v1", wantImage: "registry.example/narvi/sandbox:v1"},
		{name: "a warm hit on a digest-pinned built image", base: pinnedBase,
			builtRef: "registry.example/narvi/built@" + builtDigest, wantImage: "registry.example/narvi/built@" + builtDigest, wantDigest: builtDigest},
		{name: "a warm hit on a built image that names no digest", base: pinnedBase,
			builtRef: "narvi/built-image:warm", wantImage: "narvi/built-image:warm"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			creator := createTestUserWithGitHubToken(ctx, t, pool, "gh-fake-token-image-digest")
			repoURL := "https://github.com/acme/repo1.git"
			sessionID := createTestSessionWithRepos(ctx, t, pool, creator, "repo1", repoURL, "main")
			fingerprint := domainimagebuild.Fingerprint(tc.base, map[string]string{"repo1": repoURL}, testRuntimeVersion)
			imageBuilds := narvipg.NewImageBuildStore(pool)
			if tc.builtRef != "" {
				seedReadyImageBuild(ctx, t, imageBuilds, fingerprint, tc.builtRef)
			}
			createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID, "report the image")

			provider := &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "provider-image-digest"}}
			r := newBaseImageTestRegistry(t, ctx, pool, provider, tc.base)
			a, err := r.GetOrSpawn(ctx, sessionID)
			if err != nil {
				t.Fatalf("GetOrSpawn: %v", err)
			}
			sendEnsureDispatched(ctx, t, a)
			waitUntil(t, 5*time.Second, func() bool { return provider.callCount() == 1 })

			spec := provider.lastSpec()
			if spec.Image != tc.wantImage {
				t.Errorf("CreateSpec.Image = %q, want %q", spec.Image, tc.wantImage)
			}
			got := spec.SessionConfig.ImageDigest
			switch {
			case tc.wantDigest == "" && got != nil:
				t.Errorf("SESSION_CONFIG imageDigest = %q, want none: %q names no digest", *got, spec.Image)
			case tc.wantDigest != "" && (got == nil || *got != tc.wantDigest):
				t.Errorf("SESSION_CONFIG imageDigest = %v, want %q, the digest %q names", got, tc.wantDigest, spec.Image)
			}

			if tc.builtRef == "" {
				pending, err := imageBuilds.Get(ctx, fingerprint)
				if err != nil {
					t.Fatalf("the pending image_builds row for the miss: %v", err)
				}
				if pending.Status != sqlcgen.ImageBuildStatusPending || pending.Base != tc.base {
					t.Errorf("pending image_builds row = status %q base %q, want pending on the configured base %q", pending.Status, pending.Base, tc.base)
				}
			}
		})
	}
}

// TestRestore_StatesNoImageDigest restores a gen with a digest-pinned base
// image configured: a snapshot is not the image it was spawned from, so
// the restore states no digest and the gen reports "unknown".
func TestRestore_StatesNoImageDigest(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID, "restore without a digest")
	seedStoppedSandboxWithProvenance(ctx, t, pool, sessionID, "snap-image-digest", strPtr(contracts.Version), strPtr("1.14.19"))

	pinnedBase := "registry.example/narvi/sandbox@sha256:" + strings.Repeat("5e", 32)
	provider := &fakeSpawnProvider{nextRestoreRef: ports.SandboxRef{ProviderID: "restored-image-digest"}}
	r := newBaseImageTestRegistry(t, ctx, pool, provider, pinnedBase)
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 5*time.Second, func() bool { return provider.restoreCallCount() == 1 })

	provider.mu.Lock()
	restore := provider.restoreCalls[0]
	provider.mu.Unlock()
	if provider.callCount() != 0 {
		t.Fatalf("fresh spawns %d, want the restore alone", provider.callCount())
	}
	if restore.spec.Image != pinnedBase {
		t.Errorf("restore CreateSpec.Image = %q, want the base image %q", restore.spec.Image, pinnedBase)
	}
	if got := restore.spec.SessionConfig.ImageDigest; got != nil {
		t.Errorf("restore SESSION_CONFIG imageDigest = %q, want none: a snapshot is not the image it was spawned from", *got)
	}
}
