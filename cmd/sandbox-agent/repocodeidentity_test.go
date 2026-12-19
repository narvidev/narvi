package main

import (
	"slices"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/internal/domain/imagebuild"
	"github.com/narvidev/narvi/internal/domain/sandboxboot"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
)

// TestRepoCodeIdentity_TheRuntimesInEveryModeWithCachesForAnImageBuild:
// a repository's code runs with the runtime's credential and home in
// every boot mode, an image build's included; only an image build also
// gives the runtime the package-manager caches it mounts.
func TestRepoCodeIdentity_TheRuntimesInEveryModeWithCachesForAnImageBuild(t *testing.T) {
	cred := &syscall.Credential{Uid: 65534, Gid: 65534}
	for _, mode := range []sandboxboot.BootMode{sandboxboot.BootModeBuild, sandboxboot.BootModeFresh, sandboxboot.BootModeRepoImage, sandboxboot.BootModeSnapshotRestore} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := boot.Config{BootMode: mode, WorkspaceDir: "/workspace"}
			got := repoCodeIdentity(cfg, cred)
			if got.Credential != cred {
				t.Errorf("Credential = %v, want the runtime's %v", got.Credential, cred)
			}
			if want := boot.RuntimeHomePath(cfg.WorkspaceDir); got.Home != want {
				t.Errorf("Home = %q, want %q", got.Home, want)
			}
			var wantCaches []string
			if mode == sandboxboot.BootModeBuild {
				wantCaches = imagebuild.WellKnownCachePaths()
			}
			if !slices.Equal(got.CacheDirs, wantCaches) {
				t.Errorf("CacheDirs = %v, want %v", got.CacheDirs, wantCaches)
			}
		})
	}
}
