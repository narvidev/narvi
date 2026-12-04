package sessionactor

import (
	"encoding/json"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// A completed turn's branch is pushed through the control plane's push
// endpoint (technical plan §30.4; internal/adapters/inbound/httpapi's
// gitpush.go) when the gen's agent can: its ready advertised
// capabilities.controlPlanePush. The push command then says so
// (Push.viaControlPlane, set by sendPushBestEffort), and the agent pushes
// to the endpoint with its sandbox bearer, which accepts only the
// session's own branch during the delivery the control plane started; the
// creator's credential stays on the control plane. Every gen is served
// only the read-only installation token by scm-credentials, so a gen
// whose agent predates the capability cannot push: the control-plane push
// gate replaces it or refuses its turn (controlplanepushgate.go), and
// completeProcessingTurn sends it no live push.

// readyAdvertisesControlPlanePush reports whether a ready event advertises
// capabilities.controlPlanePush. A ready that fails its schema decode
// counts as not advertising it, as readyAdvertisesReviewCheckout does;
// RecordSandboxReady keeps a capability the gen already advertised (see
// ControlPlanePushCapable).
func readyAdvertisesControlPlanePush(raw json.RawMessage) bool {
	evt, err := decodeReady(raw)
	if err != nil {
		return false
	}
	return evt.Capabilities != nil && evt.Capabilities.ControlPlanePush != nil && *evt.Capabilities.ControlPlanePush
}

// ControlPlanePushCapable reports whether row's live gen advertised, in
// any ready it sent, that its agent pushes through the control plane
// (sandboxes.control_plane_push_gen). Unlike the other capabilities, a
// later ready of the same gen that does not advertise it does not clear
// it: a newer sandbox connection replaces an older one, so anything
// holding the gen's bearer could connect and send a ready without it, and
// a gen that lost the capability that way was served its creator's
// credential while that was still served to any sandbox; it is kept
// sticky so a stray ready cannot get a working gen retired either. A new
// gen starts without it.
func ControlPlanePushCapable(row sqlcgen.Sandbox) bool {
	return row.ControlPlanePushGen != nil && *row.ControlPlanePushGen == row.Gen
}
