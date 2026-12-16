package controlplane

import "github.com/narvidev/narvi/internal/app/ports"

// repoAccessCodeHost, when set, is the code host Build's one
// repoaccess.Reader asks what a person's own GitHub account may do on a
// repository -- for the warm-boot image gate and for POST /api/sessions'
// check that the caller can read every repository a new session names.
// Production never sets it: nil means the deployment's own source-control
// adapter, the same one every other GitHub read goes through. It is a
// package variable, not a Build parameter or a Config field, so nothing a
// deployment configures can reach it -- the cimdFetchGuard precedent: this
// package's own integration tests are its one writer, setting (and
// restoring) a fake that answers without leaving the machine.
var repoAccessCodeHost ports.SourceControl

// repoAccessCodeHostOr is repoAccessCodeHost when a test set it, and
// live otherwise.
func repoAccessCodeHostOr(live ports.SourceControl) ports.SourceControl {
	if repoAccessCodeHost != nil {
		return repoAccessCodeHost
	}
	return live
}
