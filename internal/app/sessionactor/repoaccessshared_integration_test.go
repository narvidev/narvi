//go:build integration

package sessionactor

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/repoaccess"
	domainimagebuild "github.com/narvidev/narvi/internal/domain/imagebuild"
	"github.com/narvidev/narvi/internal/domain/imagedecision"
	"github.com/narvidev/narvi/internal/platform"
)

// TestRepoAccessGate_RefusedToken_DeniesAsNoTokenNeverCachedNorCounted
// pins what the warm-boot gate does when GitHub refuses the creator's
// token (a 401): the spawn boots the base image, its decision reads
// ReasonRepoAccessNoToken (the token is unusable, like no token at all),
// nothing is cached -- every spawn asks again -- and the refusals never
// open the process-wide breaker, which only the code host's own failures
// may open.
func TestRepoAccessGate_RefusedToken_DeniesAsNoTokenNeverCachedNorCounted(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	creator := createTestUserWithGitHubToken(ctx, t, pool, "gh-fake-token-revoked")
	repoURL := "https://github.com/acme/refused-token-repo.git"
	sourceControl := &fakeSourceControl{accessErr: fmt.Errorf("githubapi: http 401: Bad credentials: %w", ports.ErrAuthenticationFailed)}
	r := newImageBuildTestRegistry(t, ctx, pool, &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "provider-refused"}}, sourceControl)
	t.Cleanup(func() { _ = r.Shutdown() })
	turnStore := narvipg.NewTurnStore(pool)

	attempts := repoaccess.BreakerThreshold + 2
	for i := 0; i < attempts; i++ {
		sessionID := createTestSessionWithRepos(ctx, t, pool, creator, "repo1", repoURL, "main")
		createPendingTurn(ctx, t, turnStore, sessionID, fmt.Sprintf("prompt %d", i))
		provider := &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: fmt.Sprintf("provider-refused-%d", i)}}
		r.provider = provider

		a, err := r.GetOrSpawn(ctx, sessionID)
		if err != nil {
			t.Fatalf("GetOrSpawn(attempt %d): %v", i, err)
		}
		sendEnsureDispatched(ctx, t, a)
		waitUntil(t, 5*time.Second, func() bool { return provider.callCount() == 1 })
		if got := provider.lastSpec().Image; got != defaultBaseImage {
			t.Fatalf("attempt %d: image %q, want the base image", i, got)
		}
		sb := waitForImageDecision(ctx, t, pool, sessionID)
		if got := imagedecision.Reason(*sb.ImageDecisionReason); got != imagedecision.ReasonRepoAccessNoToken {
			t.Fatalf("attempt %d: image_decision_reason = %q, want %q", i, got, imagedecision.ReasonRepoAccessNoToken)
		}
	}
	if got := sourceControl.accessCallCount(); got != attempts {
		t.Fatalf("code host asked %d times over %d spawns, want every one (a refused token is never cached, and never opens the breaker)", got, attempts)
	}
}

// TestRepoAccessGate_AsksTheReaderItIsGiven pins RegistryOptions.RepoAccess:
// the gate asks the reader production shares with POST /api/sessions, so
// an answer that reader already holds -- here, the creator reading the
// repository, as a session create just asked -- serves the warm boot
// without asking the code host again, and never the registry's own
// source control.
func TestRepoAccessGate_AsksTheReaderItIsGiven(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	creator := createTestUserWithGitHubToken(ctx, t, pool, "gh-fake-token-shared")
	shared := &fakeSourceControl{}
	reader := repoaccess.New(shared, platform.DefaultTimeouts(), nil)
	if answer, err := reader.Permissions(ctx, creator.String(), "acme", "shared-repo", func() (string, error) { return "gh-fake-token-shared", nil }); err != nil || !answer.Permissions.Pull {
		t.Fatalf("prime the shared reader: %+v, %v", answer, err)
	}

	own := &fakeSourceControl{denyAllAccess: true}
	provider := &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "provider-shared"}}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, provider, "http://localhost:8080",
		own, testTokenEncryptionKey, testRuntimeVersion, nil, false, RegistryOptions{RepoAccess: reader})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })

	sessionID := createTestSessionWithRepos(ctx, t, pool, creator, "repo1", "https://github.com/acme/shared-repo.git", "main")
	createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID, "go")
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 5*time.Second, func() bool { return provider.callCount() == 1 })

	sb := waitForImageDecision(ctx, t, pool, sessionID)
	if got := imagedecision.Reason(*sb.ImageDecisionReason); got != imagedecision.ReasonImageBuildPending {
		t.Fatalf("image_decision_reason = %q, want %q (access answered from the shared reader, no image built yet)", got, imagedecision.ReasonImageBuildPending)
	}
	if got := shared.accessCallCount(); got != 1 {
		t.Fatalf("the shared reader's code host was asked %d times, want only the priming question", got)
	}
	if got := own.accessCallCount(); got != 0 {
		t.Fatalf("the registry's own source control was asked %d times, want 0", got)
	}
}

// TestRepoAccessGate_BreakerOpen_BootsTheBaseImageOverAReadyOne pins the
// gate's answer while the shared reader's breaker is open: a spawn whose
// repository has a ready image, and whose creator has no cached answer,
// boots the base image with ReasonRepoAccessCircuitBreakerOpen, and the
// code host is not asked. Only the code host's own failures, on the
// image gate's own question (Reader.Permissions), opened the breaker here:
// a session create's question never moves it.
func TestRepoAccessGate_BreakerOpen_BootsTheBaseImageOverAReadyOne(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	creator := createTestUserWithGitHubToken(ctx, t, pool, "gh-fake-token-breaker-open")
	repoURL := "https://github.com/acme/repo1.git"
	fingerprint := domainimagebuild.Fingerprint(defaultBaseImage, map[string]string{"repo1": repoURL}, testRuntimeVersion)
	seedReadyImageBuild(ctx, t, narvipg.NewImageBuildStore(pool), fingerprint, "narvi/built-image:breaker-open")

	failing := &fakeSourceControl{accessErr: fmt.Errorf("simulated outage: %w", ports.ErrCodeHostUnavailable)}
	reader := repoaccess.New(failing, platform.DefaultTimeouts(), nil)
	for i := 0; i < repoaccess.BreakerThreshold; i++ {
		if _, err := reader.Permissions(ctx, "someone-else", "acme", "other", func() (string, error) { return "t", nil }); !errors.Is(err, repoaccess.ErrNoAnswer) {
			t.Fatalf("outage %d: %v, want ErrNoAnswer", i, err)
		}
	}
	asked := failing.accessCallCount()

	provider := &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "provider-breaker-open"}}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, provider, "http://localhost:8080",
		&fakeSourceControl{}, testTokenEncryptionKey, testRuntimeVersion, nil, false, RegistryOptions{RepoAccess: reader})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })

	sessionID := createTestSessionWithRepos(ctx, t, pool, creator, "repo1", repoURL, "main")
	createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID, "go")
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 5*time.Second, func() bool { return provider.callCount() == 1 })

	if got := provider.lastSpec().Image; got != defaultBaseImage {
		t.Fatalf("image %q, want the base image while the breaker is open", got)
	}
	sb := waitForImageDecision(ctx, t, pool, sessionID)
	if got := imagedecision.Reason(*sb.ImageDecisionReason); got != imagedecision.ReasonRepoAccessCircuitBreakerOpen {
		t.Fatalf("image_decision_reason = %q, want %q", got, imagedecision.ReasonRepoAccessCircuitBreakerOpen)
	}
	if got := failing.accessCallCount(); got != asked {
		t.Fatalf("the code host was asked %d more times, want none while the breaker is open", got-asked)
	}
}
