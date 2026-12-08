// Package piruntime is the one place pi, the agent runtime that replaces
// OpenCode (technical plan §45.3), is pinned: its version, the Node it runs
// on, the rg and fd its search tools use, and the lockfile that pins every
// package it installs. CI and the sandbox image build read package.json
// with jq; Go reads the same files through Pin, embedded here, so the
// control plane's image fingerprint and the sandbox agent's spawn check
// are compiled from the commit that built the image. Standard library only,
// and no process is started here.
package piruntime

import "embed"

// files holds package.json, package-lock.json and every file under
// extension/: what the sandbox image installs, and what Pin's digest
// covers.
//
//go:embed package.json package-lock.json extension
var files embed.FS
